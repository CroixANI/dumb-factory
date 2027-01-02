package delivery

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"dumb-factory/internal/config"
	"dumb-factory/internal/github"
	"dumb-factory/internal/launch"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/runner/acp"
	"dumb-factory/internal/runner/codex"
	"dumb-factory/internal/shutdown"
	"dumb-factory/internal/store"
)

const (
	stageIDImplementation = "implementation"
	stageIDReview         = "review"
	stageIDFix            = "fix"
	stageIDConflictRepair = store.StageIDConflictRepair
	stageIDCheckRepair    = store.StageIDCheckRepair
	stageIDArchive        = "archive"
	stageIDMergeWait      = store.StageIDMergeWait
)

const (
	workerCoder    = "coder"
	workerReviewer = "reviewer"
	workerHost     = store.WorkerHost
)

const (
	stepStatusError    = store.StepStatusError
	stepStatusQuota    = store.StepStatusQuota
	stepStatusCanceled = store.StepStatusCanceled
)

const maxStepSummaryBytes = 512

const transportAppServer = "app-server"

type stepKind struct {
	stage   store.Stage
	stageID string
	role    string
	worker  string
}

var (
	stepImplement   = stepKind{store.StageCoding, stageIDImplementation, "coding", workerCoder}
	stepReview      = stepKind{store.StageReviewing, stageIDReview, "reviewing", workerReviewer}
	stepFix         = stepKind{store.StageFixing, stageIDFix, "fixing", workerCoder}
	stepConflict    = stepKind{store.StageFixing, stageIDConflictRepair, "fixing", workerCoder}
	stepCheckRepair = stepKind{store.StageFixing, stageIDCheckRepair, "fixing", workerCoder}
	stepArchive     = stepKind{store.StageArchiving, stageIDArchive, "archiving", workerCoder}
)

func stepKindForRole(role, blueprint string) stepKind {
	switch role {
	case roleFix:
		return stepFix
	case roleCheckRepair:
		return stepCheckRepair
	case roleConflict:
		k := stepConflict
		if blueprint == store.BlueprintArchive {
			k.stage = store.StageArchiving
		}
		return k
	case roleArchive, roleFeatureArchive:
		return stepArchive
	case roleReview:
		return stepReview
	}
	return stepImplement
}

type PauseImpact struct {
	Slots []int
	Runs  []string
}

type Telemetry struct {
	w       *store.Writer
	logger  *slog.Logger
	onPause func(ev runner.PauseEvent, impact PauseImpact)

	mu     sync.Mutex
	active map[*runTrace]struct{}
}

func NewTelemetry(w *store.Writer, logger *slog.Logger, onPause func(ev runner.PauseEvent, impact PauseImpact)) *Telemetry {
	if w == nil {
		return nil
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &Telemetry{w: w, logger: logger, onPause: onPause, active: map[*runTrace]struct{}{}}
}

func (t *Telemetry) begin(blueprint string, r store.RunSummary) *runTrace {
	if t == nil {
		return nil
	}
	r.BlueprintID = blueprint
	r.Phases = &store.RunPhases{}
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

func (t *Telemetry) MilestoneStalled(ms github.MilestoneInfo, at time.Time) {
	if t != nil {
		t.w.RecordMilestoneStall(ms.Number, ms.Title, at)
	}
}

func (t *Telemetry) MilestoneClosed(number int) {
	if t != nil {
		t.w.ClearMilestoneStall(number)
	}
}

func (t *Telemetry) beginIssue(slot int, issue *github.Issue) *runTrace {
	if t == nil || issue == nil {
		return nil
	}
	tr := t.begin(store.BlueprintIssue, store.RunSummary{
		Kind:        store.KindIssue,
		IssueNumber: issue.Number,
		IssueTitle:  issue.Title,
		Milestone:   issue.MilestoneTitle(),
		Slot:        slot,
	})
	if tr != nil {
		tr.mu.Lock()
		tr.milestoneLocked(tr.sum.StartedAt, store.MilestoneClaimed, "", "")
		tr.mu.Unlock()
	}
	return tr
}

func (t *Telemetry) beginArchive(ms github.MilestoneInfo, changes []string) *runTrace {
	return t.begin(store.BlueprintArchive, store.RunSummary{
		Kind:            store.KindArchive,
		ArchiveChange:   strings.Join(changes, ","),
		ArchiveChanges:  slices.Clone(changes),
		Milestone:       ms.Title,
		MilestoneNumber: ms.Number,
	})
}

type ArchiveTrace struct{ tr *runTrace }

func (t *Telemetry) BeginArchive(ms github.MilestoneInfo, changes []string) *ArchiveTrace {
	tr := t.beginArchive(ms, changes)
	if tr == nil {
		return nil
	}
	return &ArchiveTrace{tr: tr}
}

func (a *ArchiveTrace) Context(ctx context.Context) context.Context {
	if a == nil {
		return ctx
	}
	return withTrace(ctx, a.tr)
}

func (a *ArchiveTrace) Published(pr github.ArchivePR) {
	if a == nil {
		return
	}
	a.tr.publishedArchive(pr)
}

func (a *ArchiveTrace) WaitMerge() func(outcome PROutcome) {
	if a == nil {
		return func(PROutcome) {}
	}
	end := a.tr.waitMerge()
	return func(outcome PROutcome) { end(string(outcome)) }
}

func (a *ArchiveTrace) Finish(outcome PROutcome, err error) {
	if a == nil {
		return
	}
	a.tr.finishArchive(outcome, err)
}

func (a *ArchiveTrace) ConfirmNoWork() {
	if a == nil {
		return
	}
	a.tr.confirmNoWork()
}

func publishedRun(snap github.PRSnapshot, issue int) (string, store.RunSummary) {
	r := store.RunSummary{PRURL: snap.URL, Branch: snap.HeadRefName}
	if isArchiveBranch(snap.HeadRefName) {
		r.Kind = store.KindArchive
		return store.BlueprintArchive, r
	}
	if issue == 0 {
		issue = issueFromBranch(snap.HeadRefName)
	}
	r.Kind, r.IssueNumber = store.KindIssue, issue
	return store.BlueprintIssue, r
}

func (t *Telemetry) beginUpdate(snap github.PRSnapshot, issue int) *runTrace {
	if t == nil {
		return nil
	}
	blueprint, r := publishedRun(snap, issue)
	r.Stage, r.StartedAt = store.StageWaitingMerge, t.w.Now()
	r.SlotTransitions = []store.SlotTransition{{Time: r.StartedAt}}
	return t.begin(blueprint, r)
}

func (t *Telemetry) beginRepair(snap github.PRSnapshot) *runTrace {
	if t == nil {
		return nil
	}
	tr := t.begin(publishedRun(snap, 0))
	if tr != nil {
		tr.mu.Lock()
		if snap.DraftKnown && !snap.IsDraft && strings.EqualFold(snap.State, "OPEN") && !snap.IsMerged() {
			tr.phaseLocked(tr.sum.StartedAt, store.ReadyObserved, snap.HeadSHA)
		}
		tr.milestoneLocked(tr.sum.StartedAt, store.MilestoneRepairStarted, snap.URL, snap.HeadSHA)
		tr.mu.Unlock()
	}
	return tr
}

func (t *Telemetry) observePause(ev runner.PauseEvent) {
	if t == nil {
		return
	}
	impact := t.affectedBy(ev.Provider)
	if t.onPause != nil {
		t.onPause(ev, impact)
	}
	pe := store.ProviderEvent{
		Time:     ev.Time,
		Kind:     ev.Kind,
		Provider: ev.Provider,
		Role:     ev.Role,
		Reason:   ev.Reason,
		Slots:    impact.Slots,
		Runs:     impact.Runs,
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

func (t *Telemetry) recordLimits(r runner.LimitReading) {
	windows := make([]store.LimitWindow, 0, len(r.Windows))
	for _, w := range r.Windows {
		kind := ""
		switch w.Length {
		case runner.LimitLength5h:
			kind = store.LimitWindow5h
		case runner.LimitLengthWeekly:
			kind = store.LimitWindowWeekly
		default:
			continue
		}
		windows = append(windows, store.LimitWindow{
			Kind: kind, UsedPercent: w.UsedPercent, DurationSeconds: int64(w.Length / time.Second), ResetsAt: w.ResetsAt,
		})
	}
	if !t.w.RecordLimits(r.Provider, r.ObservedAt, []store.ProviderLimits{{Source: r.Source, Windows: windows}}) {
		t.logger.Debug("telemetry: limit reading dropped", "provider", r.Provider)
	}
}

func (t *Telemetry) affectedBy(provider string) PauseImpact {
	t.mu.Lock()
	traces := make([]*runTrace, 0, len(t.active))
	for tr := range t.active {
		traces = append(traces, tr)
	}
	t.mu.Unlock()
	var impact PauseImpact
	for _, tr := range traces {
		slot, runID, ok := tr.workUsing(provider)
		if !ok {
			continue
		}
		if !slices.Contains(impact.Slots, slot) {
			impact.Slots = append(impact.Slots, slot)
		}
		if runID != "" && !slices.Contains(impact.Runs, runID) {
			impact.Runs = append(impact.Runs, runID)
		}
	}
	slices.Sort(impact.Slots)
	slices.Sort(impact.Runs)
	return impact
}

func (t *Telemetry) forget(tr *runTrace) {
	t.mu.Lock()
	delete(t.active, tr)
	t.mu.Unlock()
}

type runTrace struct {
	t         *Telemetry
	blueprint string

	mu             sync.Mutex
	sum            store.RunSummary
	provider       string
	pendingWait    time.Duration
	finished       bool
	mergeWait      *mergeWaitInterval
	active         *stepRun
	resumeReported bool
	merge          *store.DeliveryEvidence
}

type traceKey struct{}
type roundKey struct{}

func withTrace(ctx context.Context, tr *runTrace) context.Context {
	if tr == nil {
		return ctx
	}
	return context.WithValue(ctx, traceKey{}, tr)
}

func traceFrom(ctx context.Context) *runTrace {
	tr, _ := ctx.Value(traceKey{}).(*runTrace)
	return tr
}

func withRound(ctx context.Context, round int) context.Context {
	return context.WithValue(ctx, roundKey{}, round)
}

func roundFrom(ctx context.Context) int {
	n, _ := ctx.Value(roundKey{}).(int)
	return n
}

func (tr *runTrace) send(ev *store.Event) {
	if !tr.t.w.Update(tr.sum, ev) {
		tr.t.logger.Debug("telemetry: update dropped", "run_id", tr.sum.RunID)
	}
}

func (tr *runTrace) workUsing(provider string) (int, string, bool) {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if tr.finished || tr.sum.CurrentSlot() <= 0 || tr.provider == "" || tr.provider != provider {
		return 0, "", false
	}
	return tr.sum.CurrentSlot(), tr.sum.RunID, true
}

func (tr *runTrace) transitionLocked(at time.Time, t store.StageTransition) {
	t.Time = at
	tr.sum.RecordTransition(t)
}

func (tr *runTrace) setStage(s store.Stage, ev store.Event, reason string) {
	if tr.sum.Stage == s && ev.StageID == "" {
		return
	}
	tr.sum.Stage = s
	tr.transitionLocked(tr.t.w.Now(), store.StageTransition{Stage: s, StageID: ev.StageID, Attempt: ev.Attempt, Reason: reason})
	ev.Type = store.EventStage
	ev.Stage = s
	ev.Status = store.StatusRunning
	ev.BlueprintID = tr.blueprint
	tr.send(&ev)
}

func (tr *runTrace) stage(s store.Stage) {
	if tr == nil {
		return
	}
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if tr.finished {
		return
	}
	tr.setStage(s, store.Event{}, "")
}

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

func (tr *runTrace) publishedArchive(pr github.ArchivePR) {
	if tr == nil {
		return
	}
	tr.mu.Lock()
	if !tr.finished && tr.sum.MilestoneNumber <= 0 && pr.MilestoneNumber > 0 {
		tr.sum.MilestoneNumber = pr.MilestoneNumber
	}
	tr.mu.Unlock()
	tr.published(pr.URL, pr.Branch)
	tr.milestone(store.MilestonePublished, pr.URL, pr.HeadSHA)
	tr.milestone(store.MilestoneReady, pr.URL, pr.HeadSHA)
}

func (tr *runTrace) milestone(kind, prURL, head string) {
	tr.phaseMilestone(kind, prURL, head, "")
}

func (tr *runTrace) phaseMilestone(kind, prURL, head, phase string) {
	if tr == nil {
		return
	}
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if !tr.finished {
		now := tr.t.w.Now()
		if phase != "" {
			tr.phaseLocked(now, phase, head)
		}
		tr.milestoneLocked(now, kind, prURL, head)
	}
}

func (tr *runTrace) milestoneLocked(at time.Time, kind, prURL, head string) {
	m, ok := tr.sum.RecordMilestone(store.DeliveryMilestone{Kind: kind, Time: at, PRURL: prURL, HeadSHA: head})
	if !ok {
		return
	}
	tr.send(&store.Event{Time: m.Time, Type: store.EventMilestone, Stage: tr.sum.Stage, Status: tr.sum.Status, BlueprintID: tr.blueprint, Milestone: &m})
}

func (tr *runTrace) deliveryOutcomeLocked(at time.Time, outcome string) {
	switch outcome {
	case string(PRMerged):
		tr.milestoneLocked(at, store.MilestoneMerged, "", "")
	case string(PRClosed):
		tr.milestoneLocked(at, store.MilestoneClosed, "", "")
	}
}

func (tr *runTrace) deliveryOutcome(outcome string) {
	if tr == nil {
		return
	}
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if !tr.finished {
		tr.deliveryOutcomeLocked(tr.t.w.Now(), outcome)
	}
}

func (tr *runTrace) archiveChanges(changes []string) {
	if tr == nil || len(changes) == 0 {
		return
	}
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if tr.finished {
		return
	}
	tr.sum.ArchiveChange = strings.Join(changes, ",")
	tr.sum.ArchiveChanges = slices.Clone(changes)
	tr.send(nil)
}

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

func (tr *runTrace) stepProgress(sr *stepRun, note string, turn int) {
	if tr == nil || sr == nil {
		return
	}
	tr.mu.Lock()
	id, current := tr.sum.RunID, !tr.finished && !sr.finished && tr.active == sr
	tr.mu.Unlock()
	if current {
		tr.t.w.StepProgress(id, sr.kind.stageID, sr.attempt, note, turn)
	}
}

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

func (tr *runTrace) noteWait(d time.Duration) {
	if tr == nil || d <= 0 {
		return
	}
	tr.mu.Lock()
	tr.pendingWait += d
	tr.mu.Unlock()
}

type stepRun struct {
	slot     int
	finished bool
	kind     stepKind
	provider string
	model    string
	settings *store.AgentSettings
	round    int
	attempt  int
	wait     time.Duration
	started  time.Time
	observed stepOutcome
}

func (tr *runTrace) startStep(kind stepKind, provider, model string, round int, settings *store.AgentSettings) *stepRun {
	if tr == nil {
		return nil
	}
	return tr.startStepAt(tr.t.w.Now(), kind, provider, model, round, settings)
}

func (tr *runTrace) startStepAtLaunch(ctx context.Context, kind stepKind, provider, model string, round int, settings *store.AgentSettings) (context.Context, func(error) *stepRun) {
	if tr == nil {
		return ctx, func(error) *stepRun { return nil }
	}
	prepared := tr.t.w.Now()
	var begun atomic.Bool
	begin := sync.OnceValue(func() *stepRun {
		begun.Store(true)
		return tr.startStepAt(prepared, kind, provider, model, round, settings)
	})
	ctx = launch.Guard(ctx, func(start func() error) error {
		begin()
		return start()
	})
	return ctx, func(err error) *stepRun {
		if refusedBeforeCall(err) {
			if begun.Load() {
				tr.discardStep(begin())
			}
			return nil
		}
		return begin()
	}
}

func (tr *runTrace) discardStep(sr *stepRun) {
	if sr == nil {
		return
	}
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if tr.finished || sr.finished {
		return
	}
	sr.finished = true
	tr.pendingWait += sr.wait
	if tr.active == sr {
		tr.active, tr.sum.ActiveStep = nil, nil
	}
	tr.send(nil)
}

func (tr *runTrace) startStepAt(started time.Time, kind stepKind, provider, model string, round int, settings *store.AgentSettings) *stepRun {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if tr.finished {
		return nil
	}
	sr := &stepRun{
		slot:     tr.sum.CurrentSlot(),
		kind:     kind,
		provider: provider,
		model:    model,
		settings: settings,
		round:    round,
		attempt:  tr.sum.NextAttempt(kind.stageID),
		wait:     tr.pendingWait,
		started:  started,
	}
	tr.pendingWait = 0
	tr.provider = provider
	active := sr.activeStep(tr.blueprint)
	tr.active, tr.sum.ActiveStep = sr, &active
	tr.setStage(kind.stage, store.Event{StageID: kind.stageID, WorkerID: kind.worker, Attempt: sr.attempt}, stepReason(kind, round))
	return sr
}

func stepReason(kind stepKind, round int) string {
	switch {
	case kind.stageID == stageIDConflictRepair:
		return store.RetryCauseConflict
	case kind.stageID == stageIDFix && round > 0:
		return store.RetryCauseReviewFeedback
	}
	return ""
}

func (sr *stepRun) activeStep(blueprint string) store.Step {
	started := sr.started
	return store.Step{
		Slot:        sr.slot,
		BlueprintID: blueprint,
		StageID:     sr.kind.stageID,
		WorkerID:    sr.kind.worker,
		Attempt:     sr.attempt,
		Role:        sr.kind.role,
		Provider:    sr.provider,
		Model:       sr.model,
		Settings:    sr.settings.Clone(),
		Round:       sr.round,
		StartedAt:   &started,
		WaitMS:      sr.wait.Milliseconds(),
		Status:      store.StepStatusRunning,
	}
}

type stepOutcome struct {
	status  string
	summary string
	logFile string
	metrics runner.Metrics
	acp     *store.ACPAttempt
	codex   *store.CodexAttempt
}

func (sr *stepRun) completedStep(blueprint string, end time.Time, out stepOutcome) store.Step {
	step := sr.activeStep(blueprint)
	finished := end
	step.FinishedAt = &finished
	step.DurationMS = max(end.Sub(sr.started).Milliseconds(), 0)
	step.Status = out.status
	step.LogFile = out.logFile
	step.Summary = truncateText(out.summary, maxStepSummaryBytes)
	out.measure(&step)
	return step
}

func (out stepOutcome) measure(step *store.Step) {
	step.NumTurns = out.metrics.NumTurns
	step.InputTokens = out.metrics.InputTokens
	step.OutputTokens = out.metrics.OutputTokens
	step.CostUSD = out.metrics.CostUSD
	step.CacheReadTokens = out.metrics.CacheReadTokens
	step.CacheWriteTokens = out.metrics.CacheWriteTokens
	step.ReasoningTokens = out.metrics.ReasoningTokens
	if out.metrics.CommandTime != nil {
		commandTime := *out.metrics.CommandTime
		step.CommandTime = &commandTime
	}
	if out.acp != nil {
		step.Transport = "acp"
		step.ACP = out.acp
	}
	if out.codex != nil {
		step.Transport = transportAppServer
		step.Codex = out.codex.Clone()
	}
}

func (tr *runTrace) finishStep(sr *stepRun, out stepOutcome) {
	if tr == nil || sr == nil {
		return
	}
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if tr.finished || sr.finished {
		return
	}
	tr.completeStepLocked(sr, tr.t.w.Now(), out)
}

func (tr *runTrace) completeStepLocked(sr *stepRun, end time.Time, out stepOutcome) {
	sr.finished = true
	if tr.active == sr {
		tr.active, tr.sum.ActiveStep = nil, nil
	}
	tr.appendStepLocked(sr.completedStep(tr.blueprint, end, out))
}

func (tr *runTrace) stepModel(sr *stepRun, model string) {
	if tr == nil || sr == nil {
		return
	}
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if sr.finished {
		return
	}
	sr.model = model
	if tr.active == sr && tr.sum.ActiveStep != nil {
		tr.sum.ActiveStep.Model = model
	}
}

func (tr *runTrace) observeStep(sr *stepRun, model string, observed stepOutcome) {
	if tr == nil || sr == nil {
		return
	}
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if tr.finished || sr.finished {
		return
	}
	if model != "" {
		sr.model = model
	}
	sr.observed = observed
	if tr.active == sr {
		active := sr.activeStep(tr.blueprint)
		observed.measure(&active)
		tr.sum.ActiveStep = &active
		tr.send(nil)
	}
}

func (tr *runTrace) interruptActiveLocked(end time.Time) {
	if sr := tr.active; sr != nil && !sr.finished {
		out := sr.observed
		out.status = store.StepStatusInterrupted
		tr.completeStepLocked(sr, end, out)
	}
}

func (tr *runTrace) appendStepLocked(step store.Step) {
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

func (tr *runTrace) finish(status store.Status, stage store.Stage, summary string) {
	if tr == nil {
		return
	}
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if !tr.finished {
		tr.finishLocked(status, stage, summary, store.Event{Type: store.EventStage})
	}
}

const stoppedSummary = "stopped by shutdown"

func (tr *runTrace) finishStopped() {
	if tr == nil {
		return
	}
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if !tr.finished {
		tr.finishStoppedLocked(stoppedSummary, store.Event{Type: store.EventStage})
	}
}

func (tr *runTrace) finishStoppedLocked(summary string, ev store.Event) {
	tr.sum.FailureCause, tr.sum.FailureStage = store.ShutdownAttribution(&tr.sum)
	tr.finishLocked(store.StatusInterrupted, "", summary, ev)
}

func (tr *runTrace) finishLocked(status store.Status, stage store.Stage, summary string, ev store.Event) {
	now := tr.t.w.Now()
	tr.interruptActiveLocked(now)
	tr.endMergeWaitLocked(now, string(status))
	if tr.sum.FailureCause == "" {
		tr.sum.FailureCause, tr.sum.FailureStage = store.FailureAttribution(&tr.sum, status)
	}
	tr.finished = true
	tr.sum.Status = status
	if stage != "" {
		tr.sum.Stage = stage
	}
	tr.sum.Summary = truncateText(summary, maxStepSummaryBytes)
	tr.sum.FinishedAt = &now
	tr.sum.DurationMS = max(now.Sub(tr.sum.StartedAt).Milliseconds(), 0)
	tr.sum.ProgressNote = ""
	tr.sum.CurrentTurn = 0
	tr.transitionLocked(now, store.StageTransition{Stage: tr.sum.Stage, Outcome: status, Reason: tr.sum.FailureCause})
	ev.Stage, ev.Status, ev.BlueprintID, ev.Note = tr.sum.Stage, status, tr.blueprint, tr.sum.Summary
	tr.send(&ev)
	tr.t.forget(tr)
}

func (tr *runTrace) observeMerge(snap github.PRSnapshot) {
	if tr == nil || !snap.IsMerged() {
		return
	}
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if tr.finished || tr.sum.PRURL != "" && !store.SamePR(tr.sum.PRURL, snap.URL) {
		return
	}
	evidence := store.DeliveryEvidence{Kind: store.DeliveryMerged, At: snap.MergedAt.UTC(), PRURL: snap.URL, HeadSHA: snap.HeadSHA}
	if tr.merge != nil && store.SamePR(tr.merge.PRURL, snap.URL) {
		if evidence.HeadSHA == "" {
			evidence.HeadSHA = tr.merge.HeadSHA
		}
		if evidence.At.IsZero() {
			evidence.At = tr.merge.At
		}
	}
	if evidence.At.IsZero() {
		evidence.At = tr.t.w.Now()
	}
	tr.merge = &evidence
}

func (tr *runTrace) observeCI(snap github.PRSnapshot, status github.CIStatus) {
	if tr == nil || status.Conclusion == "" {
		return
	}
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if tr.finished || tr.sum.PRURL != "" && !store.SamePR(tr.sum.PRURL, snap.URL) {
		return
	}
	o := store.CIObservation{Time: tr.t.w.Now(), PRURL: snap.URL, PR: snap.Number, HeadSHA: snap.HeadSHA, Conclusion: status.Conclusion}
	if f := status.Failed; f != nil {
		o.RunID, o.RunAttempt = f.RunID, f.Attempt
	}
	got, ok := tr.sum.RecordCIObservation(o)
	if !ok {
		return
	}
	tr.send(&store.Event{Time: got.Time, Type: store.EventCI, Stage: tr.sum.Stage, Status: tr.sum.Status, BlueprintID: tr.blueprint, CI: &got})
}

func observeFailedCI(ctx context.Context, client *github.Client, repo string, s github.PRSnapshot) (*github.CIFailure, error) {
	status, err := client.CIStatus(ctx, repo, s)
	if err != nil {
		return nil, err
	}
	traceFrom(ctx).observeCI(s, status)
	if status.Failed == nil {
		return nil, nil
	}
	return client.DiagnoseCI(ctx, repo, *status.Failed)
}

func (tr *runTrace) finishMerged(summary string) {
	if tr == nil {
		return
	}
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if tr.finished {
		return
	}
	evidence := store.DeliveryEvidence{Kind: store.DeliveryMerged, At: tr.t.w.Now(), PRURL: tr.sum.PRURL}
	if tr.merge != nil && (tr.sum.PRURL == "" || store.SamePR(tr.sum.PRURL, tr.merge.PRURL)) {
		evidence = *tr.merge
	}
	tr.sum.Delivery = &evidence
	tr.finishLocked(store.StatusSucceeded, store.StageCompleted, summary, store.Event{Type: store.EventStage})
}

func (tr *runTrace) confirmNoWork() {
	if tr == nil {
		return
	}
	tr.mu.Lock()
	id := tr.sum.RunID
	tr.mu.Unlock()
	if !tr.t.w.RecordDelivery(id, store.DeliveryEvidence{Kind: store.DeliveryNoWork, At: tr.t.w.Now()}) {
		tr.t.logger.Warn("telemetry: dropped archive no-work evidence", "run_id", id)
	}
}

func (tr *runTrace) finishIssue(res Result) {
	switch res {
	case ResultMerged:
		tr.deliveryOutcome(string(PRMerged))
		tr.finishMerged(store.SummaryMerged)
	case ResultHandoff:
		tr.finish(store.StatusEscalated, store.StageEscalated, "handed off to a human after review")
	case ResultEscalated:
		tr.finish(store.StatusEscalated, store.StageEscalated, "escalated to a human")
	case ResultCanceled:
		tr.finishStopped()
	default:
		tr.finish(store.StatusFailed, store.StageFailed, "failed")
	}
}

func (tr *runTrace) finishRepair(canceled bool, action conflictAction, err error) {
	if err == nil && action.stop {
		tr.deliveryOutcome(action.outcome.String())
	}
	switch {
	case errors.Is(err, context.Canceled):
		tr.finishStopped()
	case err != nil:
		tr.finish(store.StatusFailed, store.StageFailed, "conflict repair did not run")
	case action.stop && (action.outcome == monitorEscalated || action.outcome == monitorHandoff):
		tr.finish(store.StatusEscalated, store.StageEscalated, "conflict repair escalated to a human")
	case action.stop && action.outcome == monitorMerged:
		tr.finishMerged(store.SummaryMerged)
	case action.stop && action.outcome == monitorClosed:
		tr.finish(store.StatusFailed, store.StageFailed, "PR closed without merge during conflict repair")
	case action.stop && action.outcome == monitorCanceled,
		canceled && !action.stop && action.head == "":
		tr.finishStopped()
	default:
		tr.finish(store.StatusSucceeded, store.StageCompleted, store.SummaryConflictRepaired)
	}
}

func (tr *runTrace) finishArchive(outcome PROutcome, err error) {
	if err == nil {
		tr.deliveryOutcome(string(outcome))
	}
	switch {
	case err == nil && outcome == PRMerged:
		tr.finishMerged(store.SummaryArchiveMerged)
	case errors.Is(err, context.Canceled), outcome == PRCanceled:
		tr.finishStopped()
	case err != nil:
		tr.finish(store.StatusFailed, store.StageFailed, "archive failed")
	default:
		tr.finish(store.StatusFailed, store.StageFailed, "archive PR "+string(outcome))
	}
}

func outcomeStatus(err error) string {
	if _, quota := runner.AsQuotaError(err); quota {
		return stepStatusQuota
	}
	if errors.Is(err, context.Canceled) {
		return stepStatusCanceled
	}
	return stepStatusError
}

func tracedCoderRun(ctx context.Context, c runner.Coder, role, provider, prompt, dir string) (*runner.CoderResult, error) {
	if err := shutdown.Admit(ctx); err != nil {
		return nil, err
	}
	sc, subprocess := c.(*runner.SubprocessCoder)
	if turn := agentTurnFrom(ctx); subprocess && turn != nil {
		sc = sc.WithAgent(turn.agent)
		c = sc
	}
	tr := traceFrom(ctx)
	if tr == nil {
		return c.Run(ctx, prompt, dir)
	}
	kind, round := stepKindForRole(role, tr.blueprint), roundFrom(ctx)
	var step func(error) *stepRun
	if subprocess {
		ctx, step = tr.startStepAtLaunch(ctx, kind, provider, sc.Model, round, &store.AgentSettings{Model: sc.Model, Effort: sc.Effort})
		cc := *sc
		cc.OnProgress = func(p runner.Progress) { tr.stepProgress(step(nil), p.Label, p.Turn) }
		cc.OnLimits = tr.t.recordLimits
		c = &cc
	} else {
		started := tr.startStep(kind, provider, "", round, nil)
		step = func(error) *stepRun { return started }
	}
	resp, err := c.Run(ctx, prompt, dir)
	out := stepOutcome{status: outcomeStatus(err)}
	if err == nil && resp != nil {
		out = stepOutcome{status: resp.Status, summary: resp.Summary, logFile: resp.LogFile, metrics: resp.Metrics}
	} else if resp != nil {
		out.logFile, out.metrics = resp.LogFile, resp.Metrics
	}
	tr.finishStep(step(err), out)
	return resp, err
}

func tracedReviewerRun(ctx context.Context, r runner.Reviewer, provider, prompt, dir string) (*runner.ReviewResult, error) {
	if err := shutdown.Admit(ctx); err != nil {
		return nil, err
	}
	tr := traceFrom(ctx)
	if tr == nil {
		return r.Review(ctx, prompt, dir)
	}
	var step func(error) *stepRun
	if sr, ok := r.(*runner.SubprocessReviewer); ok {
		ctx, step = tr.startStepAtLaunch(ctx, stepReview, provider, sr.Model, roundFrom(ctx), &store.AgentSettings{Model: sr.Model, Effort: sr.Effort})
		rc := *sr
		rc.OnProgress = func(p runner.Progress) { tr.stepProgress(step(nil), p.Label, p.Turn) }
		rc.OnLimits = tr.t.recordLimits
		r = &rc
	} else {
		started := tr.startStep(stepReview, provider, "", roundFrom(ctx), nil)
		step = func(error) *stepRun { return started }
	}
	resp, err := r.Review(ctx, prompt, dir)
	out := stepOutcome{status: outcomeStatus(err)}
	if err == nil && resp != nil {
		out = stepOutcome{status: resp.Verdict, summary: resp.Summary, logFile: resp.LogFile, metrics: resp.Metrics}
	} else if resp != nil {
		out.logFile, out.metrics = resp.LogFile, resp.Metrics
	}
	tr.finishStep(step(err), out)
	return resp, err
}

func (p preparedReview) reviewACP(ctx context.Context, g *providerGate, runtimeRoot string, scope store.AttemptScope, agent config.AgentConfig, launch acp.Launcher) (*runner.ReviewResult, error) {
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
		ctx, step := tr.startStepAtLaunch(ctx, stepReview, provider, "", scope.Round, &store.AgentSettings{Model: a.Model, Effort: a.Effort})
		var report acp.Report
		var err error
		result, report, err = acp.ReviewMeasured(ctx, runtimeRoot, scope, a, launch, i)
		out := stepOutcome{status: outcomeStatus(err), acp: &report.Attempt, metrics: report.Metrics}
		if result != nil {
			out.status = result.Verdict
		}
		started := step(err)
		tr.stepModel(started, report.Model)
		tr.finishStep(started, out)
		return err
	})
	return result, err
}

type codexRun func(context.Context, codex.Attempt, string) (codex.Turn, codex.Report, error)

func tracedCodexAttempt(ctx context.Context, kind stepKind, a codex.Attempt, prompt string, run codexRun) (codex.Turn, error) {
	tr := traceFrom(ctx)
	settings := &store.AgentSettings{Model: a.Settings.Model, Effort: a.Settings.Effort}
	ctx, step := tr.startStepAtLaunch(ctx, kind, runner.ProviderCodex, "", roundFrom(ctx), settings)
	a.OnProgress = func(p runner.Progress) { tr.stepProgress(step(nil), p.Label, p.Turn) }
	a.OnReport = func(r codex.Report) {
		tr.observeStep(step(nil), r.Model, stepOutcome{metrics: r.Metrics, codex: &r.Attempt})
	}
	turn, report, err := run(ctx, a, prompt)
	out := stepOutcome{status: outcomeStatus(err), metrics: report.Metrics, codex: &report.Attempt}
	if err == nil {
		out.status = submissionStatus(turn.Submission)
	}
	started := step(err)
	tr.stepModel(started, report.Model)
	tr.finishStep(started, out)
	return turn, err
}

func submissionStatus(s runner.Submission) string {
	switch {
	case s.Review != nil:
		return s.Review.Verdict
	case s.Coder != nil:
		return s.Coder.Status
	}
	return ""
}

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

func describePause(provider string) string {
	return fmt.Sprintf("waiting for %s quota reset", provider)
}
