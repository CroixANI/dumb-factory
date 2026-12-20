package delivery

import (
	"slices"

	"dumb-factory/internal/github"
	"dumb-factory/internal/store"
)

func hasRecordedPush(rec store.ReviewRecord) bool {
	return slices.ContainsFunc(rec.Effects, func(e store.ReviewEffect) bool { return e.Kind == store.ReviewEffectPush })
}

// repairedReviewIntent projects the record onto the exact landed repair tip.
// The ordinary writer can leave HeadSHA before the tip, or already at the tip
// after roundStarted. Both forms carry the prior effects of the same round.
func repairedReviewIntent(rec store.ReviewRecord, head string) (store.ReviewRecord, error) {
	moved, later, err := recordHops(rec, head)
	if err != nil {
		return store.ReviewRecord{}, err
	}
	if len(later) != 0 {
		return store.ReviewRecord{}, resumeRefuse(ResumeRefusedUnsettled, "a recorded repair is not on the remote head")
	}
	switch {
	case rec.ResumeHandoff != nil || rec.Escalation != nil || rec.FixSHA != "":
		return store.ReviewRecord{}, resumeRefuse(ResumeRefusedRecord, "the repaired review has fix or handoff evidence")
	case rec.Phase == store.ReviewPhaseReview && rec.Verdict == nil:
	case rec.Phase == store.ReviewPhaseVerdict && rec.Verdict != nil &&
		rec.Verdict.Verdict == store.ReviewVerdictApprove && len(moved) > 0:
	default:
		return store.ReviewRecord{}, resumeRefuse(ResumeRefusedRecord, "the repair does not supersede a review start or an approval")
	}
	rec.Effects = slices.Clone(rec.Effects)
	for i, e := range rec.Effects {
		if e.Round != rec.Round {
			return store.ReviewRecord{}, resumeRefuse(ResumeRefusedRecord, "a repair effect belongs to another round")
		}
		switch {
		case e.Kind == store.ReviewEffectPush && e.Key == repairKey(e.HeadSHA, e.Target) && e.CommentID == "":
			// recordHops has already ruled out any pending push other than
			// the last one landing at the exact observed tip.
			if e.State == store.ReviewEffectPending && len(moved) == 0 {
				return store.ReviewRecord{}, resumeRefuse(ResumeRefusedUnsettled, "the recorded start already advanced over an unconfirmed repair")
			}
			rec.Effects[i].State = store.ReviewEffectConfirmed
		case e.Kind == store.ReviewEffectComment && e.State == store.ReviewEffectConfirmed &&
			e.CommentID != "" && e.Target == "" && e.HeadSHA != head:
			// The fresh history must establish this as an older review.
		default:
			return store.ReviewRecord{}, resumeRefuse(ResumeRefusedUnsettled, "the repaired review holds an unsupported effect")
		}
	}
	rec.HeadSHA, rec.Phase, rec.Verdict = head, store.ReviewPhaseReview, nil
	return rec, nil
}

// checkRepairedReviewHistory verifies that the carried comments are the older
// reviews the repairs replaced. The current head must still be unreviewed.
func checkRepairedReviewHistory(in ResumeInput, rec store.ReviewRecord, head, reviewKey string) error {
	next, err := repairedReviewIntent(rec, head)
	if err != nil {
		return err
	}
	h, viewer := in.History, in.Candidate.Evidence.Viewer
	if rec.Phase == store.ReviewPhaseVerdict {
		if _, err := reviewPublished(in, rec, reviewKey, true); err != nil {
			return err
		}
	}
	older := make(map[string]string)
	var lastID string
	for _, e := range next.Effects {
		if e.Kind != store.ReviewEffectComment {
			continue
		}
		i := slices.IndexFunc(h.Comments, func(c github.PRComment) bool { return c.ID == e.CommentID })
		if i < 0 || !reviewBeforeRepair(next, h.Comments[i]) {
			return resumeRefuse(ResumeRefusedUnsettled, "a carried review comment is missing, changed or outside the repair chain")
		}
		m := ReviewMarker{Repo: rec.Repository, PR: rec.PR, HeadSHA: e.HeadSHA, Round: e.Round, Kind: ReviewMarkerReview}
		id, err := FindReviewMarker(h, viewer, m, h.Comments[i].Body)
		if err != nil || id != e.CommentID {
			return resumeRefuse(ResumeRefusedUnsettled, "a carried review marker is ambiguous or not usable")
		}
		older[e.HeadSHA], lastID = id, id
	}
	for _, e := range next.Effects {
		if e.Kind == store.ReviewEffectPush && reviewShown(h, rec.Repository, rec.PR, e.HeadSHA, older[e.HeadSHA]) {
			return resumeRefuse(ResumeRefusedUnsettled, "the history already shows an unaccounted review of a head in the repair chain")
		}
	}
	if supersededReview(h, viewer, lastID) || escalationMarkerShown(h, rec.Repository, rec.PR, head, rec.Round) {
		return resumeRefuse(ResumeRefusedUnsettled, "the history shows a competing review or escalation of the repaired round")
	}
	return nil
}
