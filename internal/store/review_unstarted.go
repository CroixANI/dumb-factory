package store

import "errors"

func validateUnstartedReview(rec ReviewRecord) error {
	if !rec.UnstartedReview {
		return nil
	}
	if rec.Phase != ReviewPhaseReview || rec.Round != 1 || rec.Verdict != nil || len(rec.Effects) != 0 ||
		rec.Escalation != nil || rec.ResumeHandoff != nil || rec.LegacyPromotion != nil || rec.PreviousRepairedFix != nil ||
		len(rec.ResumeFixes) != 0 || rec.ResumedApproval || rec.UnheldReadyAt != nil || rec.PreservedFixRef != "" ||
		!rec.ReconciliationCandidate() || !rec.Interim {
		return errors.New("an unstarted review needs a covered round 1 review phase without effects")
	}
	return nil
}

func checkUnstartedReviewTransition(prev, next ReviewRecord) error {
	switch {
	case next.UnstartedReview && !prev.UnstartedReview:
		return errors.New("a started review cannot become unstarted")
	case !prev.UnstartedReview || next.UnstartedReview:
		return nil
	}
	if next.Phase != ReviewPhaseVerdict || next.Round != prev.Round || next.HeadSHA != prev.HeadSHA ||
		next.MaxRounds != prev.MaxRounds || len(next.Effects) != 1 || next.Effects[0].State != ReviewEffectAbsent ||
		!validResumeReviewComment(next.Effects[0], prev.HeadSHA, prev.Round) {
		return errors.New("an unstarted review can only advance to its verdict with an absent review comment")
	}
	return nil
}
