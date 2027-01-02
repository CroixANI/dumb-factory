package delivery_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/delivery"
	"dumb-factory/internal/factory"
	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
)

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) lines() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return strings.Split(strings.TrimSpace(b.buf.String()), "\n")
}

func logText(b *syncBuffer) string { return strings.Join(b.lines(), "\n") }

func capturePool(p *factory.Pool) (*syncBuffer, *slog.Logger) {
	buf := &syncBuffer{}
	logger := slog.New(slog.NewTextHandler(buf, nil))
	p.Logger = logger
	return buf, logger
}

type fakeGitHub struct {
	mu        sync.Mutex
	issues    []int
	fetches   int
	claimCall int
}

func (f *fakeGitHub) fetchClaims(context.Context) ([]github.OpenPRClaim, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.claimCall++
	return nil, nil
}

func (f *fakeGitHub) fetchIssues(_ context.Context, exclude map[int]bool, limit int) ([]github.Issue, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fetches++
	var out []github.Issue
	for _, n := range f.issues {
		if len(out) >= limit {
			break
		}
		if !exclude[n] {
			out = append(out, github.Issue{Number: n})
		}
	}
	return out, nil
}

func (f *fakeGitHub) closeIssue(n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i, v := range f.issues {
		if v == n {
			f.issues = append(f.issues[:i], f.issues[i+1:]...)
			return
		}
	}
}

func (f *fakeGitHub) snapshot() (fetches, claimCalls int, excludes []map[int]bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.fetches, f.claimCall, nil
}

func newTestPool(gh *fakeGitHub, slots int, once bool, work factory.WorkFunc) *factory.Pool {
	return &factory.Pool{
		Slots:       slots,
		Poll:        10 * time.Millisecond,
		Once:        once,
		Logger:      discardLogger(),
		FetchClaims: gh.fetchClaims,
		FetchIssues: gh.fetchIssues,
		Work:        work,
	}
}

func runPool(ctx context.Context, t *testing.T, p *factory.Pool) <-chan struct{} {
	t.Helper()
	done := make(chan struct{})
	go func() {
		p.Run(ctx)
		close(done)
	}()
	return done
}

func waitDone(t *testing.T, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("pool did not return in time")
	}
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

type manualClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *manualClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *manualClock) set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = t
}

func (c *manualClock) NewTimer(time.Duration) runner.Timer { return idleTimer{} }

type idleTimer struct{}

func (idleTimer) C() <-chan time.Time { return nil }
func (idleTimer) Stop() bool          { return true }

type scriptedCoder struct {
	mu      sync.Mutex
	prompts []string
	step    func(n int, prompt, dir string) (*runner.CoderResult, error)
}

func (f *scriptedCoder) Run(_ context.Context, prompt, dir string) (*runner.CoderResult, error) {
	f.mu.Lock()
	f.prompts = append(f.prompts, prompt)
	n := len(f.prompts)
	f.mu.Unlock()
	return f.step(n, prompt, dir)
}

func (f *scriptedCoder) calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.prompts)
}

func quotaErr(reset time.Time) *runner.QuotaError {
	return &runner.QuotaError{Provider: "claude", Role: "coder", Reason: runner.QuotaReasonUsageLimit, ResetAt: reset, ObservedAt: time.Now()}
}

func success() (*runner.CoderResult, error) {
	return &runner.CoderResult{Status: "success", Summary: "done"}, nil
}

func pauseProvider(t *testing.T, pc *runner.PauseCoordinator, reset time.Time) {
	t.Helper()
	p, err := pc.Acquire(context.Background(), "claude", delivery.RoleImplementation)
	if err != nil {
		t.Fatal(err)
	}
	p.Done(quotaErr(reset))
	if !pc.Status("claude").Paused {
		t.Fatal("provider not paused")
	}
}

func TestConfiguredCoderQuotaGatesPoolDispatch(t *testing.T) {
	tests := []struct {
		pausedProvider string
		wantBlocked    bool
	}{
		{runner.ProviderCodex, true},
		{runner.ProviderClaude, false},
	}
	for _, tt := range tests {
		t.Run(tt.pausedProvider, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			gh := &fakeGitHub{issues: []int{7}}
			started := make(chan int, 1)
			p := newTestPool(gh, 1, false, func(ctx context.Context, _ int, issue github.Issue, _ func(string)) factory.WorkResult {
				started <- issue.Number
				<-ctx.Done()
				return factory.WorkCanceled
			})
			buf, logger := capturePool(p)
			gate := delivery.NewConfiguredProviderGate(config.AgentConfig{Binary: "CODEX.EXE"}, false, logger)
			p.Gate = gate

			quota := &runner.QuotaError{
				Provider: tt.pausedProvider,
				Reason:   runner.QuotaReasonUsageLimit,
				ResetAt:  time.Now().Add(time.Hour),
			}
			err := gate.Invoke(ctx, tt.pausedProvider, delivery.RoleImplementation, func(context.Context) error { return quota })
			if !errors.Is(err, quota) || !gate.Pauses().Status(tt.pausedProvider).Paused {
				t.Fatalf("failed to pause %s: %v", tt.pausedProvider, err)
			}

			done := runPool(ctx, t, p)
			if tt.wantBlocked {
				waitFor(t, "dispatch pause", func() bool { return strings.Contains(logText(buf), "dispatch paused") })
				if issues, claims, _ := gh.snapshot(); issues != 0 || claims != 0 {
					t.Errorf("paused pool fetched issues %d times and claims %d times", issues, claims)
				}
			} else {
				select {
				case issue := <-started:
					if issue != 7 {
						t.Errorf("dispatched #%d, want #7", issue)
					}
				case <-time.After(5 * time.Second):
					t.Error("pool did not dispatch with only Claude paused")
				}
			}
			cancel()
			waitDone(t, done)
		})
	}
}

func TestPoolNoPollingWhileFullyPaused(t *testing.T) {
	clock := &manualClock{now: time.Date(2026, 12, 16, 21, 37, 0, 0, time.UTC)}
	pc := runner.NewPauseCoordinator(runner.PauseOptions{Clock: clock, Logger: discardLogger()})
	reset := clock.Now().Add(time.Hour)
	pauseProvider(t, pc, reset)

	gh := &fakeGitHub{issues: []int{7}}
	started := make(chan int, 1)
	p := newTestPool(gh, 1, false, func(ctx context.Context, _ int, issue github.Issue, _ func(string)) factory.WorkResult {
		started <- issue.Number
		<-ctx.Done()
		return factory.WorkFailed
	})
	p.Poll = 5 * time.Millisecond
	p.Now = clock.Now
	p.Gate = delivery.NewProviderGate(pc, clock, false, "claude", discardLogger())
	var idleCalls atomic.Int32
	p.OnIdle = func(context.Context) factory.IdleResult {
		idleCalls.Add(1)
		return factory.IdleResult{}
	}
	buf, _ := capturePool(p)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := runPool(ctx, t, p)

	time.Sleep(100 * time.Millisecond)
	if fetches, claims, _ := gh.snapshot(); fetches != 0 || claims != 0 {
		t.Fatalf("paused pool polled GitHub: issues=%d claims=%d", fetches, claims)
	}
	if n := idleCalls.Load(); n != 0 {
		t.Fatalf("idle reconciliation ran %d times while paused", n)
	}
	if !strings.Contains(logText(buf), "dispatch paused") {
		t.Errorf("pause not logged:\n%s", logText(buf))
	}

	clock.set(reset)
	probe, err := pc.Acquire(context.Background(), "claude", delivery.RoleImplementation)
	if err != nil || !probe.Probe() {
		t.Fatalf("probe = %v, %v", probe, err)
	}
	probe.Done(nil)
	select {
	case n := <-started:
		if n != 7 {
			t.Fatalf("dispatched #%d, want #7", n)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("dispatch did not resume after recovery")
	}
	cancel()
	waitDone(t, done)
	if !strings.Contains(logText(buf), "dispatch resumed") {
		t.Errorf("resume not logged:\n%s", logText(buf))
	}
}

func TestPoolDispatchesTheEarlyAttemptOfAModelSwitch(t *testing.T) {
	clock := &manualClock{now: time.Date(2026, 12, 16, 21, 37, 0, 0, time.UTC)}
	pc := runner.NewPauseCoordinator(runner.PauseOptions{Clock: clock, Logger: discardLogger()})
	live := config.NewLiveAgents(&config.Config{Repo: "o/r", Coder: config.AgentConfig{Provider: "claude", Model: "m1"}})
	gate := delivery.NewProviderGate(pc, clock, false, "claude", discardLogger())
	gate.Follow(live)
	deadline := clock.Now().Add(time.Hour)
	pauseProvider(t, pc, deadline)

	gh := &fakeGitHub{issues: []int{7}}
	started := make(chan int, 1)
	p := newTestPool(gh, 1, false, func(ctx context.Context, _ int, issue github.Issue, _ func(string)) factory.WorkResult {
		started <- issue.Number
		<-ctx.Done()
		return factory.WorkCanceled
	})
	p.Now, p.Gate = clock.Now, gate
	buf, _ := capturePool(p)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := runPool(ctx, t, p)
	waitFor(t, "dispatch pause", func() bool { return strings.Contains(logText(buf), "dispatch paused") })

	change := func(next config.AgentChange) {
		t.Helper()
		if _, err := live.Switch(config.AgentCoder, next); err != nil {
			t.Fatal(err)
		}
	}
	effort, model := "low", "m2"
	change(config.AgentChange{Effort: &effort})
	time.Sleep(50 * time.Millisecond)
	if fetches, claims, _ := gh.snapshot(); fetches != 0 || claims != 0 {
		t.Fatalf("an effort change resumed dispatch: issues=%d claims=%d", fetches, claims)
	}
	change(config.AgentChange{Model: &model})
	select {
	case n := <-started:
		if n != 7 {
			t.Errorf("dispatched #%d, want #7", n)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the model switch did not resume dispatch")
	}
	if st := pc.Status("claude"); !st.Paused || !st.NextAttempt.Equal(deadline) {
		t.Errorf("pause = %+v, want it until %v", st, deadline)
	}
	cancel()
	waitDone(t, done)
}

func TestPoolPauseKeepsMonitoringActiveWorkers(t *testing.T) {
	pc := runner.NewPauseCoordinator(runner.PauseOptions{Logger: discardLogger()})
	gate := delivery.NewProviderGate(pc, nil, false, "claude", discardLogger())
	gh := &fakeGitHub{issues: []int{1, 2, 3}}
	releaseMonitor := make(chan struct{})
	var started sync.Map
	p := newTestPool(gh, 3, false, func(ctx context.Context, _ int, issue github.Issue, _ func(string)) factory.WorkResult {
		started.Store(issue.Number, true)
		switch issue.Number {
		case 1:
			select {
			case <-releaseMonitor:
				gh.closeIssue(1)
				return factory.WorkMerged
			case <-ctx.Done():
				return factory.WorkFailed
			}
		case 2:
			coder := &scriptedCoder{step: func(int, string, string) (*runner.CoderResult, error) {
				return nil, quotaErr(time.Now().Add(time.Hour))
			}}
			if _, err := delivery.Implement(ctx, gate, discardLogger(), &issue, "p", t.TempDir(), coder, "claude"); err == nil {
				t.Error("implementation succeeded after shutdown")
			}
			return factory.WorkFailed
		}
		<-ctx.Done()
		return factory.WorkFailed
	})
	p.Slots = 2
	p.Poll = 5 * time.Millisecond
	p.Gate = gate
	buf, _ := capturePool(p)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := runPool(ctx, t, p)

	waitFor(t, "pause", func() bool { return pc.Status("claude").Paused })
	close(releaseMonitor)
	waitFor(t, "slot release of #1", func() bool { return strings.Contains(logText(buf), "issue=1 result=merged") })
	waitFor(t, "dispatch paused", func() bool { return strings.Contains(logText(buf), "dispatch paused") })
	fetches, _, _ := gh.snapshot()
	time.Sleep(60 * time.Millisecond)
	if after, _, _ := gh.snapshot(); after != fetches {
		t.Errorf("discovery ran while paused: %d -> %d", fetches, after)
	}
	if _, ok := started.Load(3); ok {
		t.Error("new issue dispatched while the coder provider was paused")
	}
	cancel()
	waitDone(t, done)
}

func TestOnceQuotaIsStickyAcrossBatchAndIdle(t *testing.T) {
	gate := delivery.NewProviderGate(nil, nil, true, "claude", discardLogger())
	reset := time.Date(2026, 12, 17, 0, 20, 0, 0, time.UTC).Add(24 * 365 * time.Hour)
	harness := &scriptedCoder{step: func(n int, _, _ string) (*runner.CoderResult, error) {
		if n == 1 {
			return nil, quotaErr(reset)
		}
		return success()
	}}
	call := func(ctx context.Context, role string) error {
		_, err := delivery.RunGatedCoder(ctx, gate, harness, "claude", role, "p", "")
		return err
	}
	first := make(chan struct{})
	var skippedCalls atomic.Int32
	gh := &fakeGitHub{issues: []int{1, 2}}
	p := newTestPool(gh, 2, true, func(ctx context.Context, _ int, issue github.Issue, _ func(string)) factory.WorkResult {
		if issue.Number == 1 {
			defer close(first)
		} else {
			<-first
		}
		if errors.Is(call(ctx, delivery.RoleFix), delivery.ErrProviderPaused) {
			skippedCalls.Add(1)
		}
		return factory.WorkMerged
	})
	p.Poll = time.Hour
	p.Gate = gate
	capturePool(p)
	p.OnIdle = func(ctx context.Context) factory.IdleResult {
		if errors.Is(call(ctx, delivery.RoleArchive), delivery.ErrProviderPaused) {
			skippedCalls.Add(1)
		}
		return factory.IdleResult{}
	}

	var res factory.Result
	done := make(chan struct{})
	go func() { res = p.Run(context.Background()); close(done) }()
	waitDone(t, done)

	if harness.calls() != 1 {
		t.Errorf("harness calls = %d, want only the exhausting one", harness.calls())
	}
	if skippedCalls.Load() != 2 {
		t.Errorf("skipped calls = %d, want 2 (sibling and idle)", skippedCalls.Load())
	}
	if !res.Failed || res.Report == nil {
		t.Fatalf("result = %+v, want a failed batch with a report", res)
	}
	if want := []string{"claude@" + reset.Format(time.RFC3339)}; !reflect.DeepEqual(res.Report.QuotaExhausted, want) || res.Report.Failed != 0 {
		t.Errorf("report = %+v, want no failed worker and quota exhausted %v", res.Report, want)
	}
}

func TestFreeSlotPauseBetweenDiscoveries(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	gh := &fakeGitHub{}
	p := newTestPool(gh, 2, false, nil)
	p.Poll = time.Hour
	clock := &manualClock{now: time.Now()}
	p.Now = clock.Now
	pc := runner.NewPauseCoordinator(runner.PauseOptions{Clock: clock, Logger: p.Logger})
	p.Gate = delivery.NewProviderGate(pc, clock, false, "claude", p.Logger)
	reasons := make(chan string, 8)
	p.OnFreeSlotReason = func(reason string) { reasons <- reason }
	check := func(want string) {
		t.Helper()
		select {
		case got := <-reasons:
			if got != want {
				t.Fatalf("got %s, want %s", got, want)
			}
		case <-ctx.Done():
			t.Fatalf("no reason %s", want)
		}
	}
	done := runPool(ctx, t, p)
	check("unknown")
	check("no_tasks")
	reset := clock.Now().Add(time.Hour)
	other, err := pc.Acquire(ctx, "codex", "review")
	if err != nil {
		t.Fatal(err)
	}
	other.Done(quotaErr(reset))
	pauseProvider(t, pc, reset)
	check("paused")
	clock.set(reset)
	probe, err := pc.Acquire(ctx, "claude", delivery.RoleImplementation)
	if err != nil {
		t.Fatal(err)
	}
	probe.Done(nil)
	check("no_tasks")
	cancel()
	waitDone(t, done)
	if issues, claims, _ := gh.snapshot(); issues != 1 || claims != 1 {
		t.Fatalf("pause caused extra discovery: issues %d, claims %d", issues, claims)
	}
}

func TestPoolStopsDispatchOnMissingWorkflowSkill(t *testing.T) {
	gh := &fakeGitHub{issues: []int{1, 2, 3}}
	buf := &syncBuffer{}
	logger := slog.New(slog.NewTextHandler(buf, nil))
	d := delivery.New(delivery.Options{
		Config:   &config.Config{Repo: "o/r", WorkflowSkill: "missing.md"},
		Owner:    "o",
		Repo:     "r",
		RepoRoot: t.TempDir(),
		Logger:   logger,
	})
	p := newTestPool(gh, 1, false, func(ctx context.Context, slot int, issue github.Issue, published func(string)) factory.WorkResult {
		if got := d.RunIssue(ctx, slot, issue, published); got != delivery.ResultFailed {
			t.Errorf("result = %v, want failed", got)
		}
		return factory.WorkFailed
	})
	p.Poll = time.Hour
	p.HoldFailedIssues = true
	p.Logger = logger
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p.OnIdle = func(context.Context) factory.IdleResult {
		cancel()
		return factory.IdleResult{}
	}
	waitDone(t, runPool(ctx, t, p))
	out := logText(buf)
	if strings.Contains(out, "issue held") || strings.Count(out, "issue placed on cooldown") != 3 {
		t.Errorf("missing skill must not hold issues:\n%s", out)
	}
	if strings.Count(out, `level=WARN msg="failed to build prompt"`) != 3 {
		t.Errorf("each early failure must log one warning:\n%s", out)
	}
	if strings.Count(out, "level=ERROR") != 1 || !strings.Contains(out, "dispatch stopped until restart") || !strings.Contains(out, "read skill file") {
		t.Errorf("want one stop error with its cause:\n%s", out)
	}
}

type labelledIssues []github.Issue

func (l labelledIssues) OpenIssues(context.Context) ([]github.Issue, error) {
	return append([]github.Issue(nil), l...), nil
}

func (labelledIssues) BlockingIssues(context.Context, github.Issue, map[int]bool, *slog.Logger) ([]string, string, error) {
	return nil, "", nil
}

func (labelledIssues) DispatchState(context.Context, int) (int, bool, error) { return 0, true, nil }

func TestPoolPassesOverIssuesPinnedToAPausedModel(t *testing.T) {
	for _, slots := range []int{1, 2, 3} {
		slots := slots
		t.Run(fmt.Sprintf("slots=%d", slots), func(t *testing.T) {
			cfg := &config.Config{Repo: "o/r", Coder: config.AgentConfig{Provider: "claude", Model: "m1"},
				CoderLabelPairs: []config.CoderPair{{Model: "m1"}, {Model: "m2"}}}
			live := config.NewLiveAgents(cfg)
			d := delivery.New(delivery.Options{Config: cfg, Owner: "o", Repo: "r", Logger: discardLogger(), Agents: live})
			pauses := d.Gate().Pauses()
			pauseProvider(t, pauses, time.Now().Add(time.Hour))
			pinned := []github.Label{{Name: "model:m1"}}
			source := labelledIssues{{Number: 1, Labels: pinned}, {Number: 2, Labels: pinned}, {Number: 3, Labels: pinned}, {Number: 4}}
			started := make(chan int, len(source))
			p := newTestPool(&fakeGitHub{}, slots, false, func(ctx context.Context, _ int, issue github.Issue, _ func(string)) factory.WorkResult {
				started <- issue.Number
				<-ctx.Done()
				return factory.WorkCanceled
			})
			p.Gate = d
			p.FetchIssues = func(ctx context.Context, exclude map[int]bool, limit int) ([]github.Issue, error) {
				return factory.SelectIssues(ctx, source, factory.SelectOptions{Logger: discardLogger(), Exclude: exclude, CoderReady: d.CoderReady}, limit)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := runPool(ctx, t, p)
			next := func() int {
				t.Helper()
				select {
				case n := <-started:
					return n
				case <-time.After(5 * time.Second):
					t.Fatal("no issue was dispatched")
					return 0
				}
			}
			quiet := func() {
				t.Helper()
				select {
				case n := <-started:
					t.Fatalf("dispatched #%d, whose model is paused", n)
				case <-time.After(50 * time.Millisecond):
				}
			}
			quiet()
			model := "m2"
			if _, err := live.Switch(config.AgentCoder, config.AgentChange{Model: &model}); err != nil {
				t.Fatal(err)
			}
			if n := next(); n != 4 {
				t.Fatalf("dispatched #%d, want the issue without coder labels", n)
			}
			quiet()
			cancel()
			waitDone(t, done)
		})
	}
}

func TestPoolWakesForAPinnedIssueThatItPassedOver(t *testing.T) {
	for _, wake := range []string{"model reset", "reviewer success"} {
		t.Run(wake, func(t *testing.T) {
			cfg := &config.Config{Repo: "o/r", Coder: config.AgentConfig{Provider: "claude", Model: "m1"},
				Reviewer:        &config.ReviewerConfig{AgentConfig: config.AgentConfig{Provider: "claude", Model: "m1"}, MaxRounds: 1},
				CoderLabelPairs: []config.CoderPair{{Model: "m1"}, {Model: "m2"}, {Model: "m3"}}}
			live := config.NewLiveAgents(cfg)
			clock := &manualClock{now: time.Now()}
			pauses := runner.NewPauseCoordinator(runner.PauseOptions{Clock: clock, Logger: discardLogger()})
			d := delivery.New(delivery.Options{Config: cfg, Owner: "o", Repo: "r", Logger: discardLogger(), Agents: live})
			d.Gate().UsePauses(pauses)
			d.Gate().Follow(live)
			model := func(role config.AgentRole, model string) {
				t.Helper()
				if _, err := live.Switch(role, config.AgentChange{Model: &model}); err != nil {
					t.Fatal(err)
				}
			}
			finish := func(role config.AgentRole, model string, result error) {
				t.Helper()
				permit, ok := pauses.TryAcquireCall(runner.PauseCall{Provider: "claude", Agent: role, Model: model})
				if !ok {
					t.Fatalf("%s cannot use %s", role, model)
				}
				permit.Done(result)
			}
			deadline := clock.Now().Add(time.Hour)
			reset := deadline.Add(time.Hour)
			pauseProvider(t, pauses, deadline)
			if wake == "model reset" {
				model(config.AgentReviewer, "m3")
				finish(config.AgentReviewer, "m3", quotaErr(reset))
				clock.set(deadline)
				finish(config.AgentCoder, "m1", nil)
				clock.set(reset.Add(-20 * time.Millisecond))
			} else {
				model(config.AgentCoder, "m2")
				finish(config.AgentCoder, "m2", nil)
			}
			source := labelledIssues{{Number: 1, Labels: []github.Label{{Name: "model:m3"}}}}
			var searches atomic.Int32
			searched, started := make(chan struct{}, 64), make(chan struct{})
			p := newTestPool(&fakeGitHub{}, 1, false, func(ctx context.Context, _ int, _ github.Issue, _ func(string)) factory.WorkResult {
				close(started)
				<-ctx.Done()
				return factory.WorkCanceled
			})
			p.Gate, p.Now, p.Poll = d, clock.Now, 24*time.Hour
			p.FetchIssues = func(ctx context.Context, exclude map[int]bool, limit int) ([]github.Issue, error) {
				searches.Add(1)
				defer func() { searched <- struct{}{} }()
				return factory.SelectIssues(ctx, source, factory.SelectOptions{Logger: discardLogger(), Exclude: exclude, CoderReady: d.CoderReady}, limit)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := runPool(ctx, t, p)
			<-searched
			if wake == "reviewer success" {
				model(config.AgentReviewer, "m3")
			}
			time.Sleep(100 * time.Millisecond)
			if got := searches.Load(); got != 1 {
				t.Fatalf("searched %d times while the pinned model is paused", got)
			}
			if wake == "model reset" {
				clock.set(reset)
			} else {
				finish(config.AgentReviewer, "m3", nil)
			}
			waitDone(t, started)
			if got := searches.Load(); got != 2 {
				t.Errorf("searched %d times, want one more after the wake-up", got)
			}
			cancel()
			waitDone(t, done)
		})
	}
}
