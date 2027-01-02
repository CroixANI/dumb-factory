package store

import (
	"errors"
	"reflect"
	"slices"
)

func checkReviewTransition(prev, next ReviewRecord) error {
	if prev.SuggestionHandoff != nil || next.SuggestionHandoff != nil {
		return checkSuggestionHandoffTransition(prev, next)
	}
	switch {
	case next.Issue != prev.Issue:
		return errors.New("issue cannot change")
	case next.Branch != prev.Branch:
		return errors.New("branch cannot change")
	case next.Round < prev.Round:
		return errors.New("round cannot decrease")
	case next.MaxRounds > prev.MaxRounds:
		return errors.New("max_rounds cannot grow")
	case next.Interim && !prev.Interim:
		return errors.New("a complete record cannot become interim")
	case next.Coverage != prev.Coverage && (prev.Coverage != ReviewCoverageIntentsV1 || next.Coverage != ReviewCoverageLapsed):
		return errors.New("coverage can only lapse")
	}
	if err := checkReviewResumeHandoffTransition(prev, next); err != nil {
		return err
	}
	if err := checkLegacyPromotionTransition(prev, next); err != nil {
		return err
	}
	if err := checkResumeReviewTransition(prev, next); err != nil {
		return err
	}
	if err := checkUnstartedReviewTransition(prev, next); err != nil {
		return err
	}
	if next.Round != prev.Round {
		if next.PreservedFixRef != "" || prev.PreservedFixRef != "" &&
			(prev.Effects[len(prev.Effects)-1].State != ReviewEffectConfirmed || next.Round != prev.Round+1 ||
				next.HeadSHA != prev.FixSHA || next.Phase != ReviewPhaseReview) {
			return errors.New("a confirmed preserved resume fix can advance only to its next review")
		}
		if p := next.PreviousRepairedFix; p != nil {
			if next.Round != prev.Round+1 || prev.Phase != ReviewPhasePush || next.Phase != ReviewPhaseReview ||
				p.ReviewedSHA != prev.HeadSHA || p.FixSHA != prev.FixSHA {
				return errors.New("the next review must carry the previous repaired fix")
			}
			effects := prev.Effects
			switch {
			case prev.ResumeHandoff != nil && prev.ResumeHandoff.LegacyFix == nil && next.ResumeHandoff != nil:
				n := len(effects)
				effects = append(slices.Clone(effects[:n-3]), effects[n-1])
			case prev.ResumeHandoff != nil || prev.Escalation != nil || next.ResumeHandoff != nil:
				return errors.New("the repaired fix must keep its original handoff")
			}
			if len(p.Effects) != len(effects) {
				return errors.New("the next review must carry every effect of the repaired fix")
			}
			for i, old := range effects {
				if i == len(effects)-1 && old.Kind == ReviewEffectPush && old.State == ReviewEffectPending {
					old.State = ReviewEffectConfirmed
				}
				if p.Effects[i] != old {
					return errors.New("a carried effect changed")
				}
			}
		}
		return nil
	}
	if err := checkPreservedFixTransition(prev, next); err != nil {
		return err
	}
	if !reflect.DeepEqual(prev.PreviousRepairedFix, next.PreviousRepairedFix) {
		return errors.New("the previous repaired fix changed within the round")
	}
	if prev.Escalation != nil && (next.Escalation == nil || *next.Escalation != *prev.Escalation) {
		return errors.New("the escalation of the round cannot change")
	}
	now := make(map[string]ReviewEffect, len(next.Effects))
	for _, e := range next.Effects {
		now[e.Key] = e
	}
	for _, old := range prev.Effects {
		e, ok := now[old.Key]
		switch {
		case !ok:
			return errors.New("an effect of the round was dropped")
		case e.Kind != old.Kind || e.Round != old.Round || e.HeadSHA != old.HeadSHA || e.Target != old.Target:
			return errors.New("an effect of the round changed identity")
		case old.State == ReviewEffectConfirmed && (e.State != ReviewEffectConfirmed || e.CommentID != old.CommentID):
			return errors.New("a confirmed effect changed")
		case old.State == ReviewEffectAbsent && e.State == ReviewEffectConfirmed:
			if prev.PreservedFixRef == "" || old != resumeFixEffect(prev, ReviewEffectAbsent) {
				return errors.New("an absent effect must be pending again before it is confirmed")
			}
		}
	}
	return nil
}

func checkPreservedFixTransition(prev, next ReviewRecord) error {
	switch {
	case prev.PreservedFixRef == "" && next.PreservedFixRef != "":
		if prev.Phase != ReviewPhaseFix || prev.HeadSHA != next.HeadSHA || !sameReviewVerdict(prev.Verdict, next.Verdict) ||
			len(next.Effects) != len(prev.Effects)+1 || !slices.Equal(prev.Effects, next.Effects[:len(prev.Effects)]) ||
			next.Effects[len(prev.Effects)] != resumeFixEffect(next, ReviewEffectAbsent) {
			return errors.New("a preserved fix must be saved as an undispatched result of the fix phase")
		}
	case prev.PreservedFixRef != "":
		if prev.PreservedFixRef != next.PreservedFixRef || prev.HeadSHA != next.HeadSHA || prev.FixSHA != next.FixSHA ||
			!sameReviewVerdict(prev.Verdict, next.Verdict) || len(prev.Effects) != len(next.Effects) {
			return errors.New("the preserved fix evidence cannot change within the round")
		}
		if prev.Effects[len(prev.Effects)-1].State == ReviewEffectPending && next.Effects[len(next.Effects)-1].State == ReviewEffectAbsent {
			return errors.New("a dispatched resume fix cannot become absent")
		}
		if !reflect.DeepEqual(prev.FixChecks, next.FixChecks) && (next.FixChecks == nil ||
			prev.Effects[len(prev.Effects)-1].State != ReviewEffectAbsent || next.Effects[len(next.Effects)-1].State != ReviewEffectAbsent) {
			return errors.New("the check result of a preserved fix can only be replaced before its push is dispatched")
		}
	}
	return nil
}

func checkReviewResumeHandoffTransition(prev, next ReviewRecord) error {
	before, after := prev.ResumeHandoff, next.ResumeHandoff
	if before == nil && after == nil {
		return nil
	}
	if before != nil && (after == nil || before.EscalationCommentID != after.EscalationCommentID || before.LabelEventID != after.LabelEventID) {
		return errors.New("resume handoff binding cannot change")
	}
	if after.LegacyFix != nil {
		if before == nil || before.LegacyFix == nil || *before.LegacyFix != *after.LegacyFix {
			return errors.New("legacy resume handoff evidence cannot be introduced or changed")
		}
	} else if before != nil && before.LegacyFix != nil {
		return errors.New("legacy resume handoff evidence cannot be dropped")
	}
	if before != nil && before.LandedFix != nil {
		if after.LandedFix == nil || *before.LandedFix != *after.LandedFix ||
			prev.Round != next.Round || prev.HeadSHA != next.HeadSHA || prev.MaxRounds != next.MaxRounds ||
			prev.Phase == ReviewPhaseVerdict && (next.Phase != ReviewPhaseVerdict || !sameReviewVerdict(prev.Verdict, next.Verdict)) {
			return errors.New("landed resume fix evidence and saved verdict cannot change")
		}
		if next.hasHeldReviewIntent() {
			switch {
			case prev.Phase == ReviewPhaseReview && next.Effects[0].State == ReviewEffectAbsent:
			case prev.hasHeldReviewIntent() &&
				(prev.Effects[0].State != ReviewEffectPending || next.Effects[0].State != ReviewEffectAbsent):
			default:
				return errors.New("a held review comment intent must start with the verdict and cannot become absent again")
			}
		}
		return nil
	}
	if after.LandedFix != nil {
		landed := after.LandedFix
		if before == nil || prev.Phase != ReviewPhasePush || next.Phase != ReviewPhaseReview ||
			next.Round != prev.Round+1 || next.MaxRounds != prev.MaxRounds ||
			landed.ReviewedSHA != prev.HeadSHA || landed.FixSHA != prev.FixSHA {
			return errors.New("landed resume fix must advance the bound push to the next review")
		}
		if after.LegacyFix == nil {
			n := len(prev.Effects)
			if !prev.ReconciliationCandidate() || !next.ReconciliationCandidate() ||
				landed.ReviewCommentID != prev.Effects[n-4].CommentID || landed.EscalationReason != prev.Escalation.Reason ||
				prev.Effects[n-1].Key != "push:"+prev.HeadSHA+":"+prev.FixSHA ||
				(n > 4) != (next.PreviousRepairedFix != nil) {
				return errors.New("landed resume fix must carry the bound push and its repair evidence into the next review")
			}
			if landed.Preserved && (n != 4 || prev.PreservedFixRef == "" || prev.Effects[n-1] != resumeFixEffect(prev, ReviewEffectConfirmed)) {
				return errors.New("record-backed publication needs the exact confirmed preserved push without repairs")
			}
		} else if landed.Preserved && (prev.PreservedFixRef == "" || prev.Effects[0] != resumeFixEffect(prev, ReviewEffectConfirmed)) {
			return errors.New("landed legacy fix publication needs the confirmed preserved push")
		}
		return nil
	}
	if after.LegacyFix != nil {
		progresses := prev.Phase == ReviewPhaseFix && next.Phase == ReviewPhasePush ||
			prev.PreservedFixRef != "" && next.PreservedFixRef == prev.PreservedFixRef
		if !progresses ||
			prev.HeadSHA != next.HeadSHA || prev.Round != next.Round || prev.MaxRounds != next.MaxRounds ||
			!sameReviewVerdict(prev.Verdict, next.Verdict) {
			return errors.New("a legacy resume fix can only advance to its exact push")
		}
		return nil
	}
	if next.Phase == ReviewPhaseReview || next.Phase == ReviewPhaseVerdict {
		return checkBoundReviewerStopTransition(prev, next)
	}
	if before != nil && (prev.Phase == ReviewPhaseReview || prev.Phase == ReviewPhaseVerdict) && !startsStoppedReviewFix(prev, next) {
		return errors.New("a bound reviewer stop can only record its local verdict or start the fix of its confirmed review")
	}
	if prev.HeadSHA != next.HeadSHA || prev.Round != next.Round || prev.MaxRounds != next.MaxRounds ||
		!sameReviewVerdict(prev.Verdict, next.Verdict) {
		return errors.New("resume handoff must keep the original head, round, budget and verdict")
	}
	if before == nil {
		if next.Phase != ReviewPhaseFix || prev.Phase != ReviewPhaseVerdict && prev.Phase != ReviewPhaseFix ||
			prev.Escalation == nil || !prev.ReconciliationCandidate() || !next.ReconciliationCandidate() ||
			!slices.Equal(prev.Effects, next.Effects) {
			return errors.New("resume handoff can only be adopted at the start of the recorded fix")
		}
	} else if prev.Phase == ReviewPhaseFix && next.Phase == ReviewPhasePush && next.PreservedFixRef == "" &&
		next.Effects[len(next.Effects)-1].State != ReviewEffectPending {
		return errors.New("a new resume fix push starts pending")
	}
	return nil
}

func sameReviewVerdict(a, b *ReviewVerdict) bool {
	return a != nil && b != nil && a.Verdict == b.Verdict && a.Provider == b.Provider &&
		a.BaseSHA == b.BaseSHA && a.BasePinned == b.BasePinned && a.Model == b.Model && a.Summary == b.Summary && slices.Equal(a.Findings, b.Findings)
}
