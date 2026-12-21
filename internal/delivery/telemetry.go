package delivery

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"dumb-factory/internal/config"
	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/runner/acp"
	"dumb-factory/internal/store"
)

// Stage IDs of the built-in blueprints. A stage ID names a logical step; its
// attempt counts the invocations made for it within one run.
const (
	stageIDImplementation = "implementation"
	stageIDReview         = "review"
	stageIDFix            = "fix"
	stageIDConflictRepair = "conflict-repair"
	stageIDArchive        = "archive"
	stageIDMergeWait      = "merge-wait"
)

// Worker IDs of the built-in blueprints.
const (
	workerCoder    = "coder"
	workerReviewer = "reviewer"
	workerHost     = store.WorkerHost
)

// Step statuses recorded for harness invocations that did not end with a
// result.
const (
	stepStatusError    = "error"
	stepStatusQuota    = "quota"
	stepStatusCanceled = "canceled"
)

// maxStepSummaryBytes bounds the summary copied into a step.
const maxStepSummaryBytes = 512

// stepKind describes one logical step of a blueprint.
type stepKind struct {
	stage   store.Stage
	stageID string
	role    string
	worker  string
}

var (
	stepImplement = stepKind{store.StageCoding, stageIDImplementation, "coding", workerCoder}
	stepReview    = stepKind{store.StageReviewing, stageIDReview, "reviewing", workerReviewer}
	stepFix       = stepKind{store.StageFixing, stageIDFix, "fixing", workerCoder}
	stepConflict  = stepKind{store.StageFixing, stageIDConflictRepair, "fixing", workerCoder}
	stepArchive   = stepKind{store.StageArchiving, stageIDArchive, "archiving", workerCoder}
)

// stepKindForRole maps a gate role to its step. Conflict repairs of an
// archive stay in the archiving stage.
func stepKindForRole(role, blueprint string) stepKind {
	switch role {
	case roleFix:
		return stepFix
	case roleConflict:
		k := stepConflict
		if blueprint == store.BlueprintArchive {
			k.stage = store.StageArchiving
		}
		return k
	case roleArchive:
		return stepArchive
	case roleReview:
		return stepReview
	}
	return stepImplement
}

// Telemetry connects the delivery workflows to the single telemetry writer.
// The caller owns the writer: it creates it before any delivery work starts
// and closes it after the last run finished. Every method is safe on a nil
// *Telemetry, which disables recording, and a storage problem never reaches a
// worker: the writer's queue never blocks and failures are only logged.
type Telemetry struct {
	w      *store.Writer
	logger *slog.Logger
	// onPause, when set, receives every provider transition together with
	// the slots it affects, before the transition reaches the writer.
	onPause func(ev runner.PauseEvent, slots []int)

	mu     sync.Mutex
	active map[*runTrace]struct{}
}

// NewTelemetry returns the run recorder of w. A nil writer disables
// recording. onPause, when non-nil, observes provider transitions before
// they are recorded (the dashboard uses it); it must not block.
func NewTelemetry(w *store.Writer, logger *slog.Logger, onPause func(ev runner.PauseEvent, slots []int)) *Telemetry {
	if w == nil {
		return nil
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &Telemetry{w: w, logger: logger, onPause: onPause, active: map[*runTrace]struct{}{}}
}

// begin starts a run. It returns nil, which every runTrace method accepts,
// when telemetry is disabled or the writer refused the run.
func (t *Telemetry) begin(blueprint string, r store.RunSummary) *runTrace {
	if t == nil {
		return nil
	}
	r.BlueprintID = blueprint
	if r.Stage == "" {
		r.Stage = store.StagePreparingWorktree
	}
	r.Status = store.StatusRunning
	sum, err := t.w.Begin(r)
	if err != nil {
		t.logger.Warn("telemetry: could not record run, continuing without it", "err", err)
		return nil
	}
	tr := &runTrace{t: t, blueprint: blueprint, sum: sum}
	t.mu.Lock()
	t.active[tr] = struct{}{}
	t.mu.Unlock()
	return tr
}

// beginIssue starts the run of an issue worker in slot.
func (t *Telemetry) beginIssue(slot int, issue *github.Issue) *runTrace {
	if t == nil || issue == nil {
		return nil
	}
	return t.begin(store.BlueprintIssue, store.RunSummary{
		Kind:        store.KindIssue,
		IssueNumber: issue.Number,
		Milestone:   issue.MilestoneTitle(),
		Slot:        slot,
	})
}

// beginArchive starts the run that archives changes for ms. Archive work runs
// while the pool is idle, so it has no slot.
func (t *Telemetry) beginArchive(ms github.MilestoneInfo, changes []string) *runTrace {
	return t.begin(store.BlueprintArchive, store.RunSummary{
		Kind:          store.KindArchive,
		ArchiveChange: strings.Join(changes, ","),
		Milestone:     ms.Title,
	})
}

// ArchiveTrace records one archive run: the archive coder, its conflict
// repairs and the wait for the archive PR to merge, including a reused PR.
// Its methods are safe on a nil receiver, which disables recording.
type ArchiveTrace struct{ tr *runTrace }

// BeginArchive starts the run that archives changes for ms. It returns nil
// when telemetry is disabled or the writer refused the run.
func (t *Telemetry) BeginArchive(ms github.MilestoneInfo, changes []string) *ArchiveTrace {
	tr := t.beginArchive(ms, changes)
	if tr == nil {
		return nil
	}
	return &ArchiveTrace{tr: tr}
}

// Context returns ctx carrying the run, so the archive coder, its repairs and
// the merge wait record into it.
func (a *ArchiveTrace) Context(ctx context.Context) context.Context {
	if a == nil {
		return ctx
	}
	return withTrace(ctx, a.tr)
}

// Published records the archive PR of the run.
func (a *ArchiveTrace) Published(pr github.ArchivePR) {
	if a == nil {
		return
	}
	a.tr.published(pr.URL, pr.Branch)
}

// WaitMerge records waiting for the archive PR to merge as a host step. It
// returns the function that ends the wait with the observed outcome.
func (a *ArchiveTrace) WaitMerge() func(outcome PROutcome) {
	if a == nil {
		return func(PROutcome) {}
	}
	end := a.tr.waitMerge()
	return func(outcome PROutcome) { end(string(outcome)) }
}

// Finish ends the run with the terminal state of the archive attempt.
func (a *ArchiveTrace) Finish(outcome PROutcome, err error) {
	if a == nil {
		return
	}
	a.tr.finishArchive(outcome, err)
}

// beginRepair starts the run of a conflict repair of a published PR found
// while no worker held it (idle reconciliation). Archive PRs belong to the
// archive blueprint; issue PRs to the issue blueprint, with the issue number
// taken from the branch name.
func (t *Telemetry) beginRepair(snap github.PRSnapshot) *runTrace {
	if t == nil {
		return nil
	}
	r := store.RunSummary{Kind: store.KindIssue, IssueNumber: issueFromBranch(snap.HeadRefName), PRURL: snap.URL, Branch: snap.HeadRefName}
	blueprint := store.BlueprintIssue
	if isArchiveBranch(snap.HeadRefName) {
		r.Kind, r.IssueNumber, blueprint = store.KindArchive, 0, store.BlueprintArchive
	}
	return t.begin(blueprint, r)
}

// observePause records a sanitized provider transition. It is the
// runner.PauseObserver of the pause coordinator: it never blocks, so
// scheduling never depends on telemetry. Slots whose current run last used
// the provider are listed as affected.
func (t *Telemetry) observePause(ev runner.PauseEvent) {
	if t == nil {
		return
	}
	slots := t.slotsUsing(ev.Provider)
	if t.onPause != nil {
		t.onPause(ev, slots)
	}
	pe := store.ProviderEvent{
		Time:     ev.Time,
		Kind:     ev.Kind,
		Provider: ev.Provider,
		Role:     ev.Role,
		Reason:   ev.Reason,
		Slots:    slots,
	}
	if !ev.NextAttempt.IsZero() {
		next := ev.NextAttempt
		pe.NextAttempt = &next
	}
	if !ev.ResetAt.IsZero() {
		reset := ev.ResetAt
		pe.ResetAt = &reset
	}
	if !t.w.RecordProvider(pe) {
		t.logger.Warn("telemetry: dropped provider transition", "event", ev.Kind, "provider", ev.Provider)
	}
}

// slotsUsing lists the sorted slots of active runs that last used provider.
func (t *Telemetry) slotsUsing(provider string) []int {
	t.mu.Lock()
	traces := make([]*runTrace, 0, len(t.active))
	for tr := range t.active {
		traces = append(traces, tr)
	}
	t.mu.Unlock()
	seen := map[int]bool{}
	var slots []int
	for _, tr := range traces {
		if slot, ok := tr.slotIfUsing(provider); ok && !seen[slot] {
			seen[slot] = true
			slots = append(slots, slot)
		}
	}
	for i := 1; i < len(slots); i++ {
		for j := i; j > 0 && slots[j-1] > slots[j]; j-- {
			slots[j-1], slots[j] = slots[j], slots[j-1]
		}
	}
	return slots
}

func (t *Telemetry) forget(tr *runTrace) {
	t.mu.Lock()
	delete(t.active, tr)
	t.mu.Unlock()
}

// runTrace records one run. Its methods are safe for concurrent use and on a
// nil receiver.
type runTrace struct {
	t         *Telemetry
	blueprint string

	mu          sync.Mutex
	sum         store.RunSummary
	provider    string
	pendingWait time.Duration
	finished    bool
}

type traceKey struct{}
type roundKey struct{}

// withTrace returns ctx carrying tr. A nil trace leaves ctx unchanged.
func withTrace(ctx context.Context, tr *runTrace) context.Context {
	if tr == nil {
		return ctx
	}
	return context.WithValue(ctx, traceKey{}, tr)
}

// traceFrom returns the run recorded for ctx, or nil.
func traceFrom(ctx context.Context) *runTrace {
	tr, _ := ctx.Value(traceKey{}).(*runTrace)
	return tr
}

// withRound returns ctx marking the logical review round of later steps.
func withRound(ctx context.Context, round int) context.Context {
	return context.WithValue(ctx, roundKey{}, round)
}

func roundFrom(ctx context.Context) int {
	n, _ := ctx.Value(roundKey{}).(int)
	return n
}

// send publishes the current summary with an optional event. Callers hold
// tr.mu.
func (tr *runTrace) send(ev *store.Event) {
	if !tr.t.w.Update(tr.sum, ev) {
		tr.t.logger.Debug("telemetry: update dropped", "run_id", tr.sum.RunID)
	}
}

// slotIfUsing returns the worker slot of the run when it last used provider.
// Runs outside the worker slots (archive and idle repair runs have slot 0)
// are never listed.
func (tr *runTrace) slotIfUsing(provider string) (int, bool) {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if tr.finished || tr.sum.Slot <= 0 || tr.provider == "" || tr.provider != provider {
		return 0, false
	}
	return tr.sum.Slot, true
}

// setStage moves the run to stage s, recording an event on a change. Callers
// hold tr.mu.
func (tr *runTrace) setStage(s store.Stage, ev store.Event) {
	if tr.sum.Stage == s && ev.StageID == "" {
		return
	}
	tr.sum.Stage = s
	ev.Type = store.EventStage
	ev.Stage = s
	ev.Status = store.StatusRunning
	ev.BlueprintID = tr.blueprint
	tr.send(&ev)
}

// stage records a lifecycle stage transition.
func (tr *runTrace) stage(s store.Stage) {
	if tr == nil {
		return
	}
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if tr.finished {
		return
	}
	tr.setStage(s, store.Event{})
}

// published records the PR and branch of the run.
func (tr *runTrace) published(prURL, branch string) {
	if tr == nil {
		return
	}
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if tr.finished {
		return
	}
	if prURL != "" {
		tr.sum.PRURL = prURL
	}
	if branch != "" {
		tr.sum.Branch = branch
	}
	tr.send(nil)
}

// progress records live harness progress. Only the latest note is kept.
func (tr *runTrace) progress(note string, turn int) {
	if tr == nil {
		return
	}
	tr.mu.Lock()
	id, done := tr.sum.RunID, tr.finished
	tr.mu.Unlock()
	if !done {
		tr.t.w.Progress(id, note, turn)
	}
}

// noteProvider records the provider the run is about to use, so a slot that is
// still waiting behind a pause before its first invocation is listed as
// affected by the provider's transitions.
func (tr *runTrace) noteProvider(provider string) {
	if tr == nil || provider == "" {
		return
	}
	tr.mu.Lock()
	if !tr.finished {
		tr.provider = provider
	}
	tr.mu.Unlock()
}

// noteWait accumulates time spent waiting for a paused provider. It is
// attached to the next invocation, apart from its execution time.
func (tr *runTrace) noteWait(d time.Duration) {
	if tr == nil || d <= 0 {
		return
	}
	tr.mu.Lock()
	tr.pendingWait += d
	tr.mu.Unlock()
}

// stepRun is an invocation in flight.
type stepRun struct {
	kind     stepKind
	provider string
	model    string
	round    int
	attempt  int
	wait     time.Duration
	started  time.Time
}

// startStep opens an invocation of kind: it moves the run to the step's
// stage and numbers the attempt within the run and stage.
func (tr *runTrace) startStep(kind stepKind, provider, model string, round int) *stepRun {
	if tr == nil {
		return nil
	}
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if tr.finished {
		return nil
	}
	sr := &stepRun{
		kind:     kind,
		provider: provider,
		model:    model,
		round:    round,
		attempt:  tr.sum.NextAttempt(kind.stageID),
		wait:     tr.pendingWait,
		started:  tr.t.w.Now(),
	}
	tr.pendingWait = 0
	tr.provider = provider
	tr.setStage(kind.stage, store.Event{StageID: kind.stageID, WorkerID: kind.worker, Attempt: sr.attempt})
	return sr
}

// stepOutcome is what a finished invocation reported. Metrics a provider did
// not report stay nil.
type stepOutcome struct {
	status  string
	summary string
	logFile string
	metrics runner.Metrics
	acp     *store.ACPAttempt
}

// finishStep records the finished invocation as a step of the run.
func (tr *runTrace) finishStep(sr *stepRun, out stepOutcome) {
	if tr == nil || sr == nil {
		return
	}
	end := tr.t.w.Now()
	started, finished := sr.started, end
	step := store.Step{
		BlueprintID:  tr.blueprint,
		StageID:      sr.kind.stageID,
		WorkerID:     sr.kind.worker,
		Attempt:      sr.attempt,
		Role:         sr.kind.role,
		Provider:     sr.provider,
		Model:        sr.model,
		Round:        sr.round,
		StartedAt:    &started,
		FinishedAt:   &finished,
		DurationMS:   max(end.Sub(sr.started).Milliseconds(), 0),
		WaitMS:       sr.wait.Milliseconds(),
		NumTurns:     out.metrics.NumTurns,
		InputTokens:  out.metrics.InputTokens,
		OutputTokens: out.metrics.OutputTokens,
		CostUSD:      out.metrics.CostUSD,
		Status:       out.status,
		LogFile:      out.logFile,
		Summary:      truncateText(out.summary, maxStepSummaryBytes),
	}
	if out.acp != nil {
		step.Transport = "acp"
		step.ACP = out.acp
	}
	tr.appendStep(step)
}

// appendStep adds step to the run and publishes it with its event.
func (tr *runTrace) appendStep(step store.Step) {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if tr.finished {
		return
	}
	tr.sum.Steps = append(tr.sum.Steps, step)
	ev := store.Event{
		Type:        store.EventStep,
		Stage:       tr.sum.Stage,
		Status:      store.StatusRunning,
		BlueprintID: step.BlueprintID,
		StageID:     step.StageID,
		WorkerID:    step.WorkerID,
		Attempt:     step.Attempt,
		Step:        &step,
	}
	tr.send(&ev)
}

// waitMerge records waiting for the PR to merge as a host step. It returns
// the function that ends the wait and records its duration separately from
// any harness execution.
func (tr *runTrace) waitMerge() func(outcome string) {
	if tr == nil {
		return func(string) {}
	}
	tr.mu.Lock()
	attempt := tr.sum.NextAttempt(stageIDMergeWait)
	started := tr.t.w.Now()
	before := len(tr.sum.Steps)
	tr.setStage(store.StageWaitingMerge, store.Event{StageID: stageIDMergeWait, WorkerID: workerHost, Attempt: attempt})
	tr.mu.Unlock()
	return func(outcome string) {
		end := tr.t.w.Now()
		// Repairs and reviews during the wait are recorded as their own
		// steps, so only the remaining time counts as waiting.
		tr.mu.Lock()
		var busy int64
		for _, st := range tr.sum.Steps[min(before, len(tr.sum.Steps)):] {
			busy += st.DurationMS + st.WaitMS
		}
		tr.mu.Unlock()
		tr.appendStep(store.Step{
			BlueprintID: tr.blueprint,
			StageID:     stageIDMergeWait,
			WorkerID:    workerHost,
			Attempt:     attempt,
			Role:        string(store.StageWaitingMerge),
			StartedAt:   &started,
			FinishedAt:  &end,
			DurationMS:  max(end.Sub(started).Milliseconds()-busy, 0),
			Status:      outcome,
		})
	}
}

// finish ends the run exactly once with its terminal status and stage.
func (tr *runTrace) finish(status store.Status, stage store.Stage, summary string) {
	tr.finishEvent(status, stage, summary, store.Event{Type: store.EventStage})
}

func (tr *runTrace) finishEvent(status store.Status, stage store.Stage, summary string, ev store.Event) {
	if tr == nil {
		return
	}
	tr.mu.Lock()
	if tr.finished {
		tr.mu.Unlock()
		return
	}
	tr.finished = true
	now := tr.t.w.Now()
	tr.sum.Status = status
	if stage != "" {
		tr.sum.Stage = stage
	}
	tr.sum.Summary = truncateText(summary, maxStepSummaryBytes)
	tr.sum.FinishedAt = &now
	tr.sum.DurationMS = max(now.Sub(tr.sum.StartedAt).Milliseconds(), 0)
	tr.sum.ProgressNote = ""
	tr.sum.CurrentTurn = 0
	ev.Stage, ev.Status, ev.BlueprintID, ev.Note = tr.sum.Stage, status, tr.blueprint, tr.sum.Summary
	tr.send(&ev)
	tr.mu.Unlock()
	tr.t.forget(tr)
}

// finishIssue records the worker's terminal result. Interrupted runs keep
// their last active stage.
func (tr *runTrace) finishIssue(res Result) {
	switch res {
	case ResultMerged:
		tr.finish(store.StatusSucceeded, store.StageCompleted, "merged")
	case ResultHandoff:
		tr.finish(store.StatusEscalated, store.StageEscalated, "handed off to a human after review")
	case ResultEscalated:
		tr.finish(store.StatusEscalated, store.StageEscalated, "escalated to a human")
	case ResultCanceled:
		tr.finish(store.StatusInterrupted, "", "stopped by shutdown")
	default:
		tr.finish(store.StatusFailed, store.StageFailed, "failed")
	}
}

// finishRepair records the observed repair result. Shutdown interrupts a
// repair without an error, a terminal outcome or a new head.
func (tr *runTrace) finishRepair(canceled bool, action conflictAction, err error) {
	switch {
	case errors.Is(err, context.Canceled):
		tr.finish(store.StatusInterrupted, "", "stopped by shutdown")
	case err != nil:
		tr.finish(store.StatusFailed, store.StageFailed, "conflict repair did not run")
	case action.stop && (action.outcome == monitorEscalated || action.outcome == monitorHandoff):
		tr.finish(store.StatusEscalated, store.StageEscalated, "conflict repair escalated to a human")
	case action.stop && action.outcome == monitorClosed:
		tr.finish(store.StatusFailed, store.StageFailed, "PR closed without merge during conflict repair")
	case action.stop && action.outcome == monitorCanceled,
		canceled && !action.stop && action.head == "":
		tr.finish(store.StatusInterrupted, "", "stopped by shutdown")
	default:
		tr.finish(store.StatusSucceeded, store.StageCompleted, "conflict repair finished")
	}
}

// finishArchive records the terminal state of an archive run.
func (tr *runTrace) finishArchive(outcome PROutcome, err error) {
	switch {
	case err == nil && outcome == PRMerged:
		tr.finish(store.StatusSucceeded, store.StageCompleted, "archive PR merged")
	case errors.Is(err, context.Canceled), outcome == PRCanceled:
		tr.finish(store.StatusInterrupted, "", "stopped by shutdown")
	case err != nil:
		tr.finish(store.StatusFailed, store.StageFailed, "archive failed")
	default:
		tr.finish(store.StatusFailed, store.StageFailed, "archive PR "+string(outcome))
	}
}

// outcomeStatus classifies the error of a harness invocation.
func outcomeStatus(err error) string {
	if _, quota := runner.AsQuotaError(err); quota {
		return stepStatusQuota
	}
	if errors.Is(err, context.Canceled) {
		return stepStatusCanceled
	}
	return stepStatusError
}

// tracedCoderRun runs c and records the invocation as a step of the run in
// ctx. Without a run it only calls c. Progress of a *runner.SubprocessCoder
// is forwarded to the run without touching the caller's coder.
func tracedCoderRun(ctx context.Context, c runner.Coder, role, provider, prompt, dir string) (*runner.CoderResult, error) {
	tr := traceFrom(ctx)
	if tr == nil {
		return c.Run(ctx, prompt, dir)
	}
	model := ""
	if sc, ok := c.(*runner.SubprocessCoder); ok {
		model = sc.Model
		cc := *sc
		cc.OnProgress = func(p runner.Progress) { tr.progress(p.Label, p.Turn) }
		c = &cc
	}
	sr := tr.startStep(stepKindForRole(role, tr.blueprint), provider, model, roundFrom(ctx))
	resp, err := c.Run(ctx, prompt, dir)
	out := stepOutcome{status: outcomeStatus(err)}
	if err == nil && resp != nil {
		out = stepOutcome{status: resp.Status, summary: resp.Summary, logFile: resp.LogFile, metrics: resp.Metrics}
	} else if resp != nil {
		out.logFile, out.metrics = resp.LogFile, resp.Metrics
	}
	tr.finishStep(sr, out)
	return resp, err
}

// tracedReviewerRun is tracedCoderRun for reviewers.
func tracedReviewerRun(ctx context.Context, r runner.Reviewer, provider, prompt, dir string) (*runner.ReviewResult, error) {
	tr := traceFrom(ctx)
	if tr == nil {
		return r.Review(ctx, prompt, dir)
	}
	model := ""
	if sr, ok := r.(*runner.SubprocessReviewer); ok {
		model = sr.Model
		rc := *sr
		rc.OnProgress = func(p runner.Progress) { tr.progress(p.Label, p.Turn) }
		r = &rc
	}
	step := tr.startStep(stepReview, provider, model, roundFrom(ctx))
	resp, err := r.Review(ctx, prompt, dir)
	out := stepOutcome{status: outcomeStatus(err)}
	if err == nil && resp != nil {
		out = stepOutcome{status: resp.Verdict, summary: resp.Summary, logFile: resp.LogFile, metrics: resp.Metrics}
	} else if resp != nil {
		out.logFile, out.metrics = resp.LogFile, resp.Metrics
	}
	tr.finishStep(step, out)
	return resp, err
}

// reviewACP admits one prepared attempt under the shared provider gate. The
// review loop owns waiting and retrying the round; skipped calls have no step.
func (p preparedReview) reviewACP(ctx context.Context, g *providerGate, runtimeRoot string, scope store.AttemptScope, agent config.AgentConfig, sandbox acp.Sandbox) (*runner.ReviewResult, error) {
	const provider = runner.ProviderAntigravity
	i := p.inventory
	if i == nil {
		return nil, errors.New("missing ACP inventory")
	}
	var result *runner.ReviewResult
	err := g.invoke(ctx, provider, roleReview, func(ctx context.Context) error {
		paths := make(map[string]bool, len(i.required))
		for read := range i.required {
			paths[read.Path] = true
		}
		a := acp.Attempt{Dir: i.dir, Head: i.head, MergeBase: i.mergeBase, Assignment: p.prompt, Paths: paths,
			Binary: agent.Binary, Model: strings.TrimSpace(agent.Model), Effort: strings.TrimSpace(agent.Effort), SkillDigest: fmt.Sprintf("%x", sha256.Sum256([]byte(acpInstructions)))}
		tr := traceFrom(ctx)
		step := tr.startStep(stepReview, provider, "", scope.Round)
		var report acp.Report
		var err error
		result, report, err = acp.ReviewMeasured(ctx, runtimeRoot, scope, a, sandbox, i)
		out := stepOutcome{status: outcomeStatus(err), acp: &report.Attempt, metrics: report.Metrics}
		if result != nil {
			out.status = result.Verdict
		}
		if step != nil {
			step.model = report.Model
		}
		tr.finishStep(step, out)
		return err
	})
	return result, err
}

// truncateText cuts s to at most n bytes at a UTF-8 boundary.
func truncateText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	s = s[:n]
	for len(s) > 0 {
		r, size := utf8.DecodeLastRuneInString(s)
		if r != utf8.RuneError || size > 1 {
			break
		}
		s = s[:len(s)-1]
	}
	return s
}

// describePause formats a pause note for progress, for example while a
// worker waits for a provider quota reset.
func describePause(provider string) string {
	return fmt.Sprintf("waiting for %s quota reset", provider)
}
