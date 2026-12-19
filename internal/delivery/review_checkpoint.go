package delivery

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"

	"dumb-factory/internal/git"
	"dumb-factory/internal/github"
	"dumb-factory/internal/hostcmd"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
)

// reviewCheckpoint writes the interim review records of one ordinary issue
// review. A verified round start (before the reviewer runs), the validated
// verdict (after the head checks and before the comment), the fix start (before
// the Developer runs) and the push of the fix commit (see fixStarted and
// pushIntent) are recorded. So are the approval and the Ready promotion (see
// approvalIntent) and the automation-stopped label of an escalation (see
// labelIntent). A confirmed Ready, merge or closure retires the record.
//
// A conflict repair push of the review's own gate (gateConflicts) is tracked
// the same way, apart from Developer fix pushes (see repairHook): its intent is
// the pending effect repairKey(previous, head), saved right before the push,
// and the exact success of the push pinned to head confirms it. The repair
// never moves the record's phase, verdict or head: an approval stays bound to
// the head it was given for, and only the next verified round start replaces
// them. Before the first round the intent creates the record at the head the
// pull request held.
//
// Promotion: after the final head check and right before the one Ready write,
// the approved phase and the pending effect readyKey(head) are saved for the
// head the reviewer approved. Only the success of that write, or the one
// existing lost-response reconciliation read that finds the reviewed head
// ready, confirms it, and it does so before the record is retired. A failed
// write that the read cannot prove, a canceled run and a failed save leave the
// intent pending; Ready is never repeated and nothing is read for the record.
//
// Labels: the escalation guard saves the pending effect labelKey right after
// its check admitted the label and right before the one attach; the success of
// that call confirms it. That only says the call succeeded: attaching a label
// that is already there succeeds as well, so a confirmed label effect never
// proves the factory owns the label and never authorizes removing it.
//
// One path proves a review comment absent: the run is told to stop after the
// intent of the review comment was saved and before the comment call is made
// (see postComment and commentNotSent). The call is not made, the intent is
// saved as absent and the run ends without further records. Once the call is
// made, no outcome (a failure, a lost response, a cancellation) proves absence,
// and a crash or a failed save leaves the intent pending, or no effect at all.
//
// Every record is marked Interim and never authorizes an automatic replay.
//
// Coverage: with comment reads, which is how production wires it, a record
// names store.ReviewCoverageIntentsV1: the run saved the intent of every
// external write it made (comment, push, Ready, label) before making it, so the
// record is a candidate for later reconciliation against GitHub, never proof
// and never a permission. A checkpoint without comment reads cannot track its
// comments and claims nothing. The claim lapses (see lapse) as soon as the run
// stops recording while the review goes on: an unproven write, a failed save,
// or a write the record cannot name (a comment or label for a round or head it
// does not hold). Writes after that point may be missing from the record, so a
// reader must not read their absence as evidence. When the store itself still
// fails, the lapse cannot be saved and the last record keeps claiming
// coverage; a reader therefore reconciles every candidate with fresh remote
// reads and treats any remote fact the record does not explain as foreign.
//
// Escalation: before the escalation comment and label, the reason of the stop
// is saved with its kind (see escalationIntent), so a label never has to say
// why the factory stopped or who attached it.
//
// With comment reads (see commentReads) the review and escalation comments are
// tracked as well: the intent is saved as a pending effect before the comment
// is posted, and the comment ID is saved as the confirmation after one bounded
// read of the verified history found exactly this host comment by its marker.
// The post itself is never repeated. The whole confirmation runs under one
// deadline of a child context, so slow pages of the two reads cannot add up
// and delay the review; reaching it only stops tracking and never cancels the
// review.
// Anything that cannot prove a write (a failed or unknown write, a failed read,
// an absent, duplicated, edited or foreign marker, a failed save) leaves the
// intent pending, logs the first such failure and stops all further writes of
// the run, so no later record can claim more than the evidence shows.
//
// Checkpointing never changes how a review ends. The first failure to persist
// logs one warning, which names the reason and never record content, and
// stops all further writes of the run. An existing record of the PR, readable
// or not, is left exactly as it is. Only a record this run created is retired.
//
// A reviewLoop runs on one goroutine, so a checkpoint needs no lock; loops of
// different PRs share only the store, which serializes per PR. A nil
// *reviewCheckpoint is valid and does nothing.
type reviewCheckpoint struct {
	records *store.ReviewRecords
	logger  *slog.Logger
	issue   int
	pr      int
	branch  string
	// reads confirm posted comments. Without them the comments are posted
	// plain and no effect is recorded.
	reads commentReads
	// confirmTimeout bounds the whole confirmation of one comment, both reads
	// together; zero selects hostcmd.DefaultTimeout, the limit of one gh call.
	confirmTimeout time.Duration

	// rec is the last record this run saved. A zero Revision means this run
	// has created no record, so it owns none.
	rec store.ReviewRecord
	// ready is the saved intent of the Ready write until it is confirmed.
	ready *pendingWrite
	// escalating is the reason of an escalation that the intent of its comment
	// saves; see escalationIntent.
	escalating *store.ReviewEscalation
	disabled   bool
	// superseded is set when the head the factory now holds differs from the
	// head of rec (a conflict repair pushed a new one) and cleared by the next
	// verified round start. No comment is marked for the superseded head; rec
	// and its effects stay as evidence.
	superseded bool
	warned     bool
	// changed is set when a save found the record replaced by another writer.
	// The record is then not this run's to retire.
	changed bool
}

// newReviewCheckpoint returns the checkpoint of the review of prURL, or nil
// when there is no record store or the URL names no pull request.
func newReviewCheckpoint(records *store.ReviewRecords, issue int, prURL, branch string, logger *slog.Logger) *reviewCheckpoint {
	if records == nil {
		return nil
	}
	if logger == nil {
		logger = slog.Default()
	}
	repo, pr, err := github.ParsePRURL(prURL)
	if err != nil {
		logger.Warn("review checkpointing disabled for this run: the pull request number is unknown")
		return nil
	}
	// A PR number alone names nothing: another repository has its own PR 9.
	if !strings.EqualFold(repo, records.Repository()) {
		logger.Warn("review checkpointing disabled for this run: the pull request belongs to another repository than the records")
		return nil
	}
	return &reviewCheckpoint{records: records, logger: logger, issue: issue, pr: pr, branch: branch}
}

// roundStarted records that the reviewer is about to run on head at round.
// The caller has verified head against the local checkout and the published
// pull request. It is used again for a round repeated on a new head after a
// conflict repair; a call skipped or interrupted by a quota pause is not a new
// start.
func (c *reviewCheckpoint) roundStarted(round, maxRounds int, head string) {
	if c == nil || c.disabled {
		return
	}
	c.superseded = false
	c.save(store.ReviewRecord{
		HeadSHA:   strings.ToLower(head),
		Round:     round,
		MaxRounds: maxRounds,
		Phase:     store.ReviewPhaseReview,
		Effects:   c.carried(round),
	})
}

// observeHead compares the head the factory currently holds with the head of
// the record. A different one (a conflict repair pushed it, possibly inside a
// gate that then failed) supersedes the record: the record is not rewritten,
// so its confirmed effects stay evidence, but nothing is marked until
// roundStarted verifies the new head. An unknown head changes nothing.
func (c *reviewCheckpoint) observeHead(head string) {
	if c != nil && c.rec.Revision > 0 && head != "" && !strings.EqualFold(head, c.rec.HeadSHA) {
		c.superseded = true
	}
}

// verdictReached records the validated verdict of the round for head. provider
// and model are the names the review comment shows.
func (c *reviewCheckpoint) verdictReached(round, maxRounds int, head, provider, model string, res *runner.ReviewResult) {
	if c == nil || c.disabled || res == nil {
		return
	}
	v := &store.ReviewVerdict{Verdict: res.Verdict, Provider: provider, Model: model, Summary: res.Summary}
	for _, f := range res.Comments {
		v.Findings = append(v.Findings, store.ReviewFinding{File: f.File, Line: f.Line, Severity: f.Severity, Comment: f.Comment})
	}
	c.save(store.ReviewRecord{
		HeadSHA:   strings.ToLower(head),
		Round:     round,
		MaxRounds: maxRounds,
		Phase:     store.ReviewPhaseVerdict,
		Verdict:   v,
		Effects:   c.carried(round),
	})
}

// fixStarted records that the Developer is about to run for round on head,
// the reviewed head of the recorded request_changes verdict. It is stored once
// per round, before the first Developer call: a call repeated after a quota
// pause continues the same fix. A record that does not hold exactly this
// verdict (it was not saved, or belongs to another round or head, or its head
// was superseded by a conflict repair) stops recording, since the fix and its
// push would go ahead without it.
func (c *reviewCheckpoint) fixStarted(round int, head string) {
	if c == nil || c.disabled {
		return
	}
	v := c.rec.Verdict
	if c.superseded || c.rec.Revision == 0 || c.rec.Round != round || c.rec.Phase != store.ReviewPhaseVerdict || !strings.EqualFold(c.rec.HeadSHA, head) ||
		v == nil || v.Verdict != store.ReviewVerdictRequestChanges {
		c.stop(unrecordedFix, reasonFixContext)
		return
	}
	rec := c.rec
	rec.Phase = store.ReviewPhaseFix
	rec.Effects = c.carried(round)
	c.save(rec)
}

// recordsFix reports whether a recorded fix start is waiting for its push, so
// the caller knows to read the local fix commit. Without one no read is made.
func (c *reviewCheckpoint) recordsFix() bool {
	return c != nil && !c.disabled && !c.superseded && c.rec.Revision > 0 && c.rec.Phase == store.ReviewPhaseFix
}

// pendingPush is a push whose intent was saved before git push.
type pendingPush struct {
	key string
	fix string
}

func pushKey(head, fix string) string { return "push:" + head + ":" + fix }

// pushIntent prepares the push of the local commit local, which the caller has
// just read from the verified checkout (readErr is the failure of that read).
// It returns the head the push must be pinned to and, when the intent was
// saved, the push to confirm afterwards. The pin is the verified commit itself,
// so a checkout that moves before the push makes it refuse. Nothing is pinned
// when the commit cannot be verified or is no new commit; the push then runs
// as it always did and applies its own checks.
//
// The intent is the record's push phase with the commit as FixSHA and one
// pending push effect for the recorded head. A failed save stops recording but
// still pins the verified commit; the push is made at most once either way.
func (c *reviewCheckpoint) pushIntent(ctx context.Context, local string, readErr error) (string, *pendingPush) {
	if !c.recordsFix() {
		return "", nil
	}
	if ctx.Err() != nil {
		c.disabled = true
		return "", nil
	}
	local = strings.ToLower(local)
	switch {
	case readErr != nil || !git.IsCommitID(local):
		c.stop(unconfirmedPush, reasonLocalHead)
		return "", nil
	case local == c.rec.HeadSHA:
		c.stop(unconfirmedPush, reasonNoFixCommit)
		return "", nil
	}
	key := pushKey(c.rec.HeadSHA, local)
	rec := c.rec
	rec.Phase = store.ReviewPhasePush
	rec.FixSHA = local
	rec.Effects = append(c.carried(c.rec.Round), store.ReviewEffect{
		Key: key, Kind: store.ReviewEffectPush, State: store.ReviewEffectPending, Round: c.rec.Round, HeadSHA: c.rec.HeadSHA, Target: local,
	})
	if c.save(rec); c.disabled {
		return local, nil
	}
	return local, &pendingPush{key: key, fix: local}
}

// pushed confirms p after the push returned head and pushErr. Only a push that
// reported success and the recorded commit confirms it. That includes a push
// that PushBranch reconciled itself: its exact origin read made it return the
// commit without an error. An error that remains (even if the push landed), any
// other commit and a canceled run leave the intent pending and stop recording. The push is never repeated and nothing is read.
func (c *reviewCheckpoint) pushed(ctx context.Context, p *pendingPush, head string, pushErr error) {
	if c == nil || p == nil || c.disabled {
		return
	}
	switch {
	case pushErr != nil && ctx.Err() != nil:
		c.disabled = true
	case pushErr != nil:
		c.stop(unconfirmedPush, reasonPushFailed)
	case !strings.EqualFold(head, p.fix):
		c.stop(unconfirmedPush, reasonPushResult)
	default:
		c.confirm(p.key)
	}
}

// confirm saves the pending effect key as confirmed.
func (c *reviewCheckpoint) confirm(key string) {
	rec := c.rec
	rec.Effects = append([]store.ReviewEffect(nil), c.rec.Effects...)
	for i := range rec.Effects {
		if rec.Effects[i].Key == key {
			rec.Effects[i].State = store.ReviewEffectConfirmed
		}
	}
	c.save(rec)
}

// repairKey names the push of a conflict repair. It differs from pushKey, so a
// repair is never mistaken for the push of a Developer fix.
func repairKey(previous, head string) string { return "repair:" + previous + ":" + head }

// repairHook returns the hook of one conflict gate of round, or nil without a
// checkpoint. Each push of the gate saves its intent first and, after the exact
// success of the push pinned to the intended head, its confirmation. The
// record then no longer describes the head the factory holds, so nothing is
// marked for it until the next verified round start.
func (c *reviewCheckpoint) repairHook(round, maxRounds int) repairPushHook {
	if c == nil {
		return nil
	}
	return func(ctx context.Context, previous, head string) func(context.Context, string, error) {
		p := c.repairIntent(ctx, round, maxRounds, previous, head)
		if p == nil {
			return nil
		}
		return func(ctx context.Context, pushed string, err error) {
			c.pushed(ctx, p, pushed, err)
			c.superseded = true
		}
	}
}

// repairIntent saves the intent to push the verified local head over previous,
// the head the pull request holds. The intent is the pending push effect
// repairKey(previous, head) of the current record and changes nothing else: the
// phase, verdict and head stay, so an approval of the old head is never
// carried over to the new one. Before the first round there is no record yet,
// so it is created in the review phase at previous, with no reviewer started.
// The effect belongs to the record's round, which is the round of the last fix
// when the gate runs before the next one. previous must continue the chain the
// record knows (tip); anything else, heads that are no new commits and a
// failed save stop recording and leave the push to run unrecorded, once.
func (c *reviewCheckpoint) repairIntent(ctx context.Context, round, maxRounds int, previous, head string) *pendingPush {
	if c.disabled {
		return nil
	}
	if ctx.Err() != nil {
		c.disabled = true
		return nil
	}
	previous, head = strings.ToLower(previous), strings.ToLower(head)
	if !git.IsCommitID(previous) || !git.IsCommitID(head) || previous == head {
		c.stop(unrecordedRepair, reasonRepairHeads)
		return nil
	}
	rec := c.rec
	if rec.Revision == 0 {
		rec = store.ReviewRecord{HeadSHA: previous, Round: round, MaxRounds: maxRounds, Phase: store.ReviewPhaseReview}
	} else if previous != c.tip() {
		c.stop(unrecordedRepair, reasonRepairChain)
		return nil
	}
	rec.Effects = append(c.carried(rec.Round), store.ReviewEffect{
		Key: repairKey(previous, head), Kind: store.ReviewEffectPush, State: store.ReviewEffectPending, Round: rec.Round, HeadSHA: previous, Target: head,
	})
	if c.save(rec); c.disabled {
		return nil
	}
	return &pendingPush{key: repairKey(previous, head), fix: head}
}

// pendingWrite is a Ready or label write whose intent was saved before it.
type pendingWrite struct{ key string }

func readyKey(head string) string { return "ready:" + head }

func labelKey(head, label string) string { return "label:" + head + ":" + label }

// unsettled reports whether an effect of the record is still pending. A new
// intent never joins it: the record holds at most one pending effect, and an
// unconfirmed write must be settled before anything else is claimed.
func (c *reviewCheckpoint) unsettled() bool {
	for _, e := range c.rec.Effects {
		if e.State == store.ReviewEffectPending {
			return true
		}
	}
	return false
}

// approvalIntent saves the approval of head and the pending Ready effect for
// it, right before the one Ready write. The caller has just verified head
// against the local checkout and the published pull request, after the
// conflict gate; the record must hold exactly this approve verdict for round
// (it was not saved, or belongs to another head, otherwise) and no pending
// effect. A mismatch (including a head superseded by a conflict repair) and a
// failed save stop recording, and Ready is written once either way. Ready is confirmed by readyConfirmed after its success and left pending
// by readyUnproven.
func (c *reviewCheckpoint) approvalIntent(round int, head string) {
	if c == nil || c.disabled {
		return
	}
	v := c.rec.Verdict
	switch {
	case c.superseded || c.rec.Revision == 0 || c.rec.Round != round || c.rec.Phase != store.ReviewPhaseVerdict || !strings.EqualFold(c.rec.HeadSHA, head) ||
		v == nil || v.Verdict != store.ReviewVerdictApprove:
		c.stop(unrecordedApproval, reasonApprovalContext)
		return
	case c.unsettled():
		c.stop(unsettledWrite, reasonUnsettled)
		return
	}
	key := readyKey(c.rec.HeadSHA)
	rec := c.rec
	rec.Phase = store.ReviewPhaseApproved
	rec.Effects = append(c.carried(round), store.ReviewEffect{
		Key: key, Kind: store.ReviewEffectReady, State: store.ReviewEffectPending, Round: round, HeadSHA: c.rec.HeadSHA,
	})
	if c.save(rec); !c.disabled {
		c.ready = &pendingWrite{key: key}
	}
}

// readyConfirmed saves the Ready effect as confirmed after the write succeeded
// or the one reconciliation read proved the approved head ready. The record
// is retired only afterwards (finish).
func (c *reviewCheckpoint) readyConfirmed() {
	if c == nil || c.ready == nil {
		return
	}
	p := c.ready
	c.ready = nil
	if !c.disabled {
		c.confirm(p.key)
	}
}

// readyUnproven leaves the Ready effect pending: the write failed and the
// reconciliation read could not prove it, or the run was canceled. A canceled
// run stops quietly; anything else logs one fixed-text warning. Either way no
// further record of the run is written, so a later escalation is recorded
// nowhere and Ready is never repeated.
func (c *reviewCheckpoint) readyUnproven(ctx context.Context) {
	if c == nil || c.ready == nil || c.disabled {
		return
	}
	if ctx.Err() != nil {
		c.disabled = true
		return
	}
	c.stop(unconfirmedReady, reasonReadyUnproven)
}

// labelIntent saves the pending effect to attach label to the pull request. The
// escalation guard calls it after its check admitted the label, right before
// the one attach. It needs a verified checkpoint: a record this run saved for
// round, at the head the factory still holds, with nothing pending. Otherwise
// nothing is recorded and the label is attached as before; when this run holds
// a record, that lapses its coverage, since the attach goes ahead without an
// intent. A failed save stops recording; the attach is made once either way.
func (c *reviewCheckpoint) labelIntent(round int, label string) *pendingWrite {
	if c == nil || c.disabled || c.rec.Revision == 0 {
		return nil
	}
	if c.superseded || c.rec.Round != round {
		c.stop(unrecordedLabel, reasonLabelContext)
		return nil
	}
	key := labelKey(c.rec.HeadSHA, label)
	switch {
	case c.unsettled():
		c.stop(unsettledWrite, reasonUnsettled)
		return nil
	case c.hasEffect(key):
		c.stop(unconfirmedLabel, reasonLabelRepeated)
		return nil
	}
	rec := c.rec
	rec.Effects = append(c.carried(round), store.ReviewEffect{
		Key: key, Kind: store.ReviewEffectLabel, State: store.ReviewEffectPending, Round: round, HeadSHA: c.rec.HeadSHA, Target: label,
	})
	if c.save(rec); c.disabled {
		return nil
	}
	return &pendingWrite{key: key}
}

// labelAttached confirms p after the attach returned err. Only a success
// confirms it, and a success only says the call worked: it never proves that
// the factory added the label. An error (even if the label landed) stays
// pending, is never repeated and stops recording; a canceled run stops quietly.
func (c *reviewCheckpoint) labelAttached(ctx context.Context, p *pendingWrite, err error) {
	if c == nil || p == nil || c.disabled {
		return
	}
	switch {
	case err != nil && ctx.Err() != nil:
		c.disabled = true
	case err != nil:
		c.stop(unconfirmedLabel, reasonLabelFailed)
	default:
		c.confirm(p.key)
	}
}

// escalationIntent records why the factory stops the review of round, right
// after the escalation guard admitted it and before the escalation comment and
// the label. It needs the same verified record as the comment and label that
// follow: this run's record of the round at the head the factory holds, with
// nothing pending. Anything else records nothing and changes nothing, and the
// comment and label intents that follow report the gap. The reason of a round
// is saved once.
//
// With comment reads the reason is saved by the same write as the intent of the
// escalation comment (see commentIntent), so one save fewer is needed and a
// failed save still leaves the comment marked. Without them nothing else would
// save it, so it is saved here.
func (c *reviewCheckpoint) escalationIntent(round int, reason escalationReason) {
	if c == nil || c.disabled || c.superseded || c.rec.Revision == 0 || c.rec.Round != round || c.rec.Escalation != nil || c.unsettled() {
		return
	}
	esc := &store.ReviewEscalation{Kind: escalationKind(reason), Reason: string(reason)}
	if c.reads.usable() {
		c.escalating = esc
		return
	}
	rec := c.rec
	rec.Escalation = esc
	rec.Effects = c.carried(round)
	c.save(rec)
}

// escalationKind classifies a reason. Only a failure of the factory or its
// tools is technical; everything that needs a person's judgment, and every
// reason this list does not know, is a handoff, so a new reason is never taken
// for something an explicit retry may address. A blocked PR write
// (prWriteBlocked) and work that is no longer eligible (conflictIneligible) can
// stand for a human hold or a changed PR, so they are handoffs too.
func escalationKind(reason escalationReason) store.ReviewEscalationKind {
	switch reason {
	case promptFailed, reviewerFailed, readyFailed, fixFailed, fixIncomplete, wrongFixBranch, pushFailed, headUnverified,
		conflictCheckFailed, conflictRepairFailed, conflictDraftFailed, conflictPushFailed:
		return store.ReviewEscalationTechnical
	}
	return store.ReviewEscalationHandoff
}

func (c *reviewCheckpoint) hasEffect(key string) bool {
	for _, e := range c.rec.Effects {
		if e.Key == key {
			return true
		}
	}
	return false
}

// tip is the head the pull request holds according to the record: the record's
// head, moved by every confirmed push after it in order.
func (c *reviewCheckpoint) tip() string {
	tip := c.rec.HeadSHA
	for _, e := range c.rec.Effects {
		if e.Kind == store.ReviewEffectPush && e.State == store.ReviewEffectConfirmed {
			tip = e.Target
		}
	}
	return tip
}

// carried returns the effects of the record this run saved for round. A round
// repeated on a new head after a conflict repair keeps them: within a round an
// effect is never dropped. A new round starts without effects.
func (c *reviewCheckpoint) carried(round int) []store.ReviewEffect {
	if c.rec.Revision == 0 || c.rec.Round != round {
		return nil
	}
	return append([]store.ReviewEffect(nil), c.rec.Effects...)
}

// finish retires the record this run created after a directly observed
// terminal outcome of the pull request: Ready, merged or closed. Every other
// outcome keeps the record. It still runs after checkpointing was disabled,
// because it only removes this run's own interim record: the stored record
// must still be the last revision this run saved, for the same issue and
// branch. A record that is already gone is retired, so there is nothing to do.
// One that changed or cannot be read stays for a person to inspect.
func (c *reviewCheckpoint) finish(outcome reviewOutcome) {
	if c == nil || c.rec.Revision == 0 || c.changed {
		return
	}
	var terminal store.ReviewOutcome
	switch outcome {
	case reviewApproved:
		terminal = store.ReviewOutcomeReady
	case reviewMerged:
		terminal = store.ReviewOutcomeMerged
	case reviewClosed:
		terminal = store.ReviewOutcomeClosed
	default:
		return
	}
	cur, err := c.records.Load(c.pr)
	if errors.Is(err, store.ErrReviewRecordMissing) {
		return
	}
	if err != nil || cur.Revision != c.rec.Revision || !cur.Interim || cur.Issue != c.rec.Issue || cur.Branch != c.rec.Branch {
		c.warn("the review record is not the one this run saved, or cannot be read, and stays in place", err)
		return
	}
	if err := c.records.Retire(c.pr, terminal); err != nil {
		c.warn("the interim review record could not be retired and stays in place", err)
	}
}

// commentReads are the two reads that confirm a posted comment. evidence reads
// the authenticated account with its type and the current head of the pull
// request, history reads the verified comment history at that head. Both are
// used only by a checkpoint and only after a comment was posted, so a review
// without records makes no extra read.
type commentReads struct {
	evidence func(ctx context.Context, repo string, number int) (github.PREligibilityEvidence, error)
	history  func(ctx context.Context, repo string, number int, head string) (github.PRHistory, error)
}

func (r commentReads) usable() bool { return r.evidence != nil && r.history != nil }

// productionCommentReads reads through the gh client.
func productionCommentReads() commentReads {
	c := github.NewClient(nil)
	return commentReads{evidence: c.FetchPREligibilityEvidence, history: c.FetchPRHistory}
}

// Fixed reasons of an unconfirmed comment. They never repeat comment text,
// authors or errors.
const (
	reasonUnmarkable = "the comment cannot carry a marker"
	reasonRepeated   = "the record already names this comment"
	reasonPostFailed = "the comment write failed or its outcome is unknown"
	reasonReadFailed = "the comment could not be read back from GitHub"
	reasonTimedOut   = "reading the comment back from GitHub took too long"
	reasonAbsent     = "the comment is not visible in the verified history"
	reasonAmbiguous  = "the comment marker is duplicated, edited or not from the trusted account"
	reasonContext    = "the history does not describe this pull request, account and comment"

	unconfirmedComment = "review checkpointing disabled for this run; a comment stays unconfirmed in the record"

	reasonFixContext  = "the record does not describe this review fix"
	reasonLocalHead   = "the local fix commit could not be verified"
	reasonNoFixCommit = "the checkout holds no commit beyond the reviewed head"
	reasonPushFailed  = "the push failed or its outcome is unknown"
	reasonPushResult  = "the push did not report the recorded commit"

	reasonRepairHeads = "the repair does not name a new verified commit over a verified head"
	reasonRepairChain = "the repair does not continue the head the record knows"

	reasonApprovalContext = "the record does not describe this approval"
	reasonReadyUnproven   = "marking the pull request ready failed or could not be proven"
	reasonLabelFailed     = "the label write failed or its outcome is unknown"
	reasonLabelRepeated   = "the record already names this label"
	reasonUnsettled       = "an earlier write of the record is not confirmed"
	reasonCommentContext  = "the record does not hold this round and head for the comment"
	reasonLabelContext    = "the record does not hold this round and head for the label"

	unrecordedApproval = "review checkpointing disabled for this run; the approval is not recorded"
	unconfirmedReady   = "review checkpointing disabled for this run; the Ready promotion stays unconfirmed in the record"
	unconfirmedLabel   = "review checkpointing disabled for this run; the label stays unconfirmed in the record"
	unsettledWrite     = "review checkpointing disabled for this run; an earlier write stays unconfirmed in the record"
	unrecordedComment  = "review checkpointing disabled for this run; a comment is posted without a record"
	unrecordedLabel    = "review checkpointing disabled for this run; the label is attached without a record"

	unrecordedFix    = "review checkpointing disabled for this run; the review fix is not recorded"
	unrecordedRepair = "review checkpointing disabled for this run; the conflict repair is not recorded"
	unconfirmedPush  = "review checkpointing disabled for this run; a push stays unconfirmed in the record"
)

// pendingComment is a comment whose intent was saved before it is posted.
type pendingComment struct {
	marker ReviewMarker
	key    string
	body   string
}

// commentIntent prepares the comment of kind for round. It returns the body to
// post and, when the intent was saved, the comment to confirm afterwards. The
// body is visible unchanged unless the checkpoint can track the comment: it
// needs comment reads, a record this run saved for the same round (the review
// comment also needs the verdict phase) and a visible text that can carry a
// marker. The marker names the full head the round was recorded for, so an
// escalation for a round the record has not reached, or whose recorded head a
// conflict repair superseded, is posted plain and recorded nowhere; that lapses
// the coverage of this run's record. Without any record of this run (an
// escalation before the first verified round start) there is nothing to lapse.
//
// The caller posts the returned body once, whatever the result.
func (c *reviewCheckpoint) commentIntent(kind ReviewMarkerKind, round int, visible string) (string, *pendingComment) {
	if c == nil || c.disabled || !c.reads.usable() || c.rec.Revision == 0 {
		return visible, nil
	}
	if c.superseded || c.rec.Round != round || (kind == ReviewMarkerReview && c.rec.Phase != store.ReviewPhaseVerdict) {
		c.stop(unrecordedComment, reasonCommentContext)
		return visible, nil
	}
	m := ReviewMarker{Repo: c.records.Repository(), PR: c.pr, HeadSHA: c.rec.HeadSHA, Round: round, Kind: kind}
	key, err := m.Key()
	if err != nil {
		c.stop(unconfirmedComment, reasonUnmarkable)
		return visible, nil
	}
	body, err := MarkReviewBody(visible, m)
	if err != nil {
		c.stop(unconfirmedComment, reasonUnmarkable)
		return visible, nil
	}
	switch {
	case c.hasEffect(key):
		c.stop(unconfirmedComment, reasonRepeated)
		return visible, nil
	case c.unsettled():
		c.stop(unsettledWrite, reasonUnsettled)
		return visible, nil
	}
	rec := c.rec
	if kind == ReviewMarkerEscalation && c.escalating != nil {
		rec.Escalation = c.escalating
	}
	c.escalating = nil
	rec.Effects = append(c.carried(round), store.ReviewEffect{
		Key: key, Kind: store.ReviewEffectComment, State: store.ReviewEffectPending, Round: round, HeadSHA: c.rec.HeadSHA,
	})
	if c.save(rec); c.disabled {
		// The intent may or may not be stored; the one post still carries the
		// marker, so it can be recognized later.
		return body, nil
	}
	return body, &pendingComment{marker: m, key: key, body: body}
}

// commentPosted confirms p after the post returned postErr. It reads at most
// once the account and once the history, both under one deadline derived from
// ctx, and only when the post reported success and ctx is still active; a
// canceled run stops quietly with the intent pending, and a deadline stops
// tracking with a warning. Every outcome other than exactly one matching comment of the
// trusted account leaves the intent pending and stops recording.
func (c *reviewCheckpoint) commentPosted(ctx context.Context, p *pendingComment, postErr error) {
	if c == nil || p == nil {
		return
	}
	if ctx.Err() != nil {
		c.disabled = true
		return
	}
	if postErr != nil {
		c.stop(unconfirmedComment, reasonPostFailed)
		return
	}
	timeout := c.confirmTimeout
	if timeout <= 0 {
		timeout = hostcmd.DefaultTimeout
	}
	readCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	id, reason := c.findComment(readCtx, p)
	if reason != "" {
		switch {
		case ctx.Err() != nil:
			c.disabled = true
		case readCtx.Err() != nil:
			c.stop(unconfirmedComment, reasonTimedOut)
		default:
			c.stop(unconfirmedComment, reason)
		}
		return
	}
	rec := c.rec
	rec.Effects = append([]store.ReviewEffect(nil), c.rec.Effects...)
	for i := range rec.Effects {
		if rec.Effects[i].Key == p.key {
			rec.Effects[i].State = store.ReviewEffectConfirmed
			rec.Effects[i].CommentID = id
		}
	}
	c.save(rec)
}

// commentNotSent saves the pending review comment p as absent. The caller has
// found its run stopped after the intent was saved and before the comment call,
// and returns without making it: the one place where a comment is proven not to
// have been written. It is the end of the run's records, so nothing is saved
// afterwards and the intent can never be posted by this run. Only a pending
// comment effect of the record this run saved changes; anything else stops
// recording. A failed save leaves the intent pending (a store that refuses it
// refuses the lapse too, and a pending intent is no proof), warns once and
// changes nothing else: the review ends as canceled either way.
func (c *reviewCheckpoint) commentNotSent(p *pendingComment) {
	if c == nil || p == nil || c.disabled {
		return
	}
	rec := c.rec
	rec.Effects = append([]store.ReviewEffect(nil), c.rec.Effects...)
	found := false
	for i := range rec.Effects {
		if e := &rec.Effects[i]; e.Key == p.key && e.Kind == store.ReviewEffectComment && e.State == store.ReviewEffectPending {
			e.State, found = store.ReviewEffectAbsent, true
		}
	}
	if !found {
		c.stop(unconfirmedComment, reasonCommentContext)
		return
	}
	c.save(rec)
	c.disabled = true
}

// findComment returns the opaque ID of the one comment that carries p, or the
// fixed reason it could not be proven.
func (c *reviewCheckpoint) findComment(ctx context.Context, p *pendingComment) (string, string) {
	repo := c.records.Repository()
	ev, err := c.reads.evidence(ctx, repo, c.pr)
	if err != nil {
		return "", reasonReadFailed
	}
	if !strings.EqualFold(ev.Repo, repo) || ev.Number != c.pr {
		return "", reasonContext
	}
	h, err := c.reads.history(ctx, repo, c.pr, ev.HeadSHA)
	if err != nil {
		return "", reasonReadFailed
	}
	id, err := FindReviewMarker(h, ev.Viewer, p.marker, p.body)
	switch {
	case err == nil:
		return id, ""
	case errors.Is(err, ErrReviewMarkerAbsent):
		return "", reasonAbsent
	case errors.Is(err, ErrReviewMarkerAmbiguous):
		return "", reasonAmbiguous
	}
	return "", reasonContext
}

// stop disables the rest of the run's records, logs the first failure and
// lapses the coverage of the record this run saved: the review goes on, so
// later writes may be missing from it.
func (c *reviewCheckpoint) stop(message, reason string) {
	c.disabled = true
	c.warnReason(message, reason)
	c.lapse()
}

// lapse marks the record this run last saved as lapsed, once, when the store
// still lets it. A run that never saved a record, one whose record another
// writer replaced and one that claimed no coverage have nothing to lapse. A
// failed save is ignored: the failure that led here has been reported, the
// record stays as it was, and a reader reconciles every candidate with GitHub
// anyway. A shutdown does not lapse: it ends the run without further writes, so
// its intents stay pending for reconciliation.
func (c *reviewCheckpoint) lapse() {
	if c.rec.Revision == 0 || c.changed || c.rec.Coverage != store.ReviewCoverageIntentsV1 {
		return
	}
	rec := c.rec
	rec.Coverage = store.ReviewCoverageLapsed
	if saved, err := c.records.Save(rec); err == nil {
		c.rec = saved
	}
}

func (c *reviewCheckpoint) save(rec store.ReviewRecord) {
	rec.Repository = c.records.Repository()
	rec.Issue = c.issue
	rec.PR = c.pr
	rec.Branch = c.branch
	rec.Interim = true
	rec.Coverage = store.ReviewCoverageNone
	if c.reads.usable() {
		rec.Coverage = store.ReviewCoverageIntentsV1
	}
	rec.Revision = c.rec.Revision
	saved, err := c.records.Save(rec)
	if err != nil {
		c.disabled = true
		c.changed = c.changed || (c.rec.Revision > 0 && errors.Is(err, store.ErrReviewRecordStale))
		c.warn("review checkpointing disabled for this run; the review continues without durable records", err)
		c.lapse()
		return
	}
	c.rec = saved
}

// warn logs the first failure of the run. The reason is fixed text: errors
// can quote paths or parts of a file, so they are classified, never printed.
// A nil err (a record that is not ours) has no classification.
func (c *reviewCheckpoint) warn(message string, err error) {
	c.warnReason(message, c.reason(err))
}

func (c *reviewCheckpoint) warnReason(message, reason string) {
	if c.warned {
		return
	}
	c.warned = true
	c.logger.Warn(message, "pr", c.pr, "reason", reason)
}

func (c *reviewCheckpoint) reason(err error) string {
	switch {
	case err == nil:
		return "the stored record differs from the one this run saved"
	case errors.Is(err, store.ErrReviewRecordStale) && c.rec.Revision == 0:
		return "an earlier review record of this pull request exists and was left untouched"
	case errors.Is(err, store.ErrReviewRecordStale):
		return "the review record changed outside this run"
	case errors.Is(err, store.ErrReviewRecordCorrupt):
		return "the existing review record is corrupt and was left untouched"
	case errors.Is(err, store.ErrReviewRecordVersion):
		return "the existing review record has an unsupported schema version and was left untouched"
	case errors.Is(err, store.ErrReviewRecordIdentity):
		return "the existing review record belongs to another repository or pull request"
	case errors.Is(err, store.ErrReviewRecordUnsafe):
		return "a review record path is not a plain private file"
	case errors.Is(err, store.ErrReviewRecordTooLarge):
		return "the review record exceeds the size limit"
	case errors.Is(err, store.ErrReviewRecordLimit):
		return "the repository has too many review records"
	case errors.Is(err, store.ErrRepoNotOwned):
		return "the repository ownership lock is no longer held"
	case errors.Is(err, store.ErrReviewRecordInvalid):
		return "the review does not fit the record rules or bounds"
	}
	return "the record could not be read, written or removed"
}
