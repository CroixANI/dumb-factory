package delivery

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"

	"dumb-factory/internal/hostcmd"
	"dumb-factory/internal/store"
)

var ErrResumeReviewCommentUnconfirmed = errors.New("the resumed review comment is unconfirmed")

type resumeReviewCommentStore interface {
	ResumeRecordStore
	DispatchReviewComment(context.Context, store.ReviewRecord, string, func() error, func()) (store.ReviewRecord, error)
}

type resumeReviewCommentWriter interface {
	PostPRCommentOnce(ctx context.Context, repo, prURL, body string) error
}

func (a *ResumeEvidenceAuthorizer) PublishReview(ctx context.Context, az ResumeAuthorization) (ResumeAuthorization, error) {
	if err := ctx.Err(); err != nil {
		return ResumeAuthorization{}, err
	}
	if err := a.owns(az); err != nil {
		return ResumeAuthorization{}, err
	}
	records, ok := a.records.(resumeReviewCommentStore)
	if !ok {
		return ResumeAuthorization{}, unsupported("the record store cannot guard a review comment")
	}
	if az.Record.Phase == store.ReviewPhaseVerdict && unboundReviewerStop(az.Record, az.Decision.Handoff) {
		var err error
		if az, err = a.adoptReviewerStop(ctx, az, records); err != nil {
			return ResumeAuthorization{}, err
		}
	}
	rec, d := az.Record, az.Decision
	if rec.PR != a.target.PR || rec.Issue != az.Issue.Number || rec.Branch != az.Branch ||
		rec.HeadSHA != a.target.Head || rec.Round != d.Round || rec.Phase != store.ReviewPhaseVerdict ||
		rec.Verdict == nil || rec.Escalation != nil && !stoppedReviewIntent(rec) || !reviewPublicationAllowed(d, rec) {
		return ResumeAuthorization{}, unsupported("the decision is not for an eligible stored verdict at the authorized head")
	}
	m := ReviewMarker{Repo: rec.Repository, PR: rec.PR, HeadSHA: rec.HeadSHA, Round: rec.Round, Kind: ReviewMarkerReview}
	key, err := m.Key()
	if err != nil {
		return ResumeAuthorization{}, err
	}
	idx := slices.IndexFunc(rec.Effects, func(e store.ReviewEffect) bool { return e.Key == key })
	if idx < 0 {
		return ResumeAuthorization{}, unsupported("the record has no intent for this review comment")
	}
	effect := rec.Effects[idx]
	if effect.Kind != store.ReviewEffectComment || effect.Round != rec.Round || effect.HeadSHA != rec.HeadSHA || effect.CommentID != "" {
		return ResumeAuthorization{}, unsupported("the record has no matching unconfirmed review comment")
	}
	var postErr error
	switch {
	case d.Action == ResumeActionPublishReview && effect.State == store.ReviewEffectAbsent:
		rec, postErr, err = a.dispatchReviewComment(ctx, az, records, m, key)
		if err != nil {
			return ResumeAuthorization{}, err
		}
	case nextAfterReview(d, rec) && effect.State == store.ReviewEffectPending:
	default:
		return ResumeAuthorization{}, unsupported("the decision neither dispatches nor reconciles the review comment")
	}
	next, err := a.confirmReviewComment(ctx, az, records, rec, idx)
	if err != nil {
		return ResumeAuthorization{}, errors.Join(ErrResumeReviewCommentUnconfirmed, postErr, err)
	}
	fresh, err := a.Authorize(ctx)
	if err != nil {
		return ResumeAuthorization{}, err
	}
	current, err := records.Load(rec.PR)
	if err != nil {
		return ResumeAuthorization{}, err
	}
	if !sameResumeStep(fresh.Decision, next.Decision) || !reflect.DeepEqual(fresh.Record, next.Record) || !reflect.DeepEqual(current, next.Record) {
		return ResumeAuthorization{}, ErrResumeRecordChanged
	}
	if err := ctx.Err(); err != nil {
		return ResumeAuthorization{}, err
	}
	return fresh, nil
}

func (a *ResumeEvidenceAuthorizer) dispatchReviewComment(ctx context.Context, az ResumeAuthorization,
	records resumeReviewCommentStore, marker ReviewMarker, key string,
) (store.ReviewRecord, error, error) {
	writer, ok := a.gh.(resumeReviewCommentWriter)
	if !ok {
		return store.ReviewRecord{}, nil, unsupported("the GitHub client cannot dispatch one comment")
	}
	body, err := recordedReviewBody(az.Record, marker)
	if err != nil {
		return store.ReviewRecord{}, nil, err
	}
	var postErr error
	pending, err := records.DispatchReviewComment(ctx, az.Record, key, func() error {
		readCtx, cancel := context.WithTimeout(ctx, hostcmd.DefaultTimeout)
		defer cancel()
		fresh, err := a.authorize(readCtx, false, func(int) (store.ReviewRecord, error) { return az.Record, nil })
		if err != nil {
			return err
		}
		if !sameResumeStep(fresh.Decision, az.Decision) {
			return ErrResumeRecordChanged
		}
		return nil
	}, func() {
		postCtx, cancel := context.WithTimeout(ctx, hostcmd.DefaultTimeout)
		defer cancel()
		postErr = writer.PostPRCommentOnce(postCtx, a.target.Repo, az.PRURL, body)
	})
	return pending, postErr, err
}

func reviewPublicationAllowed(d ResumeDecision, rec store.ReviewRecord) bool {
	if rec.HasLegacyApprovalIntent() || rec.HasHeldSuggestionIntent() && rec.ResumeHandoff.LegacyFix != nil {
		b := rec.ResumeHandoff
		return d.Legacy && matchesLegacyHandoff(b, d.Handoff, rec.Round-1, b.LandedFix.ReviewedSHA, rec.MaxRounds)
	}
	if rec.HasRecordedHandoffApprovalIntent() || rec.HasHeldSuggestionIntent() {
		b := rec.ResumeHandoff
		return !d.Legacy && matchesBoundHandoff(b, d.Handoff, rec.Round-1, b.LandedFix.ReviewedSHA)
	}
	if stoppedReviewIntent(rec) {
		return !d.Legacy && matchesBoundHandoff(rec.ResumeHandoff, d.Handoff, rec.Round, rec.HeadSHA)
	}
	return rec.ReconciliationCandidate() && rec.ResumeHandoff == nil && d.Handoff == nil && !d.Legacy
}

func nextAfterReview(d ResumeDecision, rec store.ReviewRecord) bool {
	return (d.Action == ResumeActionPromote || d.Action == ResumeActionHandoff || d.Action == ResumeActionFix && !d.Legacy) &&
		d.reviewCommentID != "" && reviewPublicationAllowed(d, rec)
}

func (a *ResumeEvidenceAuthorizer) confirmReviewComment(ctx context.Context, az ResumeAuthorization,
	records ResumeRecordStore, pending store.ReviewRecord, idx int,
) (ResumeAuthorization, error) {
	next, err := a.Authorize(ctx)
	if err != nil {
		return ResumeAuthorization{}, err
	}
	if !nextAfterReview(next.Decision, pending) || !reflect.DeepEqual(next.Record, pending) ||
		(az.Decision.Action != ResumeActionPublishReview && !sameResumeStep(next.Decision, az.Decision)) {
		return ResumeAuthorization{}, ErrResumeRecordChanged
	}
	if az.Decision.Action == ResumeActionPublishReview &&
		(len(pending.ResumeFixes) != 0 || pending.ResumeHandoff != nil) {
		readback := next.Decision
		readback.Action, readback.reviewCommentID = az.Decision.Action, ""
		if !sameResumeStep(readback, az.Decision) {
			return ResumeAuthorization{}, ErrResumeRecordChanged
		}
	}
	if err := ctx.Err(); err != nil {
		return ResumeAuthorization{}, err
	}
	next.Record.Effects[idx].State = store.ReviewEffectConfirmed
	next.Record.Effects[idx].CommentID = next.Decision.reviewCommentID
	next.Record, err = records.Save(next.Record)
	if err != nil {
		return ResumeAuthorization{}, fmt.Errorf("confirm the review comment: %w", err)
	}
	traceFrom(ctx).recordedRound(next.Record, next.commentLinks)
	return next, nil
}
