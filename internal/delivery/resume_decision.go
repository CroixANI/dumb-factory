package delivery

import (
	"errors"
	"fmt"

	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
)

const (
	ResumeRefusedEvidence  ResumeRefusalCode = "evidence"
	ResumeRefusedHandoff   ResumeRefusalCode = "handoff"
	ResumeRefusedRecord    ResumeRefusalCode = "record"
	ResumeRefusedRounds    ResumeRefusalCode = "rounds"
	ResumeRefusedUnsettled ResumeRefusalCode = "unsettled"
	ResumeRefusedForeign   ResumeRefusalCode = "foreign"
	ResumeRefusedNoStep    ResumeRefusalCode = "no-step"
)

type ResumeAction string

const (
	ResumeActionReview        ResumeAction = "review"
	ResumeActionPublishReview ResumeAction = "publish-review"
	ResumeActionFix           ResumeAction = "fix"
	ResumeActionPushFix       ResumeAction = "push-fix"
	ResumeActionPromote       ResumeAction = "promote"
)

type ResumeInput struct {
	Candidate           ResumeCandidate
	History             github.PRHistory
	Record              store.ReviewRecord
	RecordErr           error
	ConfiguredMaxRounds int
}

type ResumeDecision struct {
	Action                        ResumeAction
	Round, MaxRounds, RecordedMax int
	HeadSHA                       string
	FixSHA                        string
	Provider, Model               string
	Review                        *runner.ReviewResult
	reviewCommentID               string
	repairEffects                 []store.ReviewEffect
	resumeFixes                   []store.ReviewResumeFix
	Legacy                        bool
	Handoff                       *HandoffProof
}

func resumeRefuse(code ResumeRefusalCode, format string, args ...any) *ResumeRefusal {
	return &ResumeRefusal{Code: code, Detail: fmt.Sprintf(format, args...)}
}

func DecideResume(in ResumeInput) (ResumeDecision, error) {
	c := in.Candidate
	if in.ConfiguredMaxRounds <= 0 {
		return ResumeDecision{}, resumeRefuse(ResumeRefusedRounds, "configured round budget is not positive")
	}
	label := heldLabel(c.Evidence)
	if err := resumeGates(c, label); err != nil {
		return ResumeDecision{}, err
	}
	var incoherent *HandoffRefusal
	if err := handoffContext(HandoffInput{Candidate: c, History: in.History}); errors.As(err, &incoherent) {
		return ResumeDecision{}, resumeRefuse(ResumeRefusedEvidence, "%s", incoherent.Detail)
	}

	var rec *store.ReviewRecord
	switch {
	case in.RecordErr == nil && in.Record.Revision > 0 && in.Record.LegacyPromotion != nil:
		return ResumeDecision{}, resumeRefuse(ResumeRefusedUnsettled, "the held promotion journal requires dedicated reconciliation")
	case in.RecordErr == nil && in.Record.Revision > 0 && in.Record.UnheldReadyAt != nil:
		return ResumeDecision{}, resumeRefuse(ResumeRefusedUnsettled, "the unheld promotion journal requires dedicated reconciliation")
	case in.RecordErr == nil && in.Record.Revision > 0:
		rec = &in.Record
	case errors.Is(in.RecordErr, store.ErrReviewRecordMissing):
	default:
		return ResumeDecision{}, resumeRefuse(ResumeRefusedRecord, "%s", recordLoadProblem(in.RecordErr))
	}
	if rec != nil && rec.ResumeHandoff != nil && rec.ResumeHandoff.LegacyFix != nil {
		return adoptedLegacyDecision(in, label, *rec)
	}

	proofInput := in
	var approvalID string
	if rec != nil && rec.HasRecordedHandoffApprovalIntent() && label != "" {
		var err error
		proofInput.History, approvalID, err = heldApprovalHistory(in, *rec)
		if err != nil {
			return ResumeDecision{}, err
		}
	}
	var proof *HandoffProof
	switch {
	case label != "":
		p, err := resumeHandoffProof(proofInput, label, rec)
		if err != nil {
			return ResumeDecision{}, err
		}
		proof = &p
	case rec == nil:
		return ResumeDecision{}, resumeRefuse(ResumeRefusedNoStep, "no review record and no hold label: nothing shows an interrupted automated review")
	case rec.Escalation != nil || rec.ResumeHandoff != nil:
		return ResumeDecision{}, resumeRefuse(ResumeRefusedHandoff, "the record escalated but no hold label is on the pull request")
	}

	var d ResumeDecision
	if rec == nil {
		if proof.Legacy.Failure != LegacyFixFailed {
			return ResumeDecision{}, resumeRefuse(ResumeRefusedNoStep, "a legacy Ready failure is not resumed: no transition evidence excludes a manual Ready and Draft again")
		}
		if reviewShown(in.History, c.Repo, c.Number, c.Head, proof.Legacy.ReviewCommentID) {
			return ResumeDecision{}, resumeRefuse(ResumeRefusedUnsettled, "the history holds a competing review of the legacy head")
		}
		d = legacyDecision(*proof.Legacy)
	} else if rec.HasRecordedHandoffApprovalIntent() {
		return recordedHandoffApprovalDecision(proofInput, *rec, proof, approvalID)
	} else {
		escalation := ""
		if proof != nil {
			escalation = proof.EscalationCommentID
		}
		var err error
		if d, err = recordDecision(in, *rec, escalation); err != nil {
			return ResumeDecision{}, err
		}
	}
	if d.Action == ResumeActionFix && suggestionOnlyRequest(d.Review) {
		return ResumeDecision{}, resumeRefuse(ResumeRefusedHandoff, string(suggestionOnlyVerdict))
	}
	d.Handoff = proof
	return d, nil
}

func heldLabel(ev github.PREligibilityEvidence) string {
	switch {
	case ev.HasLabel(needsHumanReviewLabel):
		return needsHumanReviewLabel
	case ev.HasLabel(automationStoppedLabel):
		return automationStoppedLabel
	}
	return ""
}

func resumeGates(c ResumeCandidate, label string) error {
	exempt := ResumeRefusedHumanHold
	if label == automationStoppedLabel {
		exempt = ResumeRefusedAutomationStopped
	}
	var rest []ResumeRefusal
	for _, r := range CheckResumeEligibility(c).Refusals {
		if label == "" || r.Code != exempt {
			rest = append(rest, r)
		}
	}
	if len(rest) == 0 {
		return nil
	}
	r := rest[0]
	if len(rest) > 1 {
		r.Detail += fmt.Sprintf(" (and %d more refusals)", len(rest)-1)
	}
	return &r
}

func recordLoadProblem(err error) string {
	switch {
	case err == nil:
		return "the record load result holds no record"
	case errors.Is(err, store.ErrReviewRecordCorrupt):
		return "the review record is corrupt and blocks automated recovery"
	case errors.Is(err, store.ErrReviewRecordVersion):
		return "the review record has an unsupported schema version"
	case errors.Is(err, store.ErrReviewRecordIdentity):
		return "the review record belongs to another repository or pull request"
	}
	return "the review record could not be read"
}
