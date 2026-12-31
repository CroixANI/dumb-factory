package delivery

import (
	"errors"
	"slices"

	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
)

func recordedHandoffReviewDecision(in ResumeInput, rec store.ReviewRecord, proof *HandoffProof, reviewID string) (ResumeDecision, error) {
	b := rec.ResumeHandoff
	if !matchesBoundHandoff(b, proof, rec.Round-1, b.LandedFix.ReviewedSHA) {
		return ResumeDecision{}, resumeRefuse(ResumeRefusedHandoff, "the original technical stop differs from the recorded handoff")
	}
	if reviewShown(in.History, rec.Repository, rec.PR, rec.HeadSHA, "") ||
		competingEscalation(in.History, in.Candidate.Evidence.Viewer, rec.Round, "") ||
		escalationMarkerShown(in.History, rec.Repository, rec.PR, rec.HeadSHA, rec.Round) {
		return ResumeDecision{}, resumeRefuse(ResumeRefusedUnsettled, "the history already shows a competing review or escalation of the next round")
	}
	maxRounds := min(rec.MaxRounds, in.ConfiguredMaxRounds)
	if rec.Round > maxRounds {
		return ResumeDecision{}, resumeRefuse(ResumeRefusedRounds, "the reviewed round exceeds the effective budget")
	}
	d := ResumeDecision{
		Action: ResumeActionPublishReview, Round: rec.Round, MaxRounds: maxRounds, RecordedMax: rec.MaxRounds,
		HeadSHA: rec.HeadSHA, Handoff: proof, reviewCommentID: reviewID,
		Provider: rec.Verdict.Provider, Model: rec.Verdict.Model, Review: reviewResult(rec.Verdict),
	}
	d.Action = heldReviewAction(d)
	return d, nil
}

func heldReviewAction(d ResumeDecision) ResumeAction {
	switch {
	case d.reviewCommentID == "":
		return ResumeActionPublishReview
	case d.Review.Verdict == runner.VerdictApprove:
		return ResumeActionPromote
	default:
		return ResumeActionHandoff
	}
}

func heldReviewHistory(in ResumeInput, rec store.ReviewRecord) (github.PRHistory, string, error) {
	h, e := in.History, rec.Effects[0]
	m := ReviewMarker{Repo: rec.Repository, PR: rec.PR, HeadSHA: rec.HeadSHA, Round: rec.Round, Kind: ReviewMarkerReview}
	key, err := m.Key()
	if err != nil || e.Key != key {
		return github.PRHistory{}, "", resumeRefuse(ResumeRefusedRecord, "the held review intent has the wrong marker")
	}
	body, err := recordedReviewBody(rec, m)
	if err != nil {
		return github.PRHistory{}, "", resumeRefuse(ResumeRefusedRecord, "the stored held review cannot be rendered as its marked comment")
	}
	id, err := FindReviewMarker(h, in.Candidate.Evidence.Viewer, m, body)
	switch {
	case e.State == store.ReviewEffectAbsent && errors.Is(err, ErrReviewMarkerAbsent):
		return h, "", nil
	case err != nil || e.State != store.ReviewEffectPending && e.State != store.ReviewEffectConfirmed ||
		e.State == store.ReviewEffectConfirmed && e.CommentID != id:
		return github.PRHistory{}, "", resumeRefuse(ResumeRefusedUnsettled, "the held review does not match the recorded comment intent")
	}
	h, err = withoutHeldReview(h, id, rec.ResumeHandoff.LabelEventID)
	return h, id, err
}

func withoutHeldReview(h github.PRHistory, id, labelEventID string) (github.PRHistory, error) {
	event := slices.IndexFunc(h.LabelEvents, func(e github.PRLabelEvent) bool { return e.ID == labelEventID })
	comment := slices.IndexFunc(h.Comments, func(c github.PRComment) bool { return c.ID == id })
	if event < 0 || comment < 0 || !h.Comments[comment].CreatedAt.After(h.LabelEvents[event].CreatedAt) {
		return github.PRHistory{}, resumeRefuse(ResumeRefusedHandoff, "the held review is not proven later than the original hold label")
	}
	h.Comments = slices.Delete(slices.Clone(h.Comments), comment, comment+1)
	return h, nil
}
