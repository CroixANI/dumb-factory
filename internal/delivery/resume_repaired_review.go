package delivery

import (
	"slices"

	"dumb-factory/internal/github"
	"dumb-factory/internal/store"
)

func hasRecordedPush(rec store.ReviewRecord) bool {
	return slices.ContainsFunc(rec.Effects, func(e store.ReviewEffect) bool { return e.Kind == store.ReviewEffectPush })
}

func hasRecordedRepair(rec store.ReviewRecord) bool {
	return slices.ContainsFunc(rec.Effects, func(e store.ReviewEffect) bool {
		return e.Kind == store.ReviewEffectPush && e.Key == repairKey(e.HeadSHA, e.Target)
	})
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
	if rec.Phase == store.ReviewPhaseVerdict {
		if _, err := reviewPublished(in, rec, reviewKey, true); err != nil {
			return err
		}
	}
	last, err := carriedRepairReviews(in, next)
	if err != nil {
		return err
	}
	if supersededReview(in.History, in.Candidate.Evidence.Viewer, last.ID) ||
		escalationMarkerShown(in.History, rec.Repository, rec.PR, head, rec.Round) {
		return resumeRefuse(ResumeRefusedUnsettled, "the history shows a competing review or escalation of the repaired round")
	}
	return nil
}

// carriedRepairReviews checks the ordered effects before the current review.
// The projected record ends at the reviewed head, before any Developer fix.
func carriedRepairReviews(in ResumeInput, rec store.ReviewRecord) (github.PRComment, error) {
	h, viewer := in.History, in.Candidate.Evidence.Viewer
	older := make(map[string]string)
	var last github.PRComment
	for _, e := range rec.Effects {
		if e.Kind != store.ReviewEffectComment {
			continue
		}
		i := slices.IndexFunc(h.Comments, func(c github.PRComment) bool { return c.ID == e.CommentID })
		if i < 0 || !reviewBeforeRepair(rec, h.Comments[i]) {
			return last, resumeRefuse(ResumeRefusedUnsettled, "a carried review comment is missing, changed or outside the repair chain")
		}
		m := ReviewMarker{Repo: rec.Repository, PR: rec.PR, HeadSHA: e.HeadSHA, Round: e.Round, Kind: ReviewMarkerReview}
		id, err := FindReviewMarker(h, viewer, m, h.Comments[i].Body)
		if err != nil || id != e.CommentID || !h.Comments[i].CreatedAt.After(last.CreatedAt) {
			return last, resumeRefuse(ResumeRefusedUnsettled, "a carried review marker or its order is ambiguous")
		}
		older[e.HeadSHA], last = id, h.Comments[i]
	}
	for _, e := range rec.Effects {
		if e.Kind == store.ReviewEffectPush && reviewShown(h, rec.Repository, rec.PR, e.HeadSHA, older[e.HeadSHA]) {
			return last, resumeRefuse(ResumeRefusedUnsettled, "the history already shows an unaccounted review of a head in the repair chain")
		}
	}
	return last, nil
}

// repairedFixEffects splits a round at its actionable review. Only confirmed
// repairs can precede it. A Developer push, then any following repairs, must
// follow it in order. The returned effects incorporate only exact readbacks:
// the actionable comment and, at the final remote tip, the last pending push.
func repairedFixEffects(rec store.ReviewRecord, head, reviewID string) ([]store.ReviewEffect, int, error) {
	m := ReviewMarker{Repo: rec.Repository, PR: rec.PR, HeadSHA: rec.HeadSHA, Round: rec.Round, Kind: ReviewMarkerReview}
	key, err := m.Key()
	if err != nil || reviewID == "" || rec.Escalation != nil || rec.ResumeHandoff != nil {
		return nil, 0, resumeRefuse(ResumeRefusedRecord, "the repaired fix needs an unheld round with an exact review comment")
	}
	effects := slices.Clone(rec.Effects)
	i := slices.IndexFunc(effects, func(e store.ReviewEffect) bool { return e.Key == key })
	confirmed := store.ReviewEffect{Key: key, Kind: store.ReviewEffectComment, State: store.ReviewEffectConfirmed,
		Round: rec.Round, HeadSHA: rec.HeadSHA, CommentID: reviewID}
	pending := confirmed
	pending.State, pending.CommentID = store.ReviewEffectPending, ""
	switch {
	case i == -1 && rec.Phase == store.ReviewPhaseVerdict:
		i = len(effects)
		effects = append(effects, confirmed)
	case i >= 0 && effects[i] == confirmed:
	case i >= 0 && rec.Phase == store.ReviewPhaseVerdict && effects[i] == pending:
		effects[i] = confirmed
	default:
		return nil, 0, resumeRefuse(ResumeRefusedUnsettled, "the repaired fix does not hold the exact actionable comment")
	}
	before := repairPrefix(rec, effects[:i])
	if _, err := repairedReviewIntent(before, rec.HeadSHA); err != nil {
		return nil, 0, err
	}
	after := effects[i+1:]
	if rec.Phase != store.ReviewPhasePush {
		if len(after) != 0 || rec.FixSHA != "" {
			return nil, 0, resumeRefuse(ResumeRefusedRecord, "the repaired fix has effects after its review comment")
		}
		return effects, i, nil
	}
	if len(after) == 0 || after[0].HeadSHA != rec.HeadSHA || after[0].Target != rec.FixSHA ||
		after[0].Key != pushKey(rec.HeadSHA, rec.FixSHA) {
		return nil, 0, resumeRefuse(ResumeRefusedRecord, "the repaired round does not hold its exact Developer push")
	}
	for j, e := range after {
		if e.Kind != store.ReviewEffectPush || e.Round != rec.Round || e.CommentID != "" ||
			j > 0 && e.Key != repairKey(e.HeadSHA, e.Target) {
			return nil, 0, resumeRefuse(ResumeRefusedRecord, "the repaired round has unsupported effects after its review comment")
		}
	}
	moved, later, err := recordHops(rec, head)
	if err != nil {
		return nil, 0, err
	}
	if head == rec.HeadSHA && len(after) == 1 && (after[0].State == store.ReviewEffectPending || unsentPreservedFix(rec)) {
		return effects, i, nil
	}
	if len(later) != 0 || len(moved) != len(after) {
		return nil, 0, resumeRefuse(ResumeRefusedUnsettled, "the remote is not at the final tip of the repaired fix")
	}
	effects[len(effects)-1].State = store.ReviewEffectConfirmed
	return effects, i, nil
}

func repairPrefix(rec store.ReviewRecord, effects []store.ReviewEffect) store.ReviewRecord {
	rec.Phase, rec.Verdict, rec.FixSHA, rec.Effects = store.ReviewPhaseReview, nil, "", effects
	return rec
}

// repairedHandoffRecord separates the ordinary stop's two confirmed effects
// from the repair and review evidence. A resumed Developer may add one push,
// after the stop. The original loop exits at escalation, so no later repair
// belongs to this shape.
func repairedHandoffRecord(rec store.ReviewRecord, escalationID string) (store.ReviewRecord, error) {
	refuse := func() (store.ReviewRecord, error) {
		return store.ReviewRecord{}, resumeRefuse(ResumeRefusedRecord, "the repaired handoff does not match a verified reviewer or Developer stop")
	}
	if rec.Escalation == nil || rec.Escalation.Kind != store.ReviewEscalationTechnical || escalationID == "" {
		return refuse()
	}
	end := len(rec.Effects)
	if rec.Phase == store.ReviewPhasePush {
		end--
	}
	if end < 3 || !technicalStopEffects(rec, escalationID, rec.Effects[end-2], rec.Effects[end-1]) {
		return refuse()
	}
	projected := rec
	projected.Escalation, projected.ResumeHandoff = nil, nil
	switch escalationReason(rec.Escalation.Reason) {
	case reviewerFailed:
		if rec.Phase != store.ReviewPhaseReview && (rec.Phase != store.ReviewPhaseVerdict || rec.ResumeHandoff == nil) {
			return refuse()
		}
		projected = repairPrefix(projected, rec.Effects[:end-2])
	case fixFailed, fixIncomplete, wrongFixBranch:
		// The stop records the original reviewed head and findings. The
		// reported branch and any work on it are never part of the proof.
		if rec.Phase != store.ReviewPhaseFix && (rec.Phase != store.ReviewPhasePush || rec.ResumeHandoff == nil) || end < 4 {
			return refuse()
		}
		tail := rec
		tail.Effects = rec.Effects[end-3:]
		if !technicalHandoffFix(tail, escalationID) {
			return refuse()
		}
		projected.Effects = append(slices.Clone(rec.Effects[:end-2]), rec.Effects[end:]...)
	default:
		return refuse()
	}
	if !hasRecordedRepair(projected) {
		return refuse()
	}
	return projected, nil
}

func checkRepairedReviewHandoff(in ResumeInput, rec store.ReviewRecord, escalation string) error {
	if _, err := repairedReviewIntent(rec, rec.HeadSHA); err != nil {
		return err
	}
	last, err := carriedRepairReviews(in, rec)
	if err != nil {
		return err
	}
	if supersededReview(in.History, in.Candidate.Evidence.Viewer, last.ID) ||
		reviewShown(in.History, rec.Repository, rec.PR, rec.HeadSHA, "") {
		return resumeRefuse(ResumeRefusedUnsettled, "the history already shows a competing review of the repaired round")
	}
	return checkRepairEscalations(in, rec, rec.Effects, escalation)
}

func checkRepairedFixHistory(in ResumeInput, rec store.ReviewRecord, effects []store.ReviewEffect, review int, escalation string) error {
	last, err := carriedRepairReviews(in, repairPrefix(rec, effects[:review]))
	if err != nil {
		return err
	}
	i := slices.IndexFunc(in.History.Comments, func(c github.PRComment) bool { return c.ID == effects[review].CommentID })
	if i < 0 || !in.History.Comments[i].CreatedAt.After(last.CreatedAt) {
		return resumeRefuse(ResumeRefusedUnsettled, "the actionable review is missing or does not follow the carried reviews")
	}
	for _, e := range effects[review+1:] {
		if e.HeadSHA != rec.HeadSHA && reviewShown(in.History, rec.Repository, rec.PR, e.HeadSHA, "") {
			return resumeRefuse(ResumeRefusedUnsettled, "the history already shows a review of an intermediate fix or repair head")
		}
	}
	if escalation != "" && rec.FixSHA != "" && reviewShown(in.History, rec.Repository, rec.PR, rec.FixSHA, "") {
		return resumeRefuse(ResumeRefusedUnsettled, "the history already shows a review of the resumed fix")
	}
	return checkRepairEscalations(in, rec, effects, escalation)
}

func checkRepairEscalations(in ResumeInput, rec store.ReviewRecord, effects []store.ReviewEffect, allowed string) error {
	h := in.History
	if allowed != "" {
		h.Comments = slices.DeleteFunc(slices.Clone(h.Comments), func(c github.PRComment) bool { return c.ID == allowed })
	}
	for _, e := range effects {
		if escalationMarkerShown(h, rec.Repository, rec.PR, e.HeadSHA, rec.Round) ||
			e.Kind == store.ReviewEffectPush && escalationMarkerShown(h, rec.Repository, rec.PR, e.Target, rec.Round) {
			return resumeRefuse(ResumeRefusedUnsettled, "the history shows an unaccounted escalation of the repaired round")
		}
	}
	return nil
}

// reproveRepairedFix restores just the previous round's proof for the next
// review. It checks the stored comment body by digest and still requires its
// original ID, marker, author and position in the fresh history.
func reproveRepairedFix(in ResumeInput, rec store.ReviewRecord, escalation string) ([]store.ReviewEffect, error) {
	p := rec.PreviousRepairedFix
	tip := rec.HeadSHA
	rec.ResumeHandoff = nil
	rec.Round--
	rec.HeadSHA, rec.FixSHA, rec.Effects, rec.Phase = p.ReviewedSHA, p.FixSHA, p.Effects, store.ReviewPhasePush
	m := ReviewMarker{Repo: rec.Repository, PR: rec.PR, HeadSHA: rec.HeadSHA, Round: rec.Round, Kind: ReviewMarkerReview}
	key, err := m.Key()
	if err != nil {
		return nil, err
	}
	for _, c := range in.History.Comments {
		if checkMarkedBody(c.Body, key) != nil || reviewBodyDigest(c.Body) != p.ReviewBodySHA256 {
			continue
		}
		id, err := FindReviewMarker(in.History, in.Candidate.Evidence.Viewer, m, c.Body)
		if err != nil || reviewShown(in.History, rec.Repository, rec.PR, rec.HeadSHA, id) ||
			supersededReview(in.History, in.Candidate.Evidence.Viewer, id) ||
			competingEscalation(in.History, in.Candidate.Evidence.Viewer, rec.Round, escalation) {
			break
		}
		effects, i, err := repairedFixEffects(rec, tip, id)
		if err != nil {
			return nil, err
		}
		if !slices.Equal(effects, p.Effects) || !hasRecordedRepair(rec) || tip == rec.HeadSHA {
			return nil, resumeRefuse(ResumeRefusedUnsettled, "the previous repaired fix is not settled at its final tip")
		}
		return effects, checkRepairedFixHistory(in, rec, effects, i, escalation)
	}
	return nil, resumeRefuse(ResumeRefusedUnsettled, "the previous request for changes is missing, changed or superseded")
}
