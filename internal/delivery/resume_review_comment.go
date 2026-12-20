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

// ErrResumeReviewCommentUnconfirmed means the attempt needs positive readback
// or its confirmation could not be saved. It never authorizes another post.
var ErrResumeReviewCommentUnconfirmed = errors.New("the resumed review comment is unconfirmed")

type resumeReviewCommentStore interface {
	ResumeRecordStore
	DispatchReviewComment(context.Context, store.ReviewRecord, string, func() error, func()) (store.ReviewRecord, error)
}

type resumeReviewCommentWriter interface {
	PostPRCommentOnce(ctx context.Context, repo, prURL, body string) error
}

// PublishReview resumes one stored review comment under the caller's
// explicit PR admission. It posts a PublishReview decision with an absent
// intent, or confirms a pending intent from a fresh Fix or Promote decision.
// It returns the freshly authorized next step only after saving the exact
// comment ID. The caller must revalidate before executing that step.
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
	rec, d := az.Record, az.Decision
	if rec.PR != a.target.PR || rec.Issue != az.Issue.Number || rec.Branch != az.Branch ||
		rec.HeadSHA != a.target.Head || rec.Round != d.Round || rec.Phase != store.ReviewPhaseVerdict ||
		rec.Verdict == nil || rec.Escalation != nil || !reviewPublicationAllowed(d, rec) {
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

// The command result is separate from failure of the guard or pending save.
// Even a successful command needs positive, independently read evidence.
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
		// The guard already loaded and compared this record while holding its
		// lock. Reuse it as input to the usual fresh evidence and decision path.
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
	if rec.HasLegacyApprovalIntent() {
		b := rec.ResumeHandoff
		return d.Legacy && matchesLegacyHandoff(b, d.Handoff, rec.Round-1, b.LandedFix.ReviewedSHA, rec.MaxRounds)
	}
	if rec.HasRecordedHandoffApprovalIntent() {
		b := rec.ResumeHandoff
		return !d.Legacy && matchesBoundHandoff(b, d.Handoff, rec.Round-1, b.LandedFix.ReviewedSHA)
	}
	return rec.ReconciliationCandidate() && rec.ResumeHandoff == nil && d.Handoff == nil && !d.Legacy
}

func nextAfterReview(d ResumeDecision, rec store.ReviewRecord) bool {
	return (d.Action == ResumeActionPromote || d.Action == ResumeActionFix && !d.Legacy) &&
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
		(len(pending.ResumeFixes) != 0 || pending.HasLegacyApprovalIntent() || pending.HasRecordedHandoffApprovalIntent()) {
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
	return next, nil
}
