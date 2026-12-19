package delivery_test

// Integration of the worker pool with the provider gate. These tests cross
// the factory and delivery packages, so they live in the external test
// package: delivery's own tests must not import factory.

import (
	"bytes"
	"context"
	"errors"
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

// syncBuffer is a goroutine-safe log sink.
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

// logText returns the captured log output.
func logText(b *syncBuffer) string { return strings.Join(b.lines(), "\n") }

func capturePool(p *factory.Pool) (*syncBuffer, *slog.Logger) {
	buf := &syncBuffer{}
	logger := slog.New(slog.NewTextHandler(buf, nil))
	p.Logger = logger
	return buf, logger
}

// fakeGitHub serves a fixed list of open issues honoring exclude and limit.
type fakeGitHub struct {
	mu        sync.Mutex
	issues    []int
	fetches   int
	claimCall int
}

func (f *fakeGitHub) fetchClaims(context.Context) (map[int]string, error) {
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

// closeIssue removes n from the open issues (as a merged PR would).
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

// waitFor polls cond until it holds or fails the test.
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

// manualClock is a runner.Clock whose time only moves when set. Its timers
// never fire, so waits end only on pause changes or cancellation.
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

// scriptedCoder records calls and answers each with the next scripted step.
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

// pauseProvider records a quota failure for claude on pc.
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
			p := newTestPool(gh, 1, false, func(ctx context.Context, _ int, issue github.Issue) factory.WorkResult {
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

// TestPoolNoPollingWhileFullyPaused checks that a paused coder provider stops
// discovery and idle reconciliation entirely, and that recovery resumes
// dispatch without waiting for a poll tick.
func TestPoolNoPollingWhileFullyPaused(t *testing.T) {
	clock := &manualClock{now: time.Date(2026, 12, 16, 21, 37, 0, 0, time.UTC)}
	pc := runner.NewPauseCoordinator(runner.PauseOptions{Clock: clock, Logger: discardLogger()})
	reset := clock.Now().Add(time.Hour)
	pauseProvider(t, pc, reset)

	gh := &fakeGitHub{issues: []int{7}}
	started := make(chan int, 1)
	p := newTestPool(gh, 1, false, func(ctx context.Context, _ int, issue github.Issue) factory.WorkResult {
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

	time.Sleep(100 * time.Millisecond) // twenty poll intervals
	if fetches, claims, _ := gh.snapshot(); fetches != 0 || claims != 0 {
		t.Fatalf("paused pool polled GitHub: issues=%d claims=%d", fetches, claims)
	}
	if n := idleCalls.Load(); n != 0 {
		t.Fatalf("idle reconciliation ran %d times while paused", n)
	}
	if !strings.Contains(logText(buf), "dispatch paused") {
		t.Errorf("pause not logged:\n%s", logText(buf))
	}

	// The recovery probe succeeds: the coordinator change wakes the pool.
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

// TestPoolPauseKeepsMonitoringActiveWorkers checks that a pause raised by one
// worker keeps its slot, stops new dispatch and still lets a sibling that is
// observing its PR finish and release its slot.
func TestPoolPauseKeepsMonitoringActiveWorkers(t *testing.T) {
	pc := runner.NewPauseCoordinator(runner.PauseOptions{Logger: discardLogger()})
	gate := delivery.NewProviderGate(pc, nil, false, "claude", discardLogger())
	gh := &fakeGitHub{issues: []int{1, 2, 3}}
	releaseMonitor := make(chan struct{})
	var started sync.Map
	p := newTestPool(gh, 3, false, func(ctx context.Context, _ int, issue github.Issue) factory.WorkResult {
		started.Store(issue.Number, true)
		switch issue.Number {
		case 1: // waiting for merge
			select {
			case <-releaseMonitor:
				gh.closeIssue(1)
				return factory.WorkMerged
			case <-ctx.Done():
				return factory.WorkFailed
			}
		case 2: // implementation hits the quota and stays paused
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
	// Issue #1 finishes while paused: its slot frees but #3 is not dispatched.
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

// TestOnceQuotaIsStickyAcrossBatchAndIdle checks that one quota failure under
// --once skips every later call to the provider, including idle
// reconciliation, and fails the batch even when every worker succeeds.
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
	p := newTestPool(gh, 2, true, func(ctx context.Context, _ int, issue github.Issue) factory.WorkResult {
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
	p.Poll = time.Hour // a retry or wait would hang the test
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
