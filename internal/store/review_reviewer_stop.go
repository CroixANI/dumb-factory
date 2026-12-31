package store

import (
	"errors"
	"slices"
)

func (rec ReviewRecord) HasStoppedReviewIntent() bool {
	b := rec.ResumeHandoff
	if b == nil || b.LandedFix != nil || b.LegacyFix != nil || rec.Phase != ReviewPhaseVerdict || rec.Verdict == nil ||
		rec.Escalation == nil || !rec.ReconciliationCandidate() || len(rec.Effects) != 3 {
		return false
	}
	e := rec.Effects[0]
	return validResumeReviewComment(e, rec.HeadSHA, rec.Round) &&
		e.CommentID != b.EscalationCommentID && e.CommentID != b.LabelEventID
}

func (rec ReviewRecord) HasConfirmedRecordedApproval() bool {
	return (rec.HasRecordedHandoffApprovalIntent() ||
		rec.HasStoppedReviewIntent() && rec.Verdict.Verdict == ReviewVerdictApprove) &&
		rec.Effects[0].State == ReviewEffectConfirmed
}

func checkStoppedReviewTransition(prev, next ReviewRecord) error {
	if prev.HeadSHA != next.HeadSHA || prev.Round != next.Round || prev.MaxRounds != next.MaxRounds {
		return errors.New("a stopped review must keep its original head, round and budget")
	}
	if prev.ResumeHandoff == nil {
		started := prev.Phase == ReviewPhaseReview ||
			prev.Phase == ReviewPhaseVerdict && sameReviewVerdict(prev.Verdict, next.Verdict)
		if !started || prev.Escalation == nil || !prev.ReconciliationCandidate() ||
			next.Effects[0].State != ReviewEffectAbsent || !slices.Equal(prev.Effects, next.Effects[1:]) {
			return errors.New("a stopped review can only add its verdict and an absent review comment to the original stop")
		}
		return nil
	}
	if !prev.HasStoppedReviewIntent() || !sameReviewVerdict(prev.Verdict, next.Verdict) ||
		!slices.Equal(prev.Effects[1:], next.Effects[1:]) ||
		prev.Effects[0].State == ReviewEffectPending && next.Effects[0].State == ReviewEffectAbsent {
		return errors.New("a stopped review must keep its verdict and stop, and its comment cannot become absent again")
	}
	return nil
}

func startsStoppedReviewFix(prev, next ReviewRecord) bool {
	return prev.HasStoppedReviewIntent() && prev.Effects[0].State == ReviewEffectConfirmed &&
		next.Phase == ReviewPhaseFix && slices.Equal(prev.Effects, next.Effects)
}
