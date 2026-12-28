package delivery

import (
	"slices"
	"strings"

	"dumb-factory/internal/store"
)

func recordDecision(in ResumeInput, rec store.ReviewRecord, escalation string) (ResumeDecision, error) {
	c := in.Candidate
	if problem := recordIdentityProblem(&rec, c); problem != "" {
		return ResumeDecision{}, resumeRefuse(ResumeRefusedRecord, "%s", problem)
	}
	verdict := ""
	if rec.Verdict != nil {
		verdict = rec.Verdict.Verdict
	}
	reviewKey, keyErr := ReviewMarker{Repo: rec.Repository, PR: rec.PR, HeadSHA: rec.HeadSHA, Round: rec.Round, Kind: ReviewMarkerReview}.Key()
	fits := false
	switch rec.Phase {
	case store.ReviewPhaseReview:
		fits = rec.Verdict == nil
	case store.ReviewPhaseVerdict:
		fits = verdict != ""
	case store.ReviewPhaseFix, store.ReviewPhasePush:
		fits = verdict == store.ReviewVerdictRequestChanges
	case store.ReviewPhaseApproved:
		fits = verdict == store.ReviewVerdictApprove
	}
	if !fits || keyErr != nil {
		return ResumeDecision{}, resumeRefuse(ResumeRefusedRecord, "the record does not describe a known phase of a review")
	}
	followupRound := rec.Round + 1
	if suggestionOnlyRequest(reviewResult(rec.Verdict)) {
		followupRound = rec.Round
	}

	if competingEscalation(in.History, in.Candidate.Evidence.Viewer, rec.Round, escalation) {
		return ResumeDecision{}, resumeRefuse(ResumeRefusedUnsettled, "the history holds an escalation of this round that the record does not hold, so the record is stale")
	}
	head := strings.ToLower(c.Evidence.HeadSHA)
	if rec.ResumeHandoff != nil && rec.ResumeHandoff.LandedFix != nil &&
		escalationMarkerShown(in.History, rec.Repository, rec.PR, head, rec.Round) {
		return ResumeDecision{}, resumeRefuse(ResumeRefusedUnsettled, "the history holds an escalation marker for the next review")
	}
	d := ResumeDecision{Round: rec.Round, MaxRounds: min(rec.MaxRounds, in.ConfiguredMaxRounds), RecordedMax: rec.MaxRounds, HeadSHA: head,
		resumeFixes: slices.Clone(rec.ResumeFixes)}
	repairRecord := rec
	if hasRecordedRepair(rec) && escalation != "" {
		var err error
		repairRecord, err = repairedHandoffRecord(rec, escalation)
		if err != nil {
			return ResumeDecision{}, err
		}
		if repairRecord.Phase == store.ReviewPhaseReview {
			if head != rec.HeadSHA {
				return ResumeDecision{}, resumeRefuse(ResumeRefusedForeign, "the repaired reviewer stop is not at its verified head")
			}
			if err := checkUnreviewedRepairHistory(in, repairRecord, escalation); err != nil {
				return ResumeDecision{}, err
			}
			d.repairEffects = slices.Clone(repairRecord.Effects)
		}
	}
	proveRepairedReview := func(id string) error {
		if !hasRecordedRepair(repairRecord) {
			return nil
		}
		effects, review, err := repairedFixEffects(repairRecord, head, id)
		if err != nil {
			return err
		}
		d.repairEffects = effects
		return checkRepairedFixHistory(in, repairRecord, effects, review, escalation)
	}
	unreviewed := func(heads ...string) error {
		for _, h := range heads {
			if reviewShown(in.History, rec.Repository, rec.PR, h, "") {
				return resumeRefuse(ResumeRefusedUnsettled, "the history already shows a review of the head to be reviewed, so the record is stale")
			}
		}
		return nil
	}
	step := func(action ResumeAction, round int) (ResumeDecision, error) {
		if round > d.MaxRounds {
			return ResumeDecision{}, resumeRefuse(ResumeRefusedRounds, "no review round remains: round %d exceeds the budget of %d", round, d.MaxRounds)
		}
		d.Action = action
		if action != ResumeActionReview && action != ResumeActionPushFix {
			d.Provider, d.Model, d.Review = rec.Verdict.Provider, rec.Verdict.Model, reviewResult(rec.Verdict)
		}
		return d, nil
	}

	moved, later, err := recordHops(rec, head)
	if err != nil {
		return ResumeDecision{}, err
	}
	for i, h := range moved {
		repairs := rec.Phase == store.ReviewPhaseReview || rec.Phase == store.ReviewPhaseVerdict || rec.Phase == store.ReviewPhasePush
		if h.fix != (rec.Phase == store.ReviewPhasePush && i == 0) || !h.fix && !repairs {
			return ResumeDecision{}, resumeRefuse(ResumeRefusedRecord, "a recorded push does not fit the %s phase", rec.Phase)
		}
	}
	if len(later) > 0 && (rec.Phase != store.ReviewPhasePush || len(moved) > 0 || !later[0].fix) {
		return ResumeDecision{}, resumeRefuse(ResumeRefusedUnsettled, "a recorded push is not on the remote head and is not the pending fix push")
	}
	if err := pendingProblem(rec, reviewKey); err != nil {
		return ResumeDecision{}, err
	}
	if rec.PreviousRepairedFix != nil && (rec.Phase == store.ReviewPhaseReview || rec.ResumeHandoff != nil) {
		if head != rec.HeadSHA || escalationMarkerShown(in.History, rec.Repository, rec.PR, head, rec.Round) {
			return ResumeDecision{}, resumeRefuse(ResumeRefusedUnsettled, "the next review is no longer at its verified repair tip without an escalation")
		}
		d.repairEffects, err = reproveRepairedFix(in, rec, escalation)
		if err != nil {
			return ResumeDecision{}, err
		}
	}
	if rec.ResumeHandoff != nil && rec.ResumeHandoff.LandedFix != nil && rec.Phase == store.ReviewPhaseVerdict {
		return ResumeDecision{}, resumeRefuse(ResumeRefusedUnsettled, "the landed handoff verdict has no resume-owned approval intent")
	}

	switch rec.Phase {
	case store.ReviewPhaseReview:
		if hasEffect(rec, reviewKey) {
			return ResumeDecision{}, resumeRefuse(ResumeRefusedRecord, "a review comment is recorded before any verdict")
		}
		if len(rec.ResumeFixes) != 0 {
			if err := checkResumeReviewHistory(in, rec, ""); err != nil {
				return ResumeDecision{}, err
			}
		} else if err := unreviewed(rec.HeadSHA, head); err != nil {
			return ResumeDecision{}, err
		}
		if escalation == "" && rec.ResumeHandoff == nil && hasRecordedPush(rec) {
			if err := checkRepairedReviewHistory(in, rec, head, reviewKey); err != nil {
				return ResumeDecision{}, err
			}
		}
		return step(ResumeActionReview, rec.Round)

	case store.ReviewPhaseVerdict:
		approved := verdict == store.ReviewVerdictApprove
		if len(moved) > 0 {
			if !approved {
				return ResumeDecision{}, resumeRefuse(ResumeRefusedRecord, "the head moved after a request for changes")
			}
			if err := unreviewed(head); err != nil {
				return ResumeDecision{}, err
			}
			if escalation == "" && rec.ResumeHandoff == nil {
				if err := checkRepairedReviewHistory(in, rec, head, reviewKey); err != nil {
					return ResumeDecision{}, err
				}
			}
			return step(ResumeActionReview, rec.Round)
		}
		id, err := reviewPublished(in, rec, reviewKey, false)
		ordinary := escalation == "" && rec.ResumeHandoff == nil
		switch {
		case err != nil:
			return ResumeDecision{}, err
		case !approved && followupRound > d.MaxRounds:
			return step(ResumeActionFix, followupRound)
		case id == "":
			if ordinary && hasRecordedRepair(rec) {
				last := len(rec.Effects) - 1
				if rec.Effects[last].Key != reviewKey {
					return ResumeDecision{}, resumeRefuse(ResumeRefusedUnsettled, "the repaired round has effects after its absent review comment")
				}
				prefix := repairPrefix(rec, rec.Effects[:last])
				if err := checkUnreviewedRepairHistory(in, prefix, ""); err != nil {
					return ResumeDecision{}, err
				}
				d.repairEffects = slices.Clone(prefix.Effects)
			}
			return step(ResumeActionPublishReview, 0)
		}
		d.reviewCommentID = id
		if !approved || ordinary {
			if err := proveRepairedReview(id); err != nil {
				return ResumeDecision{}, err
			}
		}
		if approved {
			return step(ResumeActionPromote, 0)
		}
		return step(ResumeActionFix, followupRound)

	case store.ReviewPhaseFix:
		id, err := reviewPublished(in, rec, reviewKey, true)
		if err != nil {
			return ResumeDecision{}, err
		}
		d.reviewCommentID = id
		if err := proveRepairedReview(id); err != nil {
			return ResumeDecision{}, err
		}
		return step(ResumeActionFix, followupRound)

	case store.ReviewPhasePush:
		id, err := reviewPublished(in, rec, reviewKey, true)
		if err != nil {
			return ResumeDecision{}, err
		}
		if err := proveRepairedReview(id); err != nil {
			return ResumeDecision{}, err
		}
		fix := later
		if len(moved) > 0 {
			fix = moved[:1]
		}
		if len(fix) == 0 || fix[0].from != rec.HeadSHA || fix[0].to != rec.FixSHA {
			return ResumeDecision{}, resumeRefuse(ResumeRefusedRecord, "the push phase records no push of its fix commit")
		}
		if len(moved) > 0 {
			d.resumeFixes, err = nextResumeReview(in, rec, reviewKey, id)
			if err != nil {
				return ResumeDecision{}, err
			}
			if len(d.resumeFixes) == 0 {
				if err := unreviewed(head); err != nil {
					return ResumeDecision{}, err
				}
			}
			d.Round = rec.Round + 1
			if competingEscalation(in.History, c.Evidence.Viewer, d.Round, "") ||
				(rec.ResumeHandoff != nil || len(d.repairEffects) > 0) && escalationMarkerShown(in.History, rec.Repository, rec.PR, head, d.Round) {
				return ResumeDecision{}, resumeRefuse(ResumeRefusedUnsettled, "the history already holds an escalation of the next round")
			}
			return step(ResumeActionReview, d.Round)
		}
		if followupRound > d.MaxRounds {
			return step(ResumeActionPushFix, followupRound)
		}
		if !unsentPreservedFix(rec) {
			return ResumeDecision{}, resumeRefuse(ResumeRefusedUnsettled, "the fix push has no proof it was never sent")
		}
		d.FixSHA = rec.FixSHA
		return step(ResumeActionPushFix, followupRound)

	default:
		if _, err := reviewPublished(in, rec, reviewKey, true); err != nil {
			return ResumeDecision{}, err
		}
		for _, e := range rec.Effects {
			if e.Kind == store.ReviewEffectReady && e.State == store.ReviewEffectConfirmed {
				return ResumeDecision{}, resumeRefuse(ResumeRefusedUnsettled, "the record confirms Ready but the pull request is a Draft")
			}
		}
		return step(ResumeActionPromote, 0)
	}
}
