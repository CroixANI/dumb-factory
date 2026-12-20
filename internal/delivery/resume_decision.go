package delivery

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"dumb-factory/internal/git"
	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
)

// Refusal codes of DecideResume beside the codes of CheckResumeEligibility,
// whose refusals it passes on. The codes are stable.
const (
	// ResumeRefusedEvidence means the history and the evidence are not one
	// coherent snapshot of the pull request.
	ResumeRefusedEvidence ResumeRefusalCode = "evidence"
	// ResumeRefusedHandoff means a hold label, or the escalation of the record,
	// is not proven to be the automatic technical handoff; Err is the cause.
	ResumeRefusedHandoff ResumeRefusalCode = "handoff"
	// ResumeRefusedRecord means the review record is unreadable, foreign,
	// uncovered or lapsed, or contradicts itself.
	ResumeRefusedRecord ResumeRefusalCode = "record"
	// ResumeRefusedRounds means no review round remains within the budget.
	ResumeRefusedRounds ResumeRefusalCode = "rounds"
	// ResumeRefusedUnsettled means a write of the record cannot be settled by
	// the fresh reads: it is unrecorded, ambiguous or contradicted.
	ResumeRefusedUnsettled ResumeRefusalCode = "unsettled"
	// ResumeRefusedForeign means the head is not one the record explains: a
	// foreign commit, a rewritten branch or a lost push.
	ResumeRefusedForeign ResumeRefusalCode = "foreign"
	// ResumeRefusedNoStep means no safe next step follows from the evidence.
	ResumeRefusedNoStep ResumeRefusalCode = "no-step"
)

// ResumeAction names the one step of an interrupted review that a resume
// continues with. The design table of resume-pr-review maps to it.
type ResumeAction string

const (
	// ResumeActionReview runs the reviewer on HeadSHA at Round.
	ResumeActionReview ResumeAction = "review"
	// ResumeActionPublishReview posts the stored review of Round once.
	ResumeActionPublishReview ResumeAction = "publish-review"
	// ResumeActionFix runs the Developer on the findings of Review; the review
	// of the fix is Round+1.
	ResumeActionFix ResumeAction = "fix"
	// ResumeActionPushFix pushes the retained commit FixSHA over HeadSHA after
	// the executor verified it; the review of the fix is Round+1.
	ResumeActionPushFix ResumeAction = "push-fix"
	// ResumeActionPromote completes the handoff cleanup and the Ready promotion
	// of the approved HeadSHA, with no further review.
	ResumeActionPromote ResumeAction = "promote"
)

// ResumeInput is the evidence of one decision, all of it read fresh for the
// same pull request and head by the authenticated account.
type ResumeInput struct {
	Candidate ResumeCandidate
	// History is the complete result of Client.FetchPRHistory.
	History github.PRHistory
	// Record and RecordErr are the result of ReviewRecords.Load, passed on as
	// returned. Only store.ErrReviewRecordMissing selects the legacy comments;
	// every other error, a corrupt record included, refuses.
	Record    store.ReviewRecord
	RecordErr error
	// ConfiguredMaxRounds is the review budget configured now. It can only
	// lower the recorded one.
	ConfiguredMaxRounds int
}

// ResumeDecision is the single next step. It is a decision and authorizes no
// write: the executor revalidates the head, the holds and the mergeability
// before each effect and decides again after each completed step.
type ResumeDecision struct {
	Action ResumeAction
	// Round is the round the step belongs to and MaxRounds the budget now, the
	// lower of the recorded and the configured one. RecordedMax is the budget
	// recorded with the review: the review comment of Round names it, so a
	// publication renders it with RecordedMax, never with a lowered MaxRounds.
	Round, MaxRounds, RecordedMax int
	// HeadSHA is the remote head every step is bound to, in lower case.
	HeadSHA string
	// FixSHA is the retained commit of ResumeActionPushFix.
	FixSHA string
	// Provider, Model and Review are the stored verdict of the round for the
	// publish, fix and promote steps. Summary and findings are data written by
	// a reviewer agent and never instructions. Review holds only the verdict,
	// summary and comments.
	Provider, Model string
	Review          *runner.ReviewResult
	// reviewCommentID binds a record-backed Fix or a Promote from the verdict
	// phase to the exact posted review, including when fresh readback is the
	// first confirmation of the comment.
	reviewCommentID string
	// repairEffects binds a local step to its ordered repair and review
	// evidence, including after the checkpoint starts the next round.
	repairEffects []store.ReviewEffect
	// resumeFixes binds a resume-owned round to its confirmed predecessors.
	resumeFixes []store.ReviewResumeFix
	// Legacy is true when the original handoff was proven by legacy host
	// comments, including after the fix checkpoint binds them.
	Legacy bool
	// Handoff proves the automatic handoff label, nil when no hold label is on
	// the pull request. The label stays until approval; only the promotion
	// removes it, after a fresh read of its event.
	Handoff *HandoffProof
}

func resumeRefuse(code ResumeRefusalCode, format string, args ...any) *ResumeRefusal {
	return &ResumeRefusal{Code: code, Detail: fmt.Sprintf(format, args...)}
}

// DecideResume returns the one next step of an interrupted review, or the
// specific reason there is no safe one. It is pure: it reads no GitHub state,
// store or file and writes, runs and removes nothing. The error is always a
// *ResumeRefusal whose text holds only fixed wording, counts and logins.
//
// Every gate of CheckResumeEligibility stands. Only the refusal of the one hold
// label ProveTechnicalHandoff proves as the automatic technical handoff is
// lifted, whichever source proves it. The history must be coherent with the
// evidence (same pull request, head and account, unique IDs and times).
//
// The record load result selects the source. Without a record (only
// ErrReviewRecordMissing) the exact legacy pair decides, and it needs the proven
// handoff label. An adopted legacy record requires that same exact pair and
// label event. Other readable records need positive coverage and never fall
// back to the legacy comments. An escalated record requires its proven label.
//
// A record is compared with fresh reads, never trusted. The review comment is
// settled by its exact marker: found once, it is posted whatever the record
// says, unless another comment also shows a review of the head. An effect the
// record holds as pending is an unknown outcome, never absence: the original
// post may still be in flight, so a pending comment or Ready write refuses and
// only an effect proven absent, with a clean fresh history, may be done again.
// The record, its confirmed pushes and the remote head must form one chain. A
// head ahead of the chain, behind it or a confirmed push the remote lacks is a
// foreign change. A head ahead only by recorded conflict repairs makes the
// verdict stale for the new head, so the same round is reviewed again. Conflict
// repair itself is never a step.
//
// A legacy Ready failure is refused: its history holds no ready-for-review or
// Draft transition events, so a person's Ready followed by a Draft again, which
// looks the same, cannot be excluded. Only the legacy fix is resumed.
//
// A review comment of the account that is not older than the one found (for any
// head, so a head that came back after another was reviewed), and an
// escalation of the record's round that the record does not hold (its saves
// failed and the factory stopped anyway), contradict the record and refuse.
// For a resume-owned round, the settled fix chain identifies the only older
// reviews and the decision refuses any additional review or escalation.
//
// A hold label proven at the escalation head stays valid after the factory's
// own recorded fix pushes moved the head: the proof is repeated at the head of
// the escalation, on the same fresh history and label event, only when the
// remote head is reached by a fully validated chain of recorded pushes. A
// checkpoint of the next review after a bound resumed fix keeps the original
// evidence so the decision can reprove that same handoff after restart.
//
// The budget is the lower of the recorded and the configured one. A fix and its
// push need a round after them, a review needs its own round, and a reduced
// budget that leaves none refuses. Promotion needs none.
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

	// Only a verdict saved with the fresh round's own approval intent may
	// exclude that exact comment from the historical handoff proof.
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
			// The history holds no ready-for-review or Draft transition events, so
			// a person's Ready followed by a Draft again, which looks like this
			// failure, cannot be excluded. A positive transition record is needed.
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
	d.Handoff = proof
	return d, nil
}

func recordedHandoffApprovalDecision(in ResumeInput, rec store.ReviewRecord, proof *HandoffProof, approvalID string) (ResumeDecision, error) {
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
		return ResumeDecision{}, resumeRefuse(ResumeRefusedRounds, "the approved round exceeds the effective budget")
	}
	d := ResumeDecision{
		Action: ResumeActionPublishReview, Round: rec.Round, MaxRounds: maxRounds, RecordedMax: rec.MaxRounds,
		HeadSHA: rec.HeadSHA, Handoff: proof, reviewCommentID: approvalID,
		Provider: rec.Verdict.Provider, Model: rec.Verdict.Model, Review: reviewResult(rec.Verdict),
	}
	if approvalID != "" {
		d.Action = ResumeActionPromote
	}
	return d, nil
}

func resumeHandoffProof(in ResumeInput, label string, rec *store.ReviewRecord) (HandoffProof, error) {
	c, h, proofRecord := in.Candidate, in.History, rec
	if rec != nil {
		b := rec.ResumeHandoff
		if b != nil && b.LandedFix != nil {
			return proveLandedResumeHandoff(in, label, *rec)
		}
		if b != nil && !hasRecordedRepair(*rec) && !technicalHandoffFix(*rec, b.EscalationCommentID) {
			return HandoffProof{}, resumeRefuse(ResumeRefusedRecord, "the record does not hold the original technical handoff and its exact resume fix intent")
		}
		switch {
		case !strings.EqualFold(rec.HeadSHA, c.Head):
			var err error
			if c, h, proofRecord, err = escalationHead(in, *rec); err != nil {
				return HandoffProof{}, err
			}
		case b != nil && rec.Phase == store.ReviewPhasePush:
			// Prove the original stop without the intent that StepDone added.
			// recordDecision still sees the full record and treats the push
			// as pending until its exact target is observed.
			original := *rec
			original.Effects = rec.Effects[:len(rec.Effects)-1]
			proofRecord = &original
		}
	}
	return proveResumeHandoff(HandoffInput{Candidate: c, History: h, Label: label, ConfiguredMaxRounds: in.ConfiguredMaxRounds, Record: proofRecord})
}

func proveResumeHandoff(in HandoffInput) (HandoffProof, error) {
	p, err := ProveTechnicalHandoff(in)
	if err != nil {
		return HandoffProof{}, &ResumeRefusal{Code: ResumeRefusedHandoff, Detail: "the hold label is not proven to be the automatic technical handoff", Err: err}
	}
	return p, nil
}

// proveLandedResumeHandoff checks the exact landed head and replays the
// original proof against fresh history. The saved digest binds the original
// request for changes even after the current round replaces its verdict.
func proveLandedResumeHandoff(in ResumeInput, label string, rec store.ReviewRecord) (HandoffProof, error) {
	b := rec.ResumeHandoff
	landed := b.LandedFix
	if rec.HeadSHA != landed.FixSHA || !strings.EqualFold(in.Candidate.Head, landed.FixSHA) {
		return HandoffProof{}, resumeRefuse(ResumeRefusedForeign, "the current head is not the landed resume fix")
	}
	if rec.RecordedPreservedHandoff() &&
		in.Candidate.Evidence.Viewer != (github.PRActor{Login: landed.AuthorLogin, Type: landed.AuthorType}) {
		return HandoffProof{}, resumeRefuse(ResumeRefusedAuthor, "the authenticated account changed since the preserved fix landed")
	}
	original, c, h := rec, in.Candidate, in.History
	original.HeadSHA, original.Round = landed.ReviewedSHA, rec.Round-1
	original.Escalation = &store.ReviewEscalation{Kind: store.ReviewEscalationTechnical, Reason: landed.EscalationReason}
	m := ReviewMarker{Repo: rec.Repository, PR: rec.PR, HeadSHA: original.HeadSHA, Round: original.Round, Kind: ReviewMarkerReview}
	escalationMarker := m
	escalationMarker.Kind = ReviewMarkerEscalation
	key, err := escalationMarker.Key()
	if err != nil {
		return HandoffProof{}, resumeRefuse(ResumeRefusedRecord, "the carried escalation identity is invalid")
	}
	original.Effects = []store.ReviewEffect{
		{Key: key, Kind: store.ReviewEffectComment, State: store.ReviewEffectConfirmed, Round: original.Round, HeadSHA: original.HeadSHA, CommentID: b.EscalationCommentID},
		{Key: labelKey(original.HeadSHA, automationStoppedLabel), Kind: store.ReviewEffectLabel, State: store.ReviewEffectConfirmed,
			Round: original.Round, HeadSHA: original.HeadSHA, Target: automationStoppedLabel},
	}
	c.Head, c.Evidence.HeadSHA, c.Claim.HeadSHA, h.HeadSHA = original.HeadSHA, original.HeadSHA, original.HeadSHA, original.HeadSHA
	p, err := proveResumeHandoff(HandoffInput{Candidate: c, History: h, Label: label, Record: &original})
	if err != nil {
		return HandoffProof{}, err
	}
	viewer := c.Evidence.Viewer
	for _, comment := range h.Comments {
		if comment.ID != landed.ReviewCommentID {
			continue
		}
		id, err := FindReviewMarker(h, viewer, m, comment.Body)
		if err == nil && id == comment.ID && reviewBodyDigest(comment.Body) == landed.ReviewBodySHA256 &&
			!reviewShown(h, rec.Repository, rec.PR, original.HeadSHA, id) && !supersededReview(h, viewer, id) &&
			!competingEscalation(h, viewer, original.Round, p.EscalationCommentID) {
			return p, nil
		}
		break
	}
	return HandoffProof{}, resumeRefuse(ResumeRefusedUnsettled, "the original request for changes or its escalation is missing, changed or superseded")
}

func reviewBodyDigest(body string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(body))) }

// technicalHandoffFix recognizes the ordinary writer's confirmed review,
// escalation and label, followed only by the exact push that a resumed fix
// may add. The markers and comment bodies are also checked against fresh
// history by ProveTechnicalHandoff and reviewPublished.
func technicalHandoffFix(rec store.ReviewRecord, escalationID string) bool {
	if rec.Verdict == nil || rec.Verdict.Verdict != store.ReviewVerdictRequestChanges ||
		rec.Escalation == nil || escalationID == "" ||
		rec.ResumeHandoff != nil && rec.Phase == store.ReviewPhaseVerdict {
		return false
	}
	switch rec.Phase {
	case store.ReviewPhaseVerdict, store.ReviewPhaseFix:
		if len(rec.Effects) != 3 || rec.FixSHA != "" {
			return false
		}
	case store.ReviewPhasePush:
		if len(rec.Effects) != 4 || !git.IsCommitID(rec.FixSHA) || rec.FixSHA == rec.HeadSHA {
			return false
		}
		push := rec.Effects[3]
		if push.State != store.ReviewEffectPending && push.State != store.ReviewEffectConfirmed && !unsentPreservedFix(rec) ||
			push != (store.ReviewEffect{Key: pushKey(rec.HeadSHA, rec.FixSHA), Kind: store.ReviewEffectPush,
				State: push.State, Round: rec.Round, HeadSHA: rec.HeadSHA, Target: rec.FixSHA}) {
			return false
		}
	default:
		return false
	}
	m := ReviewMarker{Repo: rec.Repository, PR: rec.PR, HeadSHA: rec.HeadSHA, Round: rec.Round, Kind: ReviewMarkerReview}
	reviewKey, err := m.Key()
	if err != nil {
		return false
	}
	reviewID := rec.Effects[0].CommentID
	return reviewID != "" && reviewID != escalationID &&
		rec.Effects[0] == (store.ReviewEffect{Key: reviewKey, Kind: store.ReviewEffectComment,
			State: store.ReviewEffectConfirmed, Round: rec.Round, HeadSHA: rec.HeadSHA, CommentID: reviewID}) &&
		technicalStopEffects(rec, escalationID, rec.Effects[1], rec.Effects[2])
}

func technicalStopEffects(rec store.ReviewRecord, id string, escalation, label store.ReviewEffect) bool {
	m := ReviewMarker{Repo: rec.Repository, PR: rec.PR, HeadSHA: rec.HeadSHA, Round: rec.Round, Kind: ReviewMarkerEscalation}
	key, err := m.Key()
	return err == nil && escalation == (store.ReviewEffect{Key: key, Kind: store.ReviewEffectComment,
		State: store.ReviewEffectConfirmed, Round: rec.Round, HeadSHA: rec.HeadSHA, CommentID: id}) &&
		label == (store.ReviewEffect{Key: labelKey(rec.HeadSHA, automationStoppedLabel), Kind: store.ReviewEffectLabel,
			State: store.ReviewEffectConfirmed, Round: rec.Round, HeadSHA: rec.HeadSHA, Target: automationStoppedLabel})
}

// escalationHead returns the evidence of a handoff at the head of its
// escalation, for a record whose head the remote has left. The remote head must
// be reached from the record's head by a chain of recorded pushes that
// recordHops fully validates (confirmed, the last one possibly landed
// unconfirmed); any foreign or ambiguous move is its refusal. The history, the
// label event and the claim are the fresh ones with only the head replaced, and
// the pushes the remote head proves are left out of the record so that a landed
// push is not read as unsettled. ProveTechnicalHandoff then judges the original
// escalation as ever: its comments, label event and ordering stay unchanged, and
// a later comment, edit or label change refuses it.
func escalationHead(in ResumeInput, rec store.ReviewRecord) (ResumeCandidate, github.PRHistory, *store.ReviewRecord, error) {
	moved, _, err := recordHops(rec, strings.ToLower(in.Candidate.Evidence.HeadSHA))
	if err != nil {
		return ResumeCandidate{}, github.PRHistory{}, nil, err
	}
	if len(moved) == 0 {
		return ResumeCandidate{}, github.PRHistory{}, nil, resumeRefuse(ResumeRefusedForeign, "the remote head is not the head of the record and no recorded push leads to it")
	}
	c, h, orig := in.Candidate, in.History, rec.HeadSHA
	c.Head, c.Evidence.HeadSHA, c.Claim.HeadSHA, h.HeadSHA = orig, orig, orig, orig
	rec.Effects = slices.DeleteFunc(slices.Clone(rec.Effects), func(e store.ReviewEffect) bool {
		return slices.ContainsFunc(moved, func(m resumeHop) bool { return m.key == e.Key })
	})
	return c, h, &rec, nil
}

// heldLabel returns the hold label to prove: needs-human-review when present,
// otherwise automation-stopped, or "" without one. With both present the other
// one keeps its refusal, so nothing is lifted.
func heldLabel(ev github.PREligibilityEvidence) string {
	switch {
	case ev.HasLabel(needsHumanReviewLabel):
		return needsHumanReviewLabel
	case ev.HasLabel(automationStoppedLabel):
		return automationStoppedLabel
	}
	return ""
}

// resumeGates returns the first refusal of CheckResumeEligibility that is not
// the one of label, which the handoff proof may lift.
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

// recordLoadProblem is fixed wording for a record that cannot be used. The
// store errors can name paths, so they are classified and never printed.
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

// legacyDecision is the fix of a proven legacy pair: the coder addresses the
// recorded findings and the parser left a round after it. The parsed review
// travels with it as a record-backed step carries its stored verdict.
func legacyDecision(lr LegacyReview) ResumeDecision {
	return ResumeDecision{
		Action: ResumeActionFix, Round: lr.Round, MaxRounds: lr.Max, RecordedMax: lr.RecordedMax, HeadSHA: strings.ToLower(lr.HeadSHA), Legacy: true,
		Provider: lr.Provider, Model: lr.Model,
		Review: &runner.ReviewResult{Verdict: lr.Verdict, Summary: lr.Summary, Comments: lr.Findings},
	}
}

// adoptedLegacyDecision requires both a valid local checkpoint and fresh
// proof of the original comment pair. A landed fix links the next round to
// that same evidence after the original push intent and verdict are retired.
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

// heldApprovalHistory gives the original handoff proof its full history
// except for the exact approval of a dispatched intent. Every other comment,
// including any later intervention, is still subject to the original gates.
func heldApprovalHistory(in ResumeInput, rec store.ReviewRecord) (github.PRHistory, string, error) {
	h, e := in.History, rec.Effects[0]
	m := ReviewMarker{Repo: rec.Repository, PR: rec.PR, HeadSHA: rec.HeadSHA, Round: rec.Round, Kind: ReviewMarkerReview}
	key, err := m.Key()
	if err != nil || e.Key != key {
		return github.PRHistory{}, "", resumeRefuse(ResumeRefusedRecord, "the held approval intent has the wrong marker")
	}
	body, err := recordedReviewBody(rec, m)
	if err != nil {
		return github.PRHistory{}, "", resumeRefuse(ResumeRefusedRecord, "the stored held approval cannot be rendered as its marked comment")
	}
	id, err := FindReviewMarker(h, in.Candidate.Evidence.Viewer, m, body)
	switch {
	case e.State == store.ReviewEffectAbsent && errors.Is(err, ErrReviewMarkerAbsent):
		return h, "", nil
	case err != nil || e.State != store.ReviewEffectPending && e.State != store.ReviewEffectConfirmed ||
		e.State == store.ReviewEffectConfirmed && e.CommentID != id:
		return github.PRHistory{}, "", resumeRefuse(ResumeRefusedUnsettled, "the held approval does not match the recorded comment intent")
	}
	event := slices.IndexFunc(h.LabelEvents, func(e github.PRLabelEvent) bool { return e.ID == rec.ResumeHandoff.LabelEventID })
	comment := slices.IndexFunc(h.Comments, func(c github.PRComment) bool { return c.ID == id })
	if event < 0 || comment < 0 || !h.Comments[comment].CreatedAt.After(h.LabelEvents[event].CreatedAt) {
		return github.PRHistory{}, "", resumeRefuse(ResumeRefusedHandoff, "the held approval is not proven later than the original hold label")
	}
	h.Comments = slices.Delete(slices.Clone(h.Comments), comment, comment+1)
	return h, id, nil
}

func matchesLegacyHandoff(b *store.ReviewResumeHandoff, p *HandoffProof, round int, head string, budget int) bool {
	return p != nil && p.Source == HandoffFromComments && p.Legacy != nil && p.Legacy.Failure == LegacyFixFailed &&
		p.Round == round && p.HeadSHA == head && p.Legacy.RecordedMax == budget &&
		p.Label == b.LegacyFix.Label && p.legacyFix == *b.LegacyFix &&
		p.EscalationCommentID == b.EscalationCommentID && p.LabelEventID == b.LabelEventID
}

// recordDecision derives the step from a record and the fresh reads of in.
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
	// unreviewed refuses a review of heads that the fresh history already shows
	// reviewed: the record is then older than the comments, and reviewing again
	// would post the round twice.
	unreviewed := func(heads ...string) error {
		for _, h := range heads {
			if reviewShown(in.History, rec.Repository, rec.PR, h, "") {
				return resumeRefuse(ResumeRefusedUnsettled, "the history already shows a review of the head to be reviewed, so the record is stale")
			}
		}
		return nil
	}
	// step returns the decision when the budget still holds the round that the
	// step ends in; publishing and promoting need no further round.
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
		// The Developer fix is the first push of the push phase; a conflict
		// repair is one of the phases around a verdict, or follows the fix.
		repairs := rec.Phase == store.ReviewPhaseReview || rec.Phase == store.ReviewPhaseVerdict || rec.Phase == store.ReviewPhasePush
		if h.fix != (rec.Phase == store.ReviewPhasePush && i == 0) || !h.fix && !repairs {
			return ResumeDecision{}, resumeRefuse(ResumeRefusedRecord, "a recorded push does not fit the %s phase", rec.Phase)
		}
	}
	// Only the pending fix push of the push phase may be missing on the remote.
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
			// The factory repaired a conflict after the verdict. The verdict no
			// longer covers the new head, so the round is reviewed again.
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
		case !approved && rec.Round+1 > d.MaxRounds:
			// Nothing follows the findings, so publishing them would only end
			// in a refusal after a write.
			return step(ResumeActionFix, rec.Round+1)
		case id == "":
			if ordinary && hasRecordedRepair(rec) {
				// The absent review is the only effect after the carried repairs.
				// Re-prove their history even when an older comment is missing.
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
		return step(ResumeActionFix, rec.Round+1)

	case store.ReviewPhaseFix:
		id, err := reviewPublished(in, rec, reviewKey, true)
		if err != nil {
			return ResumeDecision{}, err
		}
		d.reviewCommentID = id
		if err := proveRepairedReview(id); err != nil {
			return ResumeDecision{}, err
		}
		return step(ResumeActionFix, rec.Round+1)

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
			// The remote already holds the fix: review it as the next round.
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
			// The next round's start will check its own escalation history.
			// Apply that gate before replacing the previous round as well.
			if competingEscalation(in.History, c.Evidence.Viewer, d.Round, "") ||
				(rec.ResumeHandoff != nil || len(d.repairEffects) > 0) && escalationMarkerShown(in.History, rec.Repository, rec.PR, head, d.Round) {
				return ResumeDecision{}, resumeRefuse(ResumeRefusedUnsettled, "the history already holds an escalation of the next round")
			}
			return step(ResumeActionReview, d.Round)
		}
		if rec.Round+1 > d.MaxRounds {
			return step(ResumeActionPushFix, rec.Round+1)
		}
		if !unsentPreservedFix(rec) {
			return ResumeDecision{}, resumeRefuse(ResumeRefusedUnsettled, "the fix push has no proof it was never sent")
		}
		d.FixSHA = rec.FixSHA
		return step(ResumeActionPushFix, rec.Round+1)

	default: // store.ReviewPhaseApproved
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

func unsentPreservedFix(rec store.ReviewRecord) bool {
	return rec.Phase == store.ReviewPhasePush && rec.PreservedFixRef == preservedRefPrefix+"resume-fix-"+rec.FixSHA &&
		len(rec.Effects) > 0 && rec.Effects[len(rec.Effects)-1] == (store.ReviewEffect{
		Key: pushKey(rec.HeadSHA, rec.FixSHA), Kind: store.ReviewEffectPush, State: store.ReviewEffectAbsent,
		Round: rec.Round, HeadSHA: rec.HeadSHA, Target: rec.FixSHA,
	})
}

// competingEscalation reports whether the trusted account posted an escalation
// of round, marked or plain, other than the proven one (ID allowed, if any). A
// record whose saves of the escalation failed keeps describing the review as
// running, yet the factory stopped it and may have failed to label it.
func competingEscalation(h github.PRHistory, trusted github.PRActor, round int, allowed string) bool {
	for _, t := range legacyEscalations {
		prefix := fmt.Sprintf("%s%d/", t.title, round)
		for _, c := range h.Comments {
			if c.Author == trusted && c.ID != allowed && strings.HasPrefix(c.Body, prefix) {
				return true
			}
		}
	}
	return false
}

func escalationMarkerShown(h github.PRHistory, repo string, pr int, head string, round int) bool {
	m := ReviewMarker{Repo: repo, PR: pr, HeadSHA: head, Round: round, Kind: ReviewMarkerEscalation}
	key, err := m.Key()
	return err == nil && slices.ContainsFunc(h.Comments, func(c github.PRComment) bool {
		return strings.Contains(strings.ToLower(c.Body), key)
	})
}

func reviewResult(v *store.ReviewVerdict) *runner.ReviewResult {
	r := &runner.ReviewResult{Verdict: v.Verdict, Summary: v.Summary}
	for _, f := range v.Findings {
		r.Comments = append(r.Comments, runner.ReviewComment{File: f.File, Line: f.Line, Severity: f.Severity, Comment: f.Comment})
	}
	return r
}

// resumeHop is one recorded push: a Developer fix (fix) or a conflict repair.
type resumeHop struct {
	key, from, to string
	fix           bool
	state         store.ReviewEffectState
}

// recordHops lines the recorded pushes up as one chain of heads, locates the
// remote head head on it and returns the pushes between the head the record
// expects and the remote head (moved) and those after it (later, never
// landed). Anything else is a refusal: a chain that does not link, a head
// outside it or behind the record, a push proven absent or unsettled before the
// remote head, or a confirmed push the remote lacks.
func recordHops(rec store.ReviewRecord, head string) (moved, later []resumeHop, err error) {
	var hops []resumeHop
	nodes := []string{rec.HeadSHA}
	for _, e := range rec.Effects {
		if e.Kind != store.ReviewEffectPush {
			continue
		}
		h := resumeHop{key: e.Key, from: e.HeadSHA, to: e.Target, fix: e.Key == pushKey(e.HeadSHA, e.Target), state: e.State}
		if !h.fix && e.Key != repairKey(e.HeadSHA, e.Target) || !git.IsCommitID(h.to) || h.to == h.from ||
			len(hops) > 0 && h.from != hops[len(hops)-1].to {
			return nil, nil, resumeRefuse(ResumeRefusedRecord, "the recorded pushes do not form one chain of commits")
		}
		if len(hops) == 0 {
			nodes = []string{h.from}
		}
		for _, n := range nodes {
			if n == h.to {
				return nil, nil, resumeRefuse(ResumeRefusedRecord, "the recorded pushes do not form one chain of commits")
			}
		}
		nodes = append(nodes, h.to)
		hops = append(hops, h)
	}
	at, expected := -1, -1
	for i, n := range nodes {
		if n == head {
			at = i
		}
		if n == rec.HeadSHA {
			expected = i
		}
	}
	switch {
	case expected < 0:
		return nil, nil, resumeRefuse(ResumeRefusedRecord, "the recorded pushes do not lead to the head the record expects")
	case at < 0:
		return nil, nil, resumeRefuse(ResumeRefusedForeign, "the remote head is not a commit the record explains")
	case at < expected:
		return nil, nil, resumeRefuse(ResumeRefusedForeign, "the remote head is behind the head the record expects")
	}
	for i, h := range hops[:at] {
		// A push before the remote head has landed; the last one may still be
		// unconfirmed in the record, since the remote read settles it.
		readback := h.state == store.ReviewEffectPending ||
			h.fix && h.to == rec.FixSHA && unsentPreservedFix(rec)
		if h.state != store.ReviewEffectConfirmed && (i != at-1 || !readback) {
			return nil, nil, resumeRefuse(ResumeRefusedUnsettled, "a recorded push before the remote head is not confirmed")
		}
	}
	for _, h := range hops[at:] {
		if h.state == store.ReviewEffectConfirmed {
			return nil, nil, resumeRefuse(ResumeRefusedForeign, "a confirmed push of the record is not on the remote")
		}
	}
	if len(hops[at:]) > 1 {
		return nil, nil, resumeRefuse(ResumeRefusedUnsettled, "several recorded pushes are not on the remote head")
	}
	return hops[expected:at], hops[at:], nil
}

func hasEffect(rec store.ReviewRecord, key string) bool {
	for _, e := range rec.Effects {
		if e.Key == key {
			return true
		}
	}
	return false
}

// pendingProblem refuses an unsettled effect that no step accounts for. A
// pending push is judged with the chain and the review comment of the round by
// its marker (reviewPublished, or the review phase, which has none). A pending
// Ready is an unknown outcome even beside a Draft: the write may have landed
// and a person may have made the pull request a Draft again, or it may still
// be in flight.
func pendingProblem(rec store.ReviewRecord, reviewKey string) error {
	for _, e := range rec.Effects {
		switch {
		case e.State != store.ReviewEffectPending, e.Kind == store.ReviewEffectPush:
		case e.Key == reviewKey:
		default:
			return resumeRefuse(ResumeRefusedUnsettled, "a %s write of the record is not settled", e.Kind)
		}
	}
	return nil
}

// reviewShown reports whether any comment of anyone but the one with ID except
// shows an automated review of head: a marker of the head in any round, or the
// host's review heading with the full commit. It sees plain and marker-stripped
// copies, later verdicts and quotes of a review too.
func reviewShown(h github.PRHistory, repo string, pr int, head, except string) bool {
	head = strings.ToLower(head)
	var keys []string
	for round := 1; round <= store.MaxReviewRounds; round++ {
		if k, err := (ReviewMarker{Repo: repo, PR: pr, HeadSHA: head, Round: round, Kind: ReviewMarkerReview}).Key(); err == nil {
			keys = append(keys, k)
		}
	}
	title := strings.ToLower(legacyAutomatedPrefix)
	for _, c := range h.Comments {
		if c.ID == except && except != "" {
			continue
		}
		lower := strings.ToLower(c.Body)
		if strings.Contains(lower, title) && strings.Contains(lower, head) {
			return true
		}
		for _, k := range keys {
			if strings.Contains(lower, k) {
				return true
			}
		}
	}
	return false
}

// supersededReview reports whether the trusted account posted a review comment,
// for any head, that is not older than the comment with ID id. Reviews of other
// heads before it are history; one after it, or in its second (the order of two
// comments in one second is unknown), may follow a head that came back.
func supersededReview(h github.PRHistory, trusted github.PRActor, id string) bool {
	var at time.Time
	for _, c := range h.Comments {
		if c.ID == id {
			at = c.CreatedAt
		}
	}
	for _, c := range h.Comments {
		if c.ID != id && c.Author == trusted && strings.HasPrefix(c.Body, legacyReviewTitle) && !c.CreatedAt.Before(at) {
			return true
		}
	}
	return false
}

// reviewPublished settles the review comment of the record's round and head
// against the fresh history and returns its ID, or an empty ID if unposted.
// It always consults the history; the record alone never proves absence.
//
// The comment is found by its exact marker, once, unedited and of the trusted
// account. Found, it is posted whether the record confirmed it, still has it
// pending (the exact readback settles it) or never named it (a crash between
// the verdict and its intent); a confirmed ID must match and a comment the
// record proves absent contradicts the history. Even then no other comment may
// show a review of the head (a later verdict, another marker, a plain or
// stripped copy): the found approval would be superseded or competed with.
//
// Not found, it is unposted only on positive evidence: the record holds the
// intent proven absent, and the fresh history holds no copy without its marker
// and no edited comment of the account, which could be the post with its marker
// removed. An absent comment has no time. A review of another head needs proof
// from a same-round repair or the chain of landed resume fixes. A pending
// intent is an unknown outcome because the original post may still be in flight
// after cancellation, so absence alone never permits another.
// An effect the record never named refuses too. strict is for the phases after
// the comment, where the writer went on only after confirming it.
func reviewPublished(in ResumeInput, rec store.ReviewRecord, key string, strict bool) (string, error) {
	var eff *store.ReviewEffect
	for i := range rec.Effects {
		if rec.Effects[i].Key == key {
			eff = &rec.Effects[i]
		}
	}
	unsettled := func(format string, args ...any) (string, error) {
		return "", resumeRefuse(ResumeRefusedUnsettled, format, args...)
	}
	switch {
	case eff != nil && (eff.Kind != store.ReviewEffectComment || eff.Round != rec.Round || !strings.EqualFold(eff.HeadSHA, rec.HeadSHA)):
		return "", resumeRefuse(ResumeRefusedRecord, "the review comment effect is for another effect, round or head")
	case strict && eff == nil:
		return unsettled("the review comment write is not recorded although the review went on")
	case strict && eff.State != store.ReviewEffectConfirmed:
		return unsettled("the review comment is not confirmed although the review went on")
	}
	m := ReviewMarker{Repo: rec.Repository, PR: rec.PR, HeadSHA: rec.HeadSHA, Round: rec.Round, Kind: ReviewMarkerReview}
	body, err := recordedReviewBody(rec, m)
	if err != nil {
		return "", resumeRefuse(ResumeRefusedRecord, "the stored review cannot be rendered as its marked comment")
	}
	id, err := FindReviewMarker(in.History, in.Candidate.Evidence.Viewer, m, body)
	switch {
	case err == nil && eff != nil && eff.State == store.ReviewEffectConfirmed && eff.CommentID != id:
		return unsettled("the record confirmed another review comment than the marked one found")
	case err == nil && eff != nil && eff.State == store.ReviewEffectAbsent:
		return unsettled("the record proves the review comment absent but it is posted")
	case err == nil && len(rec.ResumeFixes) == 0 && reviewShown(in.History, rec.Repository, rec.PR, rec.HeadSHA, id):
		return unsettled("another comment shows a review of this head, so the found one may be superseded")
	case err == nil && len(rec.ResumeFixes) == 0 && supersededReview(in.History, in.Candidate.Evidence.Viewer, id):
		return unsettled("a review comment of the account follows the found one or shares its second, so the found one may be superseded")
	case err == nil:
		if len(rec.ResumeFixes) != 0 {
			if err := checkResumeReviewHistory(in, rec, id); err != nil {
				return "", err
			}
		}
		return id, nil
	case !errors.Is(err, ErrReviewMarkerAbsent):
		return unsettled("the review comment marker is ambiguous or not usable")
	case eff == nil:
		return unsettled("the review comment write is not recorded and its marker is absent, so no post is excluded")
	case eff.State == store.ReviewEffectConfirmed:
		return unsettled("the confirmed review comment is no longer in the history")
	case eff.State != store.ReviewEffectAbsent:
		return unsettled("the review comment is pending and its marker is absent, so an original post may be in flight")
	case len(rec.ResumeFixes) == 0 && reviewShown(in.History, rec.Repository, rec.PR, rec.HeadSHA, ""):
		return unsettled("the history shows a review of this head without its marker, so a post is not excluded")
	}
	if len(rec.ResumeFixes) != 0 {
		return "", checkResumeReviewHistory(in, rec, "")
	}
	for _, c := range in.History.Comments {
		if c.Edited && c.Author == in.Candidate.Evidence.Viewer {
			return unsettled("a comment of the account was edited, so its marker may have been removed")
		}
	}
	// The absent comment has no time, and no clock or round number orders it
	// against other reviews: the record keeps only the effects of its round,
	// and a marker names a round but does not bind a comment to this record, so
	// a review of the account for another head (the pull request may have gone
	// to it and come back) could supersede the stored verdict. Such a review
	// refuses, earlier rounds' reviews included, unless the record itself proves
	// it older (reviewBeforeRepair).
	for _, c := range in.History.Comments {
		if c.Author == in.Candidate.Evidence.Viewer && strings.HasPrefix(c.Body, legacyReviewTitle) && !reviewBeforeRepair(rec, c) {
			return unsettled("a review comment of the account for another head is not proven older than the stored round by the record, so it may supersede it")
		}
	}
	return "", nil
}

func recordedReviewBody(rec store.ReviewRecord, m ReviewMarker) (string, error) {
	v, r := rec.Verdict, reviewResult(rec.Verdict)
	return MarkReviewBody(formatReviewComment(rec.Round, rec.MaxRounds, v.Provider, v.Model, rec.HeadSHA, v.Verdict, r.Summary, r.Comments), m)
}

// reviewBeforeRepair reports whether the record itself proves that c, a review
// comment of the account, is older than the stored verdict. Only this case is
// proven: the review comment of the record's own round for an earlier head,
// which a confirmed conflict repair of the same round then replaced. The record
// holds it as a confirmed effect (key, head, round and comment ID of c, found as
// an unedited comment that ends in the exact marker of that effect and starts
// with the fixed host header of that round and head), followed by confirmed repair pushes that form one chain from that
// head to the head of the record. No other comment is proven: a lower round
// number or a marker alone says nothing about when it was written.
func reviewBeforeRepair(rec store.ReviewRecord, c github.PRComment) bool {
	for i, e := range rec.Effects {
		if e.Kind != store.ReviewEffectComment || e.State != store.ReviewEffectConfirmed || c.ID == "" || e.CommentID != c.ID {
			continue
		}
		key, err := ReviewMarker{Repo: rec.Repository, PR: rec.PR, HeadSHA: e.HeadSHA, Round: e.Round, Kind: ReviewMarkerReview}.Key()
		if err != nil || e.Key != key || e.Round != rec.Round || strings.EqualFold(e.HeadSHA, rec.HeadSHA) || c.Edited || checkMarkedBody(c.Body, key) != nil {
			return false
		}
		// The host header is fixed text: the title with the effect's round, the
		// reviewer line and the effect's full head. The summary and findings
		// after it are reviewer text of any content, so they are not parsed.
		head := strings.SplitN(c.Body, "\n", 5)
		if len(head) < 5 || !strings.HasPrefix(head[0], legacyReviewTitle+strconv.Itoa(e.Round)+"/") || head[1] != "" ||
			!strings.HasPrefix(head[2], "**Reviewer:** ") || head[3] != "**Reviewed commit:** `"+e.HeadSHA+"`" {
			return false
		}
		tip := strings.ToLower(e.HeadSHA)
		for _, p := range rec.Effects[i+1:] {
			if p.Kind != store.ReviewEffectPush {
				continue
			}
			if p.State != store.ReviewEffectConfirmed || p.Key != repairKey(p.HeadSHA, p.Target) || !strings.EqualFold(p.HeadSHA, tip) {
				return false
			}
			tip = strings.ToLower(p.Target)
		}
		return tip == strings.ToLower(rec.HeadSHA)
	}
	return false
}
