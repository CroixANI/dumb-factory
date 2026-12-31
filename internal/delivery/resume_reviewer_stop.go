package delivery

import (
	"context"
	"reflect"
	"slices"

	"dumb-factory/internal/github"
	"dumb-factory/internal/store"
)

func reviewerStopReason(reason string) bool {
	return reason == string(reviewerFailed) || reason == string(reviewerRejected)
}

func reviewerStopRecord(rec store.ReviewRecord) bool {
	return rec.Escalation != nil && rec.Escalation.Kind == store.ReviewEscalationTechnical &&
		reviewerStopReason(rec.Escalation.Reason) && rec.ReconciliationCandidate()
}

func unboundReviewerStop(rec store.ReviewRecord, p *HandoffProof) bool {
	return reviewerStopRecord(rec) && rec.ResumeHandoff == nil && rec.SuggestionHandoff == nil && p != nil &&
		p.Source == HandoffFromRecord && p.Label == automationStoppedLabel && p.LabelEventID != "" &&
		p.Round == rec.Round && p.HeadSHA == rec.HeadSHA &&
		len(rec.Effects) == 2 && technicalStopEffects(rec, p.EscalationCommentID, rec.Effects[0], rec.Effects[1])
}

func bindReviewerStop(rec store.ReviewRecord, p *HandoffProof) (store.ReviewRecord, error) {
	effect, err := absentReviewEffect(rec)
	if err != nil {
		return store.ReviewRecord{}, err
	}
	rec.Effects = append([]store.ReviewEffect{effect}, rec.Effects...)
	rec.ResumeHandoff = &store.ReviewResumeHandoff{EscalationCommentID: p.EscalationCommentID, LabelEventID: p.LabelEventID}
	return rec, nil
}

func boundReviewerStop(rec store.ReviewRecord) bool {
	b := rec.ResumeHandoff
	return reviewerStopRecord(rec) && b != nil && b.LandedFix == nil && b.LegacyFix == nil &&
		rec.Verdict != nil && len(rec.Effects) > 2 && !hasRecordedRepair(rec)
}

func stoppedReviewIntent(rec store.ReviewRecord) bool {
	return boundReviewerStop(rec) && rec.HasStoppedReviewIntent()
}

func continuesReviewerStop(rec store.ReviewRecord) bool {
	b := rec.ResumeHandoff
	return reviewerStopRecord(rec) && !hasRecordedRepair(rec) && (b == nil || b.LandedFix == nil && b.LegacyFix == nil)
}

func boundTimelineInput(in ResumeInput, p *HandoffProof) (ResumeInput, error) {
	if in.Record.ResumeHandoff != nil {
		return in, nil
	}
	if p == nil || p.LabelEventID == "" {
		return ResumeInput{}, resumeRefuse(ResumeRefusedHandoff, "the timeline check needs the proven original stop")
	}
	in.Record.ResumeHandoff = &store.ReviewResumeHandoff{EscalationCommentID: p.EscalationCommentID, LabelEventID: p.LabelEventID}
	return in, nil
}

func absentReviewEffect(rec store.ReviewRecord) (store.ReviewEffect, error) {
	key, err := ReviewMarker{Repo: rec.Repository, PR: rec.PR, HeadSHA: rec.HeadSHA, Round: rec.Round, Kind: ReviewMarkerReview}.Key()
	if err != nil {
		return store.ReviewEffect{}, err
	}
	return store.ReviewEffect{
		Key: key, Kind: store.ReviewEffectComment, State: store.ReviewEffectAbsent, Round: rec.Round, HeadSHA: rec.HeadSHA,
	}, nil
}

func reviewBeforeStop(h github.PRHistory, rec store.ReviewRecord, c github.PRComment) bool {
	if !boundReviewerStop(rec) {
		return false
	}
	return slices.ContainsFunc(h.Comments, func(stop github.PRComment) bool {
		return stop.ID == rec.ResumeHandoff.EscalationCommentID && c.CreatedAt.Before(stop.CreatedAt)
	})
}

func (a *ResumeEvidenceAuthorizer) adoptReviewerStop(ctx context.Context, az ResumeAuthorization, records ResumeRecordStore) (ResumeAuthorization, error) {
	bound, err := bindReviewerStop(az.Record, az.Decision.Handoff)
	if err != nil {
		return ResumeAuthorization{}, err
	}
	saved, err := records.Save(bound)
	if err != nil {
		return ResumeAuthorization{}, err
	}
	fresh, err := a.Authorize(ctx)
	if err != nil {
		return ResumeAuthorization{}, err
	}
	if !sameResumeStep(fresh.Decision, az.Decision) || !reflect.DeepEqual(fresh.Record, saved) {
		return ResumeAuthorization{}, ErrResumeRecordChanged
	}
	return fresh, nil
}
