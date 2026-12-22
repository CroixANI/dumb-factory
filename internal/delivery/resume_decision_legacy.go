package delivery

import (
	"reflect"
	"strings"

	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
)

func legacyDecision(lr LegacyReview) ResumeDecision {
	return ResumeDecision{
		Action: ResumeActionFix, Round: lr.Round, MaxRounds: lr.Max, RecordedMax: lr.RecordedMax, HeadSHA: strings.ToLower(lr.HeadSHA), Legacy: true,
		Provider: lr.Provider, Model: lr.Model,
		Review: &runner.ReviewResult{Verdict: lr.Verdict, Summary: lr.Summary, Comments: lr.Findings},
	}
}

func adoptedLegacyDecision(in ResumeInput, label string, rec store.ReviewRecord) (ResumeDecision, error) {
	c, h, b := in.Candidate, in.History, rec.ResumeHandoff
	if problem := recordBindingProblem(&rec, c); problem != "" {
		return ResumeDecision{}, resumeRefuse(ResumeRefusedRecord, "%s", problem)
	}
	if label != b.LegacyFix.Label {
		return ResumeDecision{}, resumeRefuse(ResumeRefusedHandoff, "the original legacy hold label is missing or changed")
	}
	head, reviewed, originalRound := strings.ToLower(c.Head), rec.HeadSHA, rec.Round
	if landed := b.LandedFix; landed != nil {
		if head != landed.FixSHA || rec.HeadSHA != landed.FixSHA {
			return ResumeDecision{}, resumeRefuse(ResumeRefusedForeign, "the current head is not the landed legacy fix")
		}
		reviewed, originalRound = landed.ReviewedSHA, rec.Round-1
	} else if head != reviewed && (rec.Phase != store.ReviewPhasePush || head != rec.FixSHA) {
		return ResumeDecision{}, resumeRefuse(ResumeRefusedForeign, "the current head is neither the original legacy head nor its recorded fix")
	}
	hasApproval := rec.HasLegacyApprovalIntent()
	var approvalID string
	if hasApproval {
		var err error
		h, approvalID, err = heldApprovalHistory(in, rec)
		if err != nil {
			return ResumeDecision{}, err
		}
	}
	c.Head, c.Evidence.HeadSHA, c.Claim.HeadSHA, h.HeadSHA = reviewed, reviewed, reviewed, reviewed
	p, err := proveResumeHandoff(HandoffInput{Candidate: c, History: h, Label: label, ConfiguredMaxRounds: in.ConfiguredMaxRounds})
	if err != nil {
		return ResumeDecision{}, err
	}
	if !matchesLegacyHandoff(b, &p, originalRound, reviewed, rec.MaxRounds) {
		return ResumeDecision{}, resumeRefuse(ResumeRefusedHandoff, "the original legacy review, escalation or label event differs from the checkpoint")
	}
	if reviewShown(h, c.Repo, c.Number, reviewed, p.Legacy.ReviewCommentID) {
		return ResumeDecision{}, resumeRefuse(ResumeRefusedUnsettled, "the history holds a competing review of the legacy head")
	}

	d := ResumeDecision{
		HeadSHA: head, Round: originalRound + 1,
		RecordedMax: rec.MaxRounds, MaxRounds: p.Legacy.Max, Legacy: true, Handoff: &p,
	}
	if b.LandedFix == nil {
		if rec.Verdict == nil {
			return ResumeDecision{}, resumeRefuse(ResumeRefusedRecord, "the legacy record has no request for changes")
		}
		original := legacyDecision(*p.Legacy)
		if original.Provider != rec.Verdict.Provider || original.Model != rec.Verdict.Model ||
			!reflect.DeepEqual(original.Review, reviewResult(rec.Verdict)) {
			return ResumeDecision{}, resumeRefuse(ResumeRefusedHandoff, "the original request for changes differs from the checkpoint")
		}
		if rec.Phase == store.ReviewPhaseFix {
			original.Handoff = &p
			return original, nil
		}
		if head == reviewed {
			if !unsentPreservedFix(rec) {
				return ResumeDecision{}, resumeRefuse(ResumeRefusedUnsettled, "the legacy fix push has no proof it was never sent")
			}
			d.Action, d.FixSHA, d.Round = ResumeActionPushFix, rec.FixSHA, originalRound
			return d, nil
		}
	}
	if reviewShown(h, c.Repo, c.Number, head, "") ||
		competingEscalation(h, c.Evidence.Viewer, d.Round, "") ||
		escalationMarkerShown(h, c.Repo, c.Number, head, d.Round) {
		return ResumeDecision{}, resumeRefuse(ResumeRefusedUnsettled, "the history already shows a review or escalation of the next round")
	}
	if rec.Phase == store.ReviewPhaseVerdict {
		if hasApproval {
			d.Action, d.reviewCommentID = ResumeActionPublishReview, approvalID
			d.Provider, d.Model, d.Review = rec.Verdict.Provider, rec.Verdict.Model, reviewResult(rec.Verdict)
			if approvalID != "" {
				d.Action = ResumeActionPromote
			}
			return d, nil
		}
		return ResumeDecision{}, resumeRefuse(ResumeRefusedUnsettled, "the next legacy review verdict is saved but the comment outcome is not established")
	}
	d.Action = ResumeActionReview
	return d, nil
}

func matchesLegacyHandoff(b *store.ReviewResumeHandoff, p *HandoffProof, round int, head string, budget int) bool {
	return p != nil && p.Source == HandoffFromComments && p.Legacy != nil && p.Legacy.Failure == LegacyFixFailed &&
		p.Round == round && p.HeadSHA == head && p.Legacy.RecordedMax == budget &&
		p.Label == b.LegacyFix.Label && p.legacyFix == *b.LegacyFix &&
		p.EscalationCommentID == b.EscalationCommentID && p.LabelEventID == b.LabelEventID
}
