package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
)

// manualTicker is a heartbeat ticker driven by the test.
type manualTicker struct{ ch chan time.Time }

func newManualTicker() *manualTicker { return &manualTicker{ch: make(chan time.Time, 8)} }

func (m *manualTicker) C() <-chan time.Time { return m.ch }
func (m *manualTicker) Stop()               {}

// teleEnv is a telemetry front end over a private state root.
type teleEnv struct {
	t      *testing.T
	root   string
	logs   *syncBuffer
	logger *slog.Logger
	ticker *manualTicker
	w      *store.Writer
	tele   *Telemetry
}

// startTeleEnv starts telemetry for o/r with slots capacity under a fresh
// state root. The returned environment closes the writer on cleanup.
func startTeleEnv(t *testing.T, slots int, now func() time.Time) *teleEnv {
	t.Helper()
	return startTeleEnvAt(t, t.TempDir(), slots, now)
}

func startTeleEnvAt(t *testing.T, root string, slots int, now func() time.Time) *teleEnv {
	t.Helper()
	if now == nil {
		now = time.Now
	}
	logs := &syncBuffer{}
	env := &teleEnv{t: t, root: root, logs: logs, logger: slog.New(slog.NewTextHandler(logs, nil)), ticker: newManualTicker()}
	st, err := store.Open(root, "o", "r")
	if err != nil {
		t.Fatal(err)
	}
	rec, err := st.Recover(now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	env.w, err = store.NewWriter(st, rec, store.WriterOptions{
		Repository: "o/r",
		Slots:      slots,
		Now:        now,
		NewTicker:  func(time.Duration) store.Ticker { return env.ticker },
		Warn:       func(err error) { env.logger.Warn("telemetry", "err", err) },
	})
	if err != nil {
		t.Fatal(err)
	}
	env.tele = NewTelemetry(env.w, env.logger, nil)
	t.Cleanup(func() { env.close(5 * time.Second) })
	return env
}

// close drains pending updates and publishes the stopped snapshot, as the
// process does when it shuts the writer down. It is safe to call twice.
func (e *teleEnv) close(timeout time.Duration) {
	e.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	if err := e.w.Close(ctx); err != nil {
		e.t.Errorf("telemetry did not drain: %v", err)
	}
}

func (e *teleEnv) store() *store.Store {
	e.t.Helper()
	st, err := store.Open(e.root, "o", "r")
	if err != nil {
		e.t.Fatal(err)
	}
	return st
}

// runs closes telemetry and returns every stored run, oldest first.
func (e *teleEnv) runs() []store.RunSummary {
	e.t.Helper()
	e.close(5 * time.Second)
	rec, err := e.store().Recover(time.Now())
	if err != nil {
		e.t.Fatal(err)
	}
	return rec.Runs
}

func runForIssue(t *testing.T, runs []store.RunSummary, issue int) store.RunSummary {
	t.Helper()
	for _, r := range runs {
		if r.IssueNumber == issue {
			return r
		}
	}
	t.Fatalf("no run for issue %d in %d runs", issue, len(runs))
	return store.RunSummary{}
}

func stepSummary(s store.Step) string {
	return fmt.Sprintf("%s#%d %s/%s round=%d status=%s wait=%dms", s.StageID, s.Attempt, s.WorkerID, s.Role, s.Round, s.Status, s.WaitMS)
}

// TestTelemetryTwoSlotQuotaRecordsEachInvocationOnce runs two slots against a
// fake claude CLI that hits one shared usage limit. Both runs keep their
// stage and logical round, every invocation is recorded exactly once with its
// own attempt, wait time is separate from execution time and the shared pause
// is stored as one provider history without ending any run.
func TestTelemetryTwoSlotQuotaRecordsEachInvocationOnce(t *testing.T) {
	h := newFakeHarness(t)
	env := startTeleEnv(t, 2, nil)
	start := time.Now().Truncate(time.Second)
	clock := &firingClock{now: start}
	reset := start.Add(time.Hour)
	pc := runner.NewPauseCoordinator(runner.PauseOptions{Clock: clock, Logger: discardLogger(), Observer: env.tele.observePause})
	gate := newProviderGate(pc, clock, false, "claude", discardLogger())
	h.setMode(fmt.Sprintf("barrier-limit %d", reset.Unix()))

	workDir := t.TempDir()
	newCoder := func(label string) *runner.SubprocessCoder {
		return &runner.SubprocessCoder{Provider: "claude", Binary: h.binary, Model: "m-test", RunLabel: label, SuppressStderr: true}
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var wg sync.WaitGroup
	errs := make(chan error, 2)
	wg.Add(2)
	go func() {
		defer wg.Done()
		issue := github.Issue{Number: 1}
		tr := env.tele.beginIssue(1, &issue)
		w := &issueWorker{gate: gate, poll: 5 * time.Millisecond, tele: env.tele}
		_, err := w.implement(withTrace(ctx, tr), discardLogger(), &issue, "ROLE=implementation", workDir, newCoder("issue-1"), "claude")
		tr.finishIssue(ResultMerged)
		errs <- err
	}()
	go func() {
		defer wg.Done()
		issue := github.Issue{Number: 2}
		tr := env.tele.beginIssue(2, &issue)
		ctx2 := withRound(withTrace(ctx, tr), 1)
		reviewer := gate.gateReviewer(&runner.SubprocessReviewer{Provider: "claude", Binary: h.binary, Model: "r-test", SuppressStderr: true})
		_, err := whenAvailable(ctx2, gate, func() (*runner.ReviewResult, error) {
			return reviewer.Review(ctx2, "ROLE=review", workDir)
		})
		if err == nil {
			fix := gate.gateCoder(newCoder("issue-2-fix"), roleFix)
			_, err = whenAvailable(ctx2, gate, func() (*runner.CoderResult, error) {
				return fix.Run(ctx2, "ROLE=fix", workDir)
			})
		}
		tr.finishIssue(ResultMerged)
		errs <- err
	}()

	waitFor(t, "shared pause", func() bool { return pc.Status("claude").Paused })
	waitFor(t, "both slots asleep", func() bool { return clock.timerCount() == 2 })
	// The pause event is queued after both runs begin. Wait for the writer to
	// publish it while the fake clock still holds both slots in the pause.
	var pauseSnapshot *store.Snapshot
	waitFor(t, "pause in telemetry snapshot", func() bool {
		pauseSnapshot = env.w.Snapshot()
		for _, ev := range pauseSnapshot.Providers {
			if ev.Provider == "claude" && ev.Kind == runner.PauseEventPaused {
				return true
			}
		}
		return false
	})
	if len(pauseSnapshot.Active) != 2 {
		t.Fatalf("active runs during the pause = %d, want 2 (a pause never ends a run)", len(pauseSnapshot.Active))
	}
	h.setMode("ok")
	clock.advance(reset)

	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("slots did not finish after recovery")
	}
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("slot failed after recovery: %v", err)
		}
	}

	runs := env.runs()
	if len(runs) != 2 || runs[0].RunID == runs[1].RunID {
		t.Fatalf("runs = %d, want two distinct runs", len(runs))
	}
	r1, r2 := runForIssue(t, runs, 1), runForIssue(t, runs, 2)
	for _, r := range []store.RunSummary{r1, r2} {
		if r.Status != store.StatusSucceeded || r.Stage != store.StageCompleted || r.BlueprintID != store.BlueprintIssue || r.FinishedAt == nil {
			t.Errorf("run %s = status %s stage %s blueprint %s", r.RunID, r.Status, r.Stage, r.BlueprintID)
		}
	}
	if r1.Slot != 1 || r2.Slot != 2 {
		t.Errorf("slots = %d, %d, want 1, 2", r1.Slot, r2.Slot)
	}

	// Slot 1: the implementation is retried once, with the wait before the
	// retry kept apart from execution.
	if len(r1.Steps) != 2 {
		t.Fatalf("slot 1 steps = %d, want 2", len(r1.Steps))
	}
	checkStep(t, r1.Steps[0], store.BlueprintIssue, stageIDImplementation, workerCoder, "coding", 1, 0, stepStatusQuota)
	checkStep(t, r1.Steps[1], store.BlueprintIssue, stageIDImplementation, workerCoder, "coding", 2, 0, "success")
	if r1.Steps[0].WaitMS != 0 || r1.Steps[1].WaitMS != time.Hour.Milliseconds() {
		t.Errorf("wait = %d, %d ms, want 0 and one hour", r1.Steps[0].WaitMS, r1.Steps[1].WaitMS)
	}
	if r1.Steps[1].DurationMS >= time.Hour.Milliseconds() || r1.Steps[1].Model != "m-test" || r1.Steps[1].Provider != "claude" {
		t.Errorf("retry execution = %s", stepSummary(r1.Steps[1]))
	}

	// Slot 2: the review of round 1 repeats after the pause under the same
	// round, then the fix follows.
	if len(r2.Steps) != 3 {
		t.Fatalf("slot 2 steps = %d, want 3: %v", len(r2.Steps), r2.Steps)
	}
	checkStep(t, r2.Steps[0], store.BlueprintIssue, stageIDReview, workerReviewer, "reviewing", 1, 1, stepStatusQuota)
	checkStep(t, r2.Steps[1], store.BlueprintIssue, stageIDReview, workerReviewer, "reviewing", 2, 1, runner.VerdictApprove)
	checkStep(t, r2.Steps[2], store.BlueprintIssue, stageIDFix, workerCoder, "fixing", 1, 1, "success")
	if r2.Steps[1].WaitMS != time.Hour.Milliseconds() || r2.Steps[2].WaitMS != 0 {
		t.Errorf("slot 2 waits = %d, %d ms", r2.Steps[1].WaitMS, r2.Steps[2].WaitMS)
	}

	// Events carry the same correlation identifiers as their steps.
	evs, err := env.store().ReadEvents(r2.RunID)
	if err != nil {
		t.Fatal(err)
	}
	var stepEvents int
	for _, ev := range evs.Events {
		if ev.Type != store.EventStep {
			continue
		}
		s := r2.Steps[stepEvents]
		stepEvents++
		if ev.BlueprintID != s.BlueprintID || ev.StageID != s.StageID || ev.WorkerID != s.WorkerID || ev.Attempt != s.Attempt || ev.Step == nil {
			t.Errorf("step event %+v does not match step %s", ev, stepSummary(s))
		}
	}
	if stepEvents != 3 {
		t.Errorf("step events = %d, want 3", stepEvents)
	}

	// Aggregates count each of the five invocations once; restart rebuilds
	// the same totals.
	snap := env.tele.w.Snapshot()
	if snap.Aggregates.Usage.Steps != 5 || snap.Aggregates.Runs.Succeeded != 2 {
		t.Errorf("aggregates = %d steps, %d succeeded; want 5 and 2", snap.Aggregates.Usage.Steps, snap.Aggregates.Runs.Succeeded)
	}
	if again := store.Aggregate(runs); again.Usage.Steps != 5 || again.Runs.Total != 2 {
		t.Errorf("restart aggregates = %d steps, %d runs", again.Usage.Steps, again.Runs.Total)
	}

	// The shared pause is one history naming both slots, and survives a
	// restart as history only.
	hist, skipped, err := env.store().ReadProviderEvents(0)
	if err != nil || skipped != 0 {
		t.Fatalf("provider history: %v, %d skipped", err, skipped)
	}
	var kinds []string
	for _, e := range hist {
		kinds = append(kinds, e.Kind)
	}
	if got := strings.Join(kinds, ","); got != "paused,probe,recovered" {
		t.Fatalf("provider history = %q, want paused,probe,recovered", got)
	}
	paused := hist[0]
	if paused.Provider != "claude" || fmt.Sprint(paused.Slots) != "[1 2]" || paused.NextAttempt == nil || !paused.NextAttempt.Equal(reset) {
		t.Errorf("paused event = %+v", paused)
	}
	if st, err := env.store().ReadState(); err != nil || st.Status != store.ProcessStopped || st.BusySlots != 0 {
		t.Errorf("final state = %+v, %v; want stopped with no busy slots", st, err)
	}
}

func checkStep(t *testing.T, s store.Step, blueprint, stageID, worker, role string, attempt, round int, status string) {
	t.Helper()
	if s.BlueprintID != blueprint || s.StageID != stageID || s.WorkerID != worker || s.Role != role ||
		s.Attempt != attempt || s.Round != round || s.Status != status {
		t.Errorf("step = %s (blueprint %s), want %s#%d %s/%s round=%d status=%s",
			stepSummary(s), s.BlueprintID, stageID, attempt, worker, role, round, status)
	}
	if s.StartedAt == nil || s.FinishedAt == nil || s.FinishedAt.Before(*s.StartedAt) {
		t.Errorf("step %s has no valid timestamps", stepSummary(s))
	}
}

// TestTelemetryRecoversInterruptedHistoryAndContinues starts telemetry over
// the leftovers of a crashed process: an unfinished run with a torn event, an
// unreadable summary and a stored pause. The unfinished run becomes
// interrupted without counting twice, the pause is history only, and a retry
// of the same issue is a new run.
func TestTelemetryRecoversInterruptedHistoryAndContinues(t *testing.T) {
	root := t.TempDir()
	st, err := store.Open(root, "o", "r")
	if err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour).UTC()
	crashed, err := st.StartRun(store.RunSummary{Kind: store.KindIssue, IssueNumber: 7, Slot: 1, BlueprintID: store.BlueprintIssue, Stage: store.StageCoding}, old)
	if err != nil {
		t.Fatal(err)
	}
	finished := old.Add(time.Minute)
	if _, err := st.StartRun(store.RunSummary{Kind: store.KindIssue, IssueNumber: 3, Status: store.StatusSucceeded, FinishedAt: &finished,
		Steps: []store.Step{{Role: "coding", DurationMS: 1000}}}, old); err != nil {
		t.Fatal(err)
	}
	runDir, err := st.RunDir(crashed.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(runDir, store.EventsFileName), []byte(`{"ts":"2026-12-18T02:`), store.FilePerm); err != nil {
		t.Fatal(err)
	}
	bad, err := st.NewRunID(old)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CreateRunDir(bad); err != nil {
		t.Fatal(err)
	}
	badDir, _ := st.RunDir(bad)
	if err := os.WriteFile(filepath.Join(badDir, store.SummaryFileName), []byte("{not json"), store.FilePerm); err != nil {
		t.Fatal(err)
	}
	if err := st.AppendProviderEvent(store.ProviderEvent{Time: old, Kind: runner.PauseEventPaused, Provider: "claude", Role: roleReview}); err != nil {
		t.Fatal(err)
	}

	env := startTeleEnvAt(t, root, 2, nil)
	snap := env.tele.w.Snapshot()
	if len(snap.Active) != 0 || snap.Aggregates.Runs.Interrupted != 1 || snap.Aggregates.Runs.Succeeded != 1 {
		t.Errorf("after recovery: %d active, %+v", len(snap.Active), snap.Aggregates.Runs)
	}
	if len(snap.Providers) != 1 || snap.Providers[0].Kind != runner.PauseEventPaused {
		t.Errorf("provider history = %+v, want the stored pause", snap.Providers)
	}
	var state store.FactoryState
	waitFor(t, "startup state", func() bool {
		var ok bool
		state, ok = env.tele.w.State()
		return ok
	})
	if state.BusySlots != 0 || state.Slots != 2 {
		t.Errorf("startup state = %+v; want two idle slots, no restored work", state)
	}

	// The retry of issue 7 is a new run beside the interrupted one.
	issue := github.Issue{Number: 7}
	tr := env.tele.beginIssue(1, &issue)
	tr.finishIssue(ResultMerged)
	runs := env.runs()
	var interrupted, succeeded int
	for _, r := range runs {
		if r.IssueNumber != 7 {
			continue
		}
		switch r.Status {
		case store.StatusInterrupted:
			interrupted++
		case store.StatusSucceeded:
			succeeded++
		}
	}
	if len(runs) != 3 || interrupted != 1 || succeeded != 1 {
		t.Errorf("runs = %d (interrupted %d, succeeded %d), want 3 with one retry beside one interrupted run", len(runs), interrupted, succeeded)
	}
	if agg := store.Aggregate(runs); agg.Runs.Total != 3 || agg.Usage.Steps != 1 {
		t.Errorf("rebuilt aggregates = %+v, steps %d", agg.Runs, agg.Usage.Steps)
	}
}

// TestTelemetryStorageFailuresAreNonFatal breaks storage after startup and
// checks that workers still finish, failures are warned about once and the
// in-memory snapshot stays authoritative.
func TestTelemetryStorageFailuresAreNonFatal(t *testing.T) {
	h := newFakeHarness(t)
	h.setMode("ok")
	env := startTeleEnv(t, 1, nil)
	runsDir := filepath.Join(env.store().Dir(), store.RunsDirName)
	if err := os.RemoveAll(runsDir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(runsDir, []byte("not a directory"), store.FilePerm); err != nil {
		t.Fatal(err)
	}

	issue := github.Issue{Number: 5}
	tr := env.tele.beginIssue(1, &issue)
	w := &issueWorker{gate: newProviderGate(nil, nil, true, "claude", discardLogger()), tele: env.tele}
	coder := &runner.SubprocessCoder{Provider: "claude", Binary: h.binary, SuppressStderr: true}
	resp, err := w.implement(withTrace(context.Background(), tr), discardLogger(), &issue, "ROLE=implementation", t.TempDir(), coder, "claude")
	if err != nil || resp.Status != "success" {
		t.Fatalf("worker was affected by a storage failure: %v, %+v", err, resp)
	}
	tr.finishIssue(ResultMerged)
	env.close(5 * time.Second)

	snap := env.tele.w.Snapshot()
	if snap.Health.StorageErrors == 0 || snap.Aggregates.Runs.Succeeded != 1 || snap.Aggregates.Usage.Steps != 1 {
		t.Errorf("snapshot = health %+v, runs %+v", snap.Health, snap.Aggregates.Runs)
	}
	if n := strings.Count(logText(env.logs), "telemetry storage failed, continuing without it"); n != 1 {
		t.Errorf("storage failure warned %d times, want once per streak:\n%s", n, logText(env.logs))
	}
}

// TestNilTelemetryAcceptsEveryWorkflowCall checks that the nil recorder of a
// factory without usable telemetry and the nil trace it returns accept every
// workflow call.
func TestNilTelemetryAcceptsEveryWorkflowCall(t *testing.T) {
	var tele *Telemetry
	issue := github.Issue{Number: 1}
	tr := tele.beginIssue(1, &issue)
	ctx := withTrace(context.Background(), tr)
	tr.stage(store.StageCoding)
	tr.published("https://example.test/pr/1", "feat/x")
	tr.waitMerge()("merged")
	tr.noteWait(time.Second)
	tr.progress("x", 1)
	tr.finishIssue(ResultFailed)
	tele.observePause(runner.PauseEvent{Kind: runner.PauseEventPaused, Provider: "claude"})
	at := tele.BeginArchive(github.MilestoneInfo{Number: 2}, []string{"change"})
	at.Published(github.ArchivePR{URL: "https://example.test/pr/2"})
	at.WaitMerge()(PRMerged)
	at.Finish(PRMerged, nil)
	if got := at.Context(ctx); got != ctx {
		t.Error("a nil archive trace changed the context")
	}
	coder := staticCoder{res: &runner.CoderResult{Status: "success"}}
	if res, err := tracedCoderRun(ctx, coder, roleImplementation, "claude", "p", "d"); err != nil || res.Status != "success" {
		t.Errorf("traced call without telemetry = %+v, %v", res, err)
	}
}

type staticCoder struct {
	res *runner.CoderResult
	err error
}

func (f staticCoder) Run(context.Context, string, string) (*runner.CoderResult, error) {
	return f.res, f.err
}

type staticReviewer struct {
	res *runner.ReviewResult
	err error
}

func (f staticReviewer) Review(context.Context, string, string) (*runner.ReviewResult, error) {
	return f.res, f.err
}

// TestTelemetryPartialMetricsStayUnknown records invocations whose providers
// reported different subsets of usage. A measured zero cost stays distinct
// from missing values, tokens are covered independently, and the host's merge
// wait neither counts as an invocation nor lowers coverage.
func TestTelemetryPartialMetricsStayUnknown(t *testing.T) {
	env := startTeleEnv(t, 1, nil)
	issue := github.Issue{Number: 9}
	tr := env.tele.beginIssue(1, &issue)
	ctx := withTrace(context.Background(), tr)
	zero, turns, in := 0.0, 3, int64(120)

	if _, err := tracedCoderRun(ctx, staticCoder{res: &runner.CoderResult{Status: "success", Summary: "done", LogFile: "/logs/a.log",
		Metrics: runner.Metrics{CostUSD: &zero, NumTurns: &turns}}}, roleImplementation, "claude", "p", "d"); err != nil {
		t.Fatal(err)
	}
	if _, err := tracedCoderRun(ctx, staticCoder{res: &runner.CoderResult{Status: "success"}}, roleFix, "codex", "p", "d"); err != nil {
		t.Fatal(err)
	}
	if _, err := tracedReviewerRun(withRound(ctx, 1), staticReviewer{res: &runner.ReviewResult{Verdict: runner.VerdictApprove,
		Metrics: runner.Metrics{InputTokens: &in}}}, "claude", "p", "d"); err != nil {
		t.Fatal(err)
	}
	end := tr.waitMerge()
	end("merged")
	tr.finishIssue(ResultMerged)

	run := runForIssue(t, env.runs(), 9)
	if len(run.Steps) != 4 {
		t.Fatalf("steps = %d, want 3 invocations and the merge wait", len(run.Steps))
	}
	first := run.Steps[0]
	if first.CostUSD == nil || *first.CostUSD != 0 || first.InputTokens != nil || first.NumTurns == nil || *first.NumTurns != 3 || first.LogFile != "/logs/a.log" {
		t.Errorf("first step = %+v, want a measured zero cost with unknown tokens", first)
	}
	if second := run.Steps[1]; second.CostUSD != nil || second.InputTokens != nil || second.NumTurns != nil || second.Provider != "codex" {
		t.Errorf("second step = %+v, want all metrics unknown", second)
	}
	host := run.Steps[3]
	if host.WorkerID != store.WorkerHost || host.Role != string(store.StageWaitingMerge) || host.StageID != stageIDMergeWait || host.Attempt != 1 || host.Status != "merged" {
		t.Errorf("merge wait step = %+v", host)
	}

	agg := env.tele.w.Snapshot().Aggregates
	cost := agg.Usage.CostUSD
	if !cost.Known() || *cost.Total != 0 || cost.Measured != 1 || cost.Eligible != 3 || !cost.Partial() {
		t.Errorf("cost coverage = %+v, want a measured zero over 1 of 3", cost)
	}
	tokens := agg.Usage.InputTokens
	if !tokens.Known() || *tokens.Total != 120 || tokens.Measured != 1 || tokens.Eligible != 3 {
		t.Errorf("input token coverage = %+v, want 120 over 1 of 3", tokens)
	}
	if agg.Usage.OutputTokens.Known() {
		t.Errorf("output tokens = %+v, want unknown", agg.Usage.OutputTokens)
	}
}

// TestTelemetryOnceQuotaIsRecordedAsProviderTransition checks that a --once
// batch records the exhaustion of a provider once, with its reset time, and
// that a skipped call afterwards is neither a step nor a second transition.
func TestTelemetryOnceQuotaIsRecordedAsProviderTransition(t *testing.T) {
	env := startTeleEnv(t, 1, nil)
	gate := newProviderGate(nil, nil, true, "claude", discardLogger())
	gate.observe = env.tele.observePause
	reset := time.Now().Add(2 * time.Hour).UTC().Truncate(time.Second)
	issue := github.Issue{Number: 4}
	tr := env.tele.beginIssue(1, &issue)
	ctx := withTrace(context.Background(), tr)
	limited := staticCoder{err: &runner.QuotaError{Provider: "claude", Role: "coder", Reason: runner.QuotaReasonUsageLimit, ResetAt: reset}}
	// A quota failure under the gate: the first marks the provider exhausted.
	err := gate.invoke(ctx, "claude", roleImplementation, func(ctx context.Context) error {
		_, err := tracedCoderRun(ctx, limited, roleImplementation, "claude", "p", "d")
		return err
	})
	if _, quota := runner.AsQuotaError(err); !quota {
		t.Fatalf("err = %v, want a quota error", err)
	}
	if err := gate.invoke(ctx, "claude", roleImplementation, func(context.Context) error {
		t.Error("exhausted provider was invoked again")
		return nil
	}); !errors.Is(err, errProviderPaused) {
		t.Fatalf("second call err = %v, want errProviderPaused", err)
	}
	tr.finishIssue(ResultEscalated)

	run := runForIssue(t, env.runs(), 4)
	var quotaSteps int
	for _, s := range run.Steps {
		if s.Status == stepStatusQuota {
			quotaSteps++
		}
	}
	if run.Status != store.StatusEscalated || quotaSteps != 1 {
		t.Errorf("run = %s with %d quota steps, want escalated with one", run.Status, quotaSteps)
	}
	hist, _, err := env.store().ReadProviderEvents(0)
	if err != nil || len(hist) != 1 {
		t.Fatalf("provider history = %+v, %v; want one transition", hist, err)
	}
	if h := hist[0]; h.Kind != runner.PauseEventPaused || h.Provider != "claude" || h.ResetAt == nil || !h.ResetAt.Equal(reset) || h.NextAttempt != nil {
		t.Errorf("transition = %+v", h)
	}
}

// TestTelemetryHeartbeatAndCleanShutdown checks that the first snapshot
// exists before any worker event, that the heartbeat advances on its own
// timer, and that shutdown interrupts a canceled run, drains it and leaves a
// stopped snapshot.
func TestTelemetryHeartbeatAndCleanShutdown(t *testing.T) {
	var ticks atomic.Int64
	base := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	now := func() time.Time { return base.Add(time.Duration(ticks.Add(1)) * time.Second) }
	env := startTeleEnv(t, 2, now)
	st := env.store()

	var first store.FactoryState
	waitFor(t, "initial state.json", func() bool {
		s, err := st.ReadState()
		first = s
		return err == nil
	})
	if first.Status != store.ProcessRunning || first.Slots != 2 || first.BusySlots != 0 || first.Repository != "o/r" || first.PID != os.Getpid() {
		t.Errorf("initial state = %+v", first)
	}

	env.ticker.ch <- time.Now()
	waitFor(t, "heartbeat", func() bool {
		s, err := st.ReadState()
		return err == nil && s.HeartbeatAt.After(first.HeartbeatAt)
	})

	issue := github.Issue{Number: 11}
	tr := env.tele.beginIssue(2, &issue)
	tr.stage(store.StageCoding)
	waitFor(t, "busy slot", func() bool {
		s, err := st.ReadState()
		return err == nil && s.BusySlots == 1 && s.SlotActivity[1].Busy && s.SlotActivity[1].IssueNumber == 11
	})

	// Shutdown interrupts the worker at its current stage.
	tr.finishIssue(ResultCanceled)
	env.close(5 * time.Second)
	final, err := st.ReadState()
	if err != nil || final.Status != store.ProcessStopped || final.BusySlots != 0 {
		t.Fatalf("final state = %+v, %v; want stopped with no busy slot", final, err)
	}
	run := runForIssue(t, env.runs(), 11)
	if run.Status != store.StatusInterrupted || run.Stage != store.StageCoding || run.FinishedAt == nil {
		t.Errorf("canceled run = status %s stage %s, want interrupted at its last stage", run.Status, run.Stage)
	}
	// Close is idempotent and later calls are harmless.
	env.close(time.Second)
	tr.finishIssue(ResultMerged)
}

// TestTelemetryResultMapping checks the terminal status of each worker
// result, including a handoff and an archive.
func TestTelemetryResultMapping(t *testing.T) {
	env := startTeleEnv(t, 1, nil)
	cases := []struct {
		issue  int
		res    Result
		status store.Status
		stage  store.Stage
	}{
		{1, ResultMerged, store.StatusSucceeded, store.StageCompleted},
		{2, ResultHandoff, store.StatusEscalated, store.StageEscalated},
		{3, ResultEscalated, store.StatusEscalated, store.StageEscalated},
		{4, ResultFailed, store.StatusFailed, store.StageFailed},
		{5, ResultCanceled, store.StatusInterrupted, store.StagePreparingWorktree},
	}
	for _, c := range cases {
		issue := github.Issue{Number: c.issue}
		env.tele.beginIssue(1, &issue).finishIssue(c.res)
	}
	env.tele.beginArchive(github.MilestoneInfo{Title: "release/1"}, []string{"a", "b"}).finishArchive(PRMerged, nil)
	runs := env.runs()
	for _, c := range cases {
		r := runForIssue(t, runs, c.issue)
		if r.Status != c.status || r.Stage != c.stage {
			t.Errorf("issue %d (%v) = %s/%s, want %s/%s", c.issue, c.res, r.Status, r.Stage, c.status, c.stage)
		}
	}
	for _, r := range runs {
		if r.Kind == store.KindArchive {
			if r.BlueprintID != store.BlueprintArchive || r.ArchiveChange != "a,b" || r.Milestone != "release/1" || r.Status != store.StatusSucceeded {
				t.Errorf("archive run = %+v", r)
			}
			return
		}
	}
	t.Error("archive run missing")
}

func TestWorkerFailureDuringShutdownKeepsTelemetryOutcome(t *testing.T) {
	env := startTeleEnv(t, 1, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w := &issueWorker{
		cfg:      &config.Config{WorkflowSkill: "missing.md"},
		repoRoot: t.TempDir(),
		tele:     env.tele,
		logger: slog.New(logCallback{Handler: discardLogger().Handler(), onLog: func(record slog.Record) {
			if record.Message == "failed to build prompt" {
				cancel()
			}
		}}),
	}
	if got := w.run(ctx, 1, github.Issue{Number: 1}); got != ResultFailed || ctx.Err() == nil {
		t.Fatalf("worker result = %v, context error = %v, want failed and canceled context", got, ctx.Err())
	}
	if got := w.run(ctx, 1, github.Issue{Number: 2}); got != ResultCanceled {
		t.Fatalf("worker result with canceled context = %v, want canceled", got)
	}
	runs := env.runs()
	if got := runForIssue(t, runs, 1); got.Status != store.StatusFailed || got.Stage != store.StageFailed {
		t.Errorf("failed run recorded as %s/%s", got.Status, got.Stage)
	}
	if got := runForIssue(t, runs, 2); got.Status != store.StatusInterrupted || got.Stage != store.StagePreparingWorktree {
		t.Errorf("canceled run recorded as %s/%s", got.Status, got.Stage)
	}
}

func TestReviewHarnessFailureAtShutdownKeepsTelemetryOutcome(t *testing.T) {
	for _, tc := range []struct {
		name         string
		fixError     bool
		err          error
		wantStatus   string
		wantComments int
	}{
		{"review timeout", false, context.DeadlineExceeded, stepStatusError, 0},
		{"fix failure", true, errors.New("fix failed"), stepStatusError, 1},
		{"review quota in once mode", false, reviewQuota(), stepStatusQuota, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := startTeleEnv(t, 1, nil)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			rev := &fakeReviewer{errs: []error{tc.err}, onCall: cancel}
			coder := successCoder()
			if tc.fixError {
				rev = &fakeReviewer{results: []*runner.ReviewResult{requestChanges()}}
				coder.err, coder.onCall = tc.err, cancel
			}
			gh := &fakeGH{}
			loop := newTestLoop(t, 3, rev, coder, gh)
			gate := newProviderGate(nil, nil, true, "claude", discardLogger())
			loop.newReviewer = func(int) runner.Reviewer {
				return gatedReviewer{gate: gate, inner: rev, provider: "codex"}
			}
			loop.newCoder = func(int) runner.Coder {
				return gatedCoder{gate: gate, inner: coder, provider: "claude", role: roleFix}
			}
			tr := env.tele.beginIssue(1, loop.issue)
			outcome := loop.run(withTrace(ctx, tr))
			result, done := reviewWorkResult(loop, outcome, loop.prURL, discardLogger())
			tr.finishIssue(result)
			if !done || result != ResultEscalated {
				t.Fatalf("outcome = %v, result = %v, want terminal escalation", outcome, result)
			}
			if len(gh.comments) != tc.wantComments || len(gh.labels)+len(gh.pushes)+gh.readies != 0 {
				t.Fatalf("comments = %v, labels = %v, pushes = %v, readies = %d", gh.comments, gh.labels, gh.pushes, gh.readies)
			}
			run := runForIssue(t, env.runs(), loop.issue.Number)
			if run.Status != store.StatusEscalated || len(run.Steps) != 1+tc.wantComments {
				t.Fatalf("run status = %s, steps = %v", run.Status, run.Steps)
			}
			if got := run.Steps[len(run.Steps)-1].Status; got != tc.wantStatus {
				t.Errorf("last step status = %q, want %q", got, tc.wantStatus)
			}
			if tc.wantStatus == stepStatusQuota && (outcome != reviewPaused || len(gate.ExhaustedProviders()) != 1) {
				t.Errorf("outcome = %v, exhausted = %v, want a recorded quota pause", outcome, gate.ExhaustedProviders())
			}
		})
	}
}

// TestObservePauseNotifiesBeforeRecording checks the onPause callback of the
// recorder: it receives the event unchanged together with the slots of active
// runs that last used the provider, it runs before the transition reaches the
// writer, and the transitions are then recorded in the same order. A finished
// run and a run on another provider are not listed.
func TestObservePauseNotifiesBeforeRecording(t *testing.T) {
	env := startTeleEnv(t, 3, nil)
	type notice struct {
		ev       runner.PauseEvent
		slots    []int
		recorded int // provider transitions already in the snapshot
	}
	var notices []notice
	tele := NewTelemetry(env.w, env.logger, func(ev runner.PauseEvent, slots []int) {
		notices = append(notices, notice{ev, slots, len(env.w.Snapshot().Providers)})
	})

	active, other, finished := github.Issue{Number: 1}, github.Issue{Number: 2}, github.Issue{Number: 3}
	tr1 := tele.beginIssue(2, &active)
	tr1.noteProvider("claude")
	tr2 := tele.beginIssue(1, &other)
	tr2.noteProvider("codex")
	tr3 := tele.beginIssue(3, &finished)
	tr3.noteProvider("claude")
	tr3.finishIssue(ResultMerged)

	paused := runner.PauseEvent{Kind: runner.PauseEventPaused, Time: time.Unix(100, 0).UTC(), Provider: "claude", Role: roleImplementation, Reason: runner.QuotaReasonUsageLimit}
	recovered := runner.PauseEvent{Kind: runner.PauseEventRecovered, Time: time.Unix(200, 0).UTC(), Provider: "claude", Role: roleImplementation}
	tele.observePause(paused)
	tele.observePause(recovered)

	if len(notices) != 2 || notices[0].ev != paused || notices[1].ev != recovered {
		t.Fatalf("notices = %+v, want the paused then the recovered event unchanged", notices)
	}
	if !reflect.DeepEqual(notices[0].slots, []int{2}) {
		t.Errorf("affected slots = %v, want only the active claude run in slot 2", notices[0].slots)
	}
	if notices[0].recorded != 0 {
		t.Errorf("first notice saw %d recorded transitions, want it delivered before recording", notices[0].recorded)
	}

	env.close(5 * time.Second)
	got := env.w.Snapshot().Providers
	if len(got) != 2 || got[0].Kind != runner.PauseEventPaused || got[1].Kind != runner.PauseEventRecovered ||
		!reflect.DeepEqual(got[0].Slots, []int{2}) || got[0].Provider != "claude" || got[0].Reason != paused.Reason {
		t.Errorf("recorded transitions = %+v, want paused then recovered for slot 2", got)
	}
}
