package delivery

import (
	"errors"
	"fmt"
	"strings"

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
	// Legacy is true when only the host comments proved the step.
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
// handoff label. A readable record is the only source then: it never falls back
// to comments, and an uncovered or lapsed one refuses, since its writer never
// claimed it saved every intent. A record that escalated needs its label proven
// too; a label that is missing then is a refusal, not a permission.
//
// A record is compared with fresh reads, never trusted. Absence of an effect
// in the record is no proof it did not happen, so the review comment must be
// recorded: a pending one is posted again only when its exact marker is absent
// from the history, and found exactly once it is settled. The record, its
// confirmed pushes and the remote head must form one chain. A head ahead of the
// chain, behind it or a confirmed push the remote lacks is a foreign change. A
// head ahead only by recorded conflict repairs makes the verdict stale for the
// new head, so the same round is reviewed again. Conflict repair itself is never
// a step.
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
	case in.RecordErr == nil && in.Record.Revision > 0:
		rec = &in.Record
	case errors.Is(in.RecordErr, store.ErrReviewRecordMissing):
	default:
		return ResumeDecision{}, resumeRefuse(ResumeRefusedRecord, "%s", recordLoadProblem(in.RecordErr))
	}

	var proof *HandoffProof
	switch {
	case label != "":
		p, err := ProveTechnicalHandoff(HandoffInput{Candidate: c, History: in.History, Label: label, ConfiguredMaxRounds: in.ConfiguredMaxRounds, Record: rec})
		if err != nil {
			return ResumeDecision{}, &ResumeRefusal{Code: ResumeRefusedHandoff, Detail: "the hold label is not proven to be the automatic technical handoff", Err: err}
		}
		proof = &p
	case rec == nil:
		return ResumeDecision{}, resumeRefuse(ResumeRefusedNoStep, "no review record and no hold label: nothing shows an interrupted automated review")
	case rec.Escalation != nil:
		return ResumeDecision{}, resumeRefuse(ResumeRefusedHandoff, "the record escalated but no hold label is on the pull request")
	}

	var d ResumeDecision
	if rec == nil {
		d = legacyDecision(*proof.Legacy)
	} else {
		var err error
		if d, err = recordDecision(in, *rec); err != nil {
			return ResumeDecision{}, err
		}
	}
	d.Handoff = proof
	return d, nil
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

// legacyDecision is the step of a proven legacy pair: the coder fix of the
// recorded findings (the parser left a round after it), or only the promotion
// of an approval whose Ready write failed. Both carry the parsed review as a
// record-backed step does.
func legacyDecision(lr LegacyReview) ResumeDecision {
	d := ResumeDecision{
		Action: ResumeActionPromote, Round: lr.Round, MaxRounds: lr.Max, RecordedMax: lr.RecordedMax, HeadSHA: strings.ToLower(lr.HeadSHA), Legacy: true,
		Provider: lr.Provider, Model: lr.Model,
		Review: &runner.ReviewResult{Verdict: lr.Verdict, Summary: lr.Summary, Comments: lr.Findings},
	}
	if lr.Failure == LegacyFixFailed {
		d.Action = ResumeActionFix
	}
	return d
}

// recordDecision derives the step from a record and the fresh reads of in.
func recordDecision(in ResumeInput, rec store.ReviewRecord) (ResumeDecision, error) {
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

	head := strings.ToLower(c.Evidence.HeadSHA)
	d := ResumeDecision{Round: rec.Round, MaxRounds: min(rec.MaxRounds, in.ConfiguredMaxRounds), RecordedMax: rec.MaxRounds, HeadSHA: head}
	// unreviewed refuses a review of heads that the fresh history already shows
	// reviewed: the record is then older than the comments, and reviewing again
	// would post the round twice.
	unreviewed := func(heads ...string) error {
		for _, h := range heads {
			if reviewShown(in.History, rec.Repository, rec.PR, h) {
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

	switch rec.Phase {
	case store.ReviewPhaseReview:
		if hasEffect(rec, reviewKey) {
			return ResumeDecision{}, resumeRefuse(ResumeRefusedRecord, "a review comment is recorded before any verdict")
		}
		if err := unreviewed(rec.HeadSHA, head); err != nil {
			return ResumeDecision{}, err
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
			return step(ResumeActionReview, rec.Round)
		}
		published, err := reviewPublished(in, rec, reviewKey, false)
		switch {
		case err != nil:
			return ResumeDecision{}, err
		case !approved && rec.Round+1 > d.MaxRounds:
			// Nothing follows the findings, so publishing them would only end
			// in a refusal after a write.
			return step(ResumeActionFix, rec.Round+1)
		case !published:
			return step(ResumeActionPublishReview, 0)
		case approved:
			return step(ResumeActionPromote, 0)
		}
		return step(ResumeActionFix, rec.Round+1)

	case store.ReviewPhaseFix:
		if _, err := reviewPublished(in, rec, reviewKey, true); err != nil {
			return ResumeDecision{}, err
		}
		return step(ResumeActionFix, rec.Round+1)

	case store.ReviewPhasePush:
		if _, err := reviewPublished(in, rec, reviewKey, true); err != nil {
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
			if err := unreviewed(head); err != nil {
				return ResumeDecision{}, err
			}
			d.Round = rec.Round + 1
			return step(ResumeActionReview, d.Round)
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

func reviewResult(v *store.ReviewVerdict) *runner.ReviewResult {
	r := &runner.ReviewResult{Verdict: v.Verdict, Summary: v.Summary}
	for _, f := range v.Findings {
		r.Comments = append(r.Comments, runner.ReviewComment{File: f.File, Line: f.Line, Severity: f.Severity, Comment: f.Comment})
	}
	return r
}

// resumeHop is one recorded push: a Developer fix (fix) or a conflict repair.
type resumeHop struct {
	from, to string
	fix      bool
	state    store.ReviewEffectState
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
		h := resumeHop{from: e.HeadSHA, to: e.Target, fix: e.Key == pushKey(e.HeadSHA, e.Target), state: e.State}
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
		if h.state != store.ReviewEffectConfirmed && (i != at-1 || h.state != store.ReviewEffectPending) {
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
// pending push is judged with the chain, the pending Ready of the approved
// phase by the fresh Draft read, and the review comment of the round by its
// marker (reviewPublished, or the review phase, which has none).
func pendingProblem(rec store.ReviewRecord, reviewKey string) error {
	for _, e := range rec.Effects {
		switch {
		case e.State != store.ReviewEffectPending, e.Kind == store.ReviewEffectPush:
		case e.Kind == store.ReviewEffectReady && rec.Phase == store.ReviewPhaseApproved:
		case e.Key == reviewKey:
		default:
			return resumeRefuse(ResumeRefusedUnsettled, "a %s write of the record is not settled", e.Kind)
		}
	}
	return nil
}

// reviewShown reports whether any comment of anyone shows an automated review
// of head: a marker of the head in any round, or the host's review heading with
// the full commit. It sees plain and marker-stripped copies of a review too.
func reviewShown(h github.PRHistory, repo string, pr int, head string) bool {
	head = strings.ToLower(head)
	var keys []string
	for round := 1; round <= store.MaxReviewRounds; round++ {
		if k, err := (ReviewMarker{Repo: repo, PR: pr, HeadSHA: head, Round: round, Kind: ReviewMarkerReview}).Key(); err == nil {
			keys = append(keys, k)
		}
	}
	title := strings.ToLower(legacyAutomatedPrefix)
	for _, c := range h.Comments {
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

// reviewPublished settles the review comment of the record's round and head
// against the fresh history and reports whether it is posted. It always
// consults the history; the record alone never proves absence.
//
// The comment is found by its exact marker, once, unedited and of the trusted
// account. Found, it is posted whether the record confirmed it, still has it
// pending or never named it (a crash between the verdict and its intent); a
// confirmed ID must match, and a comment the record proves absent contradicts
// the history. Not found, it is unposted only when nothing contradicts that:
// the record holds the pending (or proven absent) intent and the history holds
// no copy without its marker (the review heading with the full commit, which a
// plain post or a stripped marker leaves) and no edited comment of the trusted
// account, which could be the post with its marker removed. Anything else
// refuses, because absence alone cannot exclude a post. strict is for the
// phases after the comment, where the writer went on only after confirming it.
func reviewPublished(in ResumeInput, rec store.ReviewRecord, key string, strict bool) (bool, error) {
	var eff *store.ReviewEffect
	for i := range rec.Effects {
		if rec.Effects[i].Key == key {
			eff = &rec.Effects[i]
		}
	}
	unsettled := func(format string, args ...any) (bool, error) {
		return false, resumeRefuse(ResumeRefusedUnsettled, format, args...)
	}
	switch {
	case eff != nil && (eff.Kind != store.ReviewEffectComment || eff.Round != rec.Round || !strings.EqualFold(eff.HeadSHA, rec.HeadSHA)):
		return false, resumeRefuse(ResumeRefusedRecord, "the review comment effect is for another effect, round or head")
	case strict && eff == nil:
		return unsettled("the review comment write is not recorded although the review went on")
	case strict && eff.State != store.ReviewEffectConfirmed:
		return unsettled("the review comment is not confirmed although the review went on")
	}
	m := ReviewMarker{Repo: rec.Repository, PR: rec.PR, HeadSHA: rec.HeadSHA, Round: rec.Round, Kind: ReviewMarkerReview}
	v, r := rec.Verdict, reviewResult(rec.Verdict)
	body, err := MarkReviewBody(formatReviewComment(rec.Round, rec.MaxRounds, v.Provider, v.Model, rec.HeadSHA, v.Verdict, r.Summary, r.Comments), m)
	if err != nil {
		return false, resumeRefuse(ResumeRefusedRecord, "the stored review cannot be rendered as its marked comment")
	}
	id, err := FindReviewMarker(in.History, in.Candidate.Evidence.Viewer, m, body)
	switch {
	case err == nil && eff != nil && eff.State == store.ReviewEffectConfirmed && eff.CommentID != id:
		return unsettled("the record confirmed another review comment than the marked one found")
	case err == nil && eff != nil && eff.State == store.ReviewEffectAbsent:
		return unsettled("the record proves the review comment absent but it is posted")
	case err == nil:
		return true, nil
	case !errors.Is(err, ErrReviewMarkerAbsent):
		return unsettled("the review comment marker is ambiguous or not usable")
	case eff == nil:
		return unsettled("the review comment write is not recorded and its marker is absent, so no post is excluded")
	case eff.State == store.ReviewEffectConfirmed:
		return unsettled("the confirmed review comment is no longer in the history")
	case reviewShown(in.History, rec.Repository, rec.PR, rec.HeadSHA):
		return unsettled("the history shows a review of this head without its marker, so a post is not excluded")
	}
	for _, c := range in.History.Comments {
		if c.Edited && c.Author == in.Candidate.Evidence.Viewer {
			return unsettled("a comment of the account was edited, so its marker may have been removed")
		}
	}
	return false, nil
}
