package store

import (
	"errors"
	"slices"
)

func validateBoundReviewStop(rec ReviewRecord) error {
	if rec.Escalation == nil || rec.Escalation.Kind != ReviewEscalationTechnical {
		return errors.New("resume handoff requires a technical escalation")
	}
	n := len(rec.Effects)
	if rec.Phase == ReviewPhasePush {
		n--
	}
	if n < 2 {
		return errors.New("resume handoff requires the original escalation and label")
	}
	escalation, label := rec.Effects[n-2], rec.Effects[n-1]
	stop := rec.ResumeHandoff
	if !confirmedReviewComment(escalation, rec.HeadSHA) || escalation.CommentID != stop.EscalationCommentID ||
		label.Kind != ReviewEffectLabel || label.State != ReviewEffectConfirmed || label.HeadSHA != rec.HeadSHA ||
		label.Target != "automation-stopped" {
		return errors.New("resume handoff effects do not match the original stop")
	}
	prefix := rec.Effects[:n-2]
	switch rec.Phase {
	case ReviewPhaseReview, ReviewPhaseVerdict:
		if len(prefix) == 0 {
			return errors.New("a bound reviewer stop requires a confirmed repair")
		}
	case ReviewPhaseFix, ReviewPhasePush:
		if len(prefix) == 0 || !confirmedReviewComment(prefix[len(prefix)-1], rec.HeadSHA) || rec.Round >= rec.MaxRounds {
			return errors.New("a bound Developer stop requires a confirmed review and a round left")
		}
		review := prefix[len(prefix)-1]
		if review.CommentID == stop.EscalationCommentID {
			return errors.New("the review and the escalation must be distinct")
		}
		prefix = prefix[:len(prefix)-1]
		if rec.Phase == ReviewPhasePush {
			push := rec.Effects[n]
			if push.Kind != ReviewEffectPush || push.HeadSHA != rec.HeadSHA || push.Target != rec.FixSHA ||
				push.State == ReviewEffectAbsent && rec.PreservedFixRef == "" ||
				len(prefix) > 0 && push.Key != "push:"+rec.HeadSHA+":"+rec.FixSHA {
				return errors.New("resume handoff push does not match the intended fix")
			}
		}
	default:
		return errors.New("resume handoff requires a review or fix")
	}
	return validateHandoffRepairPrefix(prefix, rec.HeadSHA, rec.FixSHA)
}

func validateLandedRepairedHandoff(rec ReviewRecord, p *ReviewPreviousRepairedFix) error {
	l := rec.ResumeHandoff.LandedFix
	if p.ReviewedSHA != l.ReviewedSHA || p.FixSHA != l.FixSHA || p.ReviewBodySHA256 != l.ReviewBodySHA256 ||
		len(p.Effects) > MaxReviewEffects-2 {
		return errors.New("the carried repaired fix must agree with the landed handoff")
	}
	n := len(p.Effects)
	review, push := p.Effects[n-2], p.Effects[n-1]
	if !confirmedReviewComment(review, p.ReviewedSHA) || review.CommentID != l.ReviewCommentID ||
		push.Kind != ReviewEffectPush || push.Key != "push:"+p.ReviewedSHA+":"+p.FixSHA ||
		push.HeadSHA != p.ReviewedSHA || push.Target != p.FixSHA {
		return errors.New("a landed repaired handoff requires the actionable review and a single exact fix push")
	}
	return validateHandoffRepairPrefix(p.Effects[:n-2], p.ReviewedSHA, p.FixSHA)
}

// Each repair starts from the previous tip, optionally after a review of
// that tip. The caller has already checked effect rounds and size bounds.
func validateHandoffRepairPrefix(effects []ReviewEffect, head, fix string) error {
	if len(effects) == 0 {
		return nil
	}
	tip := effects[0].HeadSHA
	seen := map[string]bool{tip: true}
	for len(effects) > 0 {
		if confirmedReviewComment(effects[0], tip) {
			effects = effects[1:]
		}
		if len(effects) == 0 {
			return errors.New("a carried review requires a following repair")
		}
		e := effects[0]
		if e.Kind != ReviewEffectPush || e.State != ReviewEffectConfirmed || e.HeadSHA != tip ||
			!validReviewSHA(e.Target) || seen[e.Target] || e.Key != "repair:"+tip+":"+e.Target {
			return errors.New("the confirmed repair effects must form one ordered chain")
		}
		tip, effects = e.Target, effects[1:]
		seen[tip] = true
	}
	if tip != head || seen[fix] {
		return errors.New("the repair chain must end at the reviewed head and precede the fix")
	}
	return nil
}

func confirmedReviewComment(e ReviewEffect, head string) bool {
	return e.Kind == ReviewEffectComment && e.State == ReviewEffectConfirmed && e.HeadSHA == head && e.Target == ""
}

func checkBoundReviewerStopTransition(prev, next ReviewRecord) error {
	if prev.HeadSHA != next.HeadSHA || prev.Round != next.Round || prev.MaxRounds != next.MaxRounds ||
		!slices.Equal(prev.Effects, next.Effects) {
		return errors.New("a bound reviewer stop must keep its original head, round, budget and effects")
	}
	if prev.ResumeHandoff == nil &&
		(prev.Phase != ReviewPhaseReview || next.Phase != ReviewPhaseReview || prev.Escalation == nil ||
			!prev.ReconciliationCandidate() || !next.ReconciliationCandidate()) {
		return errors.New("a reviewer stop can only be adopted from its covered review start")
	}
	if prev.Phase != ReviewPhaseReview &&
		(prev.Phase != ReviewPhaseVerdict || next.Phase != ReviewPhaseVerdict || !sameReviewVerdict(prev.Verdict, next.Verdict)) {
		return errors.New("a bound reviewer stop can only record its local verdict once")
	}
	return nil
}
