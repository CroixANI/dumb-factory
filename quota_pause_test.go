package main

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/factory"
	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
)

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
	p, err := pc.Acquire(context.Background(), "claude", roleImplementation)
	if err != nil {
		t.Fatal(err)
	}
	p.Done(quotaErr(reset))
	if !pc.Status("claude").Paused {
		t.Fatal("provider not paused")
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
			gate := newConfiguredProviderGate(config.AgentConfig{Binary: "CODEX.EXE"}, false, logger, nil)
			p.Gate = gate

			quota := &runner.QuotaError{
				Provider: tt.pausedProvider,
				Reason:   runner.QuotaReasonUsageLimit,
				ResetAt:  time.Now().Add(time.Hour),
			}
			err := gate.invoke(ctx, tt.pausedProvider, roleImplementation, func(context.Context) error { return quota })
			if !errors.Is(err, quota) || !gate.pauses.Status(tt.pausedProvider).Paused {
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
	p.Gate = newProviderGate(pc, clock, false, "claude", discardLogger())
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
	probe, err := pc.Acquire(context.Background(), "claude", roleImplementation)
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
	gate := newProviderGate(pc, nil, false, "claude", discardLogger())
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
			w := &issueWorker{gate: gate}
			if _, err := w.implement(ctx, discardLogger(), &issue, "p", t.TempDir(), coder, "claude"); err == nil {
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

// TestImplementResumesInRetainedWorktree checks that a continuous-mode quota
// failure keeps partial edits, waits for the pause, revalidates the issue and
// resumes on the same provider with a continuation instruction.
func TestImplementResumesInRetainedWorktree(t *testing.T) {
	pc := runner.NewPauseCoordinator(runner.PauseOptions{Logger: discardLogger()})
	var revalidations atomic.Int32
	w := &issueWorker{
		gate: newProviderGate(pc, nil, false, "claude", discardLogger()),
		revalidate: func(_ context.Context, n int) error {
			if n != 4 {
				t.Errorf("revalidated #%d, want #4", n)
			}
			revalidations.Add(1)
			return nil
		},
	}
	dir := t.TempDir()
	partial := filepath.Join(dir, "partial.go")
	coder := &scriptedCoder{step: func(n int, prompt, _ string) (*runner.CoderResult, error) {
		switch n {
		case 1:
			if err := os.WriteFile(partial, []byte("package x\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			return nil, quotaErr(time.Now().Add(30 * time.Millisecond))
		default:
			if _, err := os.Stat(partial); err != nil {
				t.Errorf("partial edit lost before resume: %v", err)
			}
			if !strings.Contains(prompt, "Resuming after a provider quota pause") {
				t.Error("resume prompt lacks the continuation instruction")
			}
			return success()
		}
	}}
	resp, err := w.implement(context.Background(), discardLogger(), &github.Issue{Number: 4}, "workflow", dir, coder, "claude")
	if err != nil || resp.Status != "success" {
		t.Fatalf("implement = %+v, %v", resp, err)
	}
	if coder.calls() != 2 || revalidations.Load() != 1 {
		t.Errorf("coder calls = %d, revalidations = %d; want 2 and 1", coder.calls(), revalidations.Load())
	}
	if pc.Status("claude").Paused {
		t.Error("successful probe did not lift the pause")
	}
	if strings.Contains(coder.prompts[0], "Resuming") {
		t.Error("first attempt used the continuation prompt")
	}
}

// TestImplementStopsWhenIssueIsNoLongerEligible checks that a closed or
// claimed issue is not resumed after the pause.
func TestImplementStopsWhenIssueIsNoLongerEligible(t *testing.T) {
	pc := runner.NewPauseCoordinator(runner.PauseOptions{Logger: discardLogger()})
	w := &issueWorker{
		gate: newProviderGate(pc, nil, false, "claude", discardLogger()),
		revalidate: func(context.Context, int) error {
			return errImplementationStale
		},
	}
	coder := &scriptedCoder{step: func(int, string, string) (*runner.CoderResult, error) {
		return nil, quotaErr(time.Now().Add(10 * time.Millisecond))
	}}
	_, err := w.implement(context.Background(), discardLogger(), &github.Issue{Number: 4}, "p", t.TempDir(), coder, "claude")
	if !errors.Is(err, errImplementationStale) {
		t.Fatalf("err = %v, want errImplementationStale", err)
	}
	if coder.calls() != 1 {
		t.Errorf("coder calls = %d, want 1", coder.calls())
	}
}

// TestImplementRetriesTransientRevalidationErrors checks that a failed
// GitHub query after a pause is retried instead of discarding the worktree.
func TestImplementRetriesTransientRevalidationErrors(t *testing.T) {
	pc := runner.NewPauseCoordinator(runner.PauseOptions{Logger: discardLogger()})
	var calls atomic.Int32
	w := &issueWorker{
		poll: time.Millisecond,
		gate: newProviderGate(pc, nil, false, "claude", discardLogger()),
		revalidate: func(context.Context, int) error {
			if calls.Add(1) == 1 {
				return errors.New("gh down")
			}
			return nil
		},
	}
	coder := &scriptedCoder{step: func(n int, _, _ string) (*runner.CoderResult, error) {
		if n == 1 {
			return nil, quotaErr(time.Now().Add(10 * time.Millisecond))
		}
		return success()
	}}
	if _, err := w.implement(context.Background(), discardLogger(), &github.Issue{Number: 4}, "p", t.TempDir(), coder, "claude"); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 2 {
		t.Errorf("revalidations = %d, want 2", calls.Load())
	}
}

// TestImplementShutdownDuringPause checks that cancellation ends the wait
// promptly without another harness call.
func TestImplementShutdownDuringPause(t *testing.T) {
	pc := runner.NewPauseCoordinator(runner.PauseOptions{Logger: discardLogger()})
	w := &issueWorker{gate: newProviderGate(pc, nil, false, "claude", discardLogger())}
	deadline, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()
	ctx, cancel := context.WithCancel(deadline)
	defer cancel()
	coder := &scriptedCoder{step: func(int, string, string) (*runner.CoderResult, error) {
		return nil, quotaErr(time.Now().Add(time.Hour))
	}}
	logger := slog.New(logCallback{Handler: discardLogger().Handler(), onLog: func(record slog.Record) {
		if strings.HasPrefix(record.Message, "implementation paused by provider quota") {
			cancel()
		}
	}})
	_, err := w.implement(ctx, logger, &github.Issue{Number: 4}, "p", t.TempDir(), coder, "claude")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if coder.calls() != 1 {
		t.Errorf("coder calls = %d, want 1", coder.calls())
	}
}

func TestImplementQuotaAtShutdown(t *testing.T) {
	for _, tc := range []struct {
		name string
		once bool
		want factory.WorkResult
	}{
		{"continuous", false, factory.WorkCanceled},
		{"once", true, factory.WorkFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			logger := discardLogger()
			gate := newProviderGate(nil, nil, tc.once, "claude", logger)
			w := &issueWorker{gate: gate}
			quota := quotaErr(time.Time{})
			coder := &scriptedCoder{step: func(int, string, string) (*runner.CoderResult, error) {
				cancel()
				return nil, quota
			}}
			_, err := w.implement(ctx, logger, &github.Issue{Number: 4}, "p", t.TempDir(), coder, "claude")
			if err == nil || workError(logger, "coder run failed", err) != tc.want || coder.calls() != 1 {
				t.Fatalf("implementation error = %v, coder calls = %d, want %v and one call", err, coder.calls(), tc.want)
			}
			if tc.once {
				if got, ok := runner.AsQuotaError(err); !ok || got != quota || len(gate.ExhaustedProviders()) != 1 {
					t.Fatalf("batch lost quota: error = %v, exhausted = %v", err, gate.ExhaustedProviders())
				}
			} else if !gate.pauses.Status("claude").Paused {
				t.Fatal("continuous mode did not record the provider pause")
			}
		})
	}
}

// TestNonImplementationRolesSkipWhilePaused checks that other roles do not
// call a paused provider in continuous mode.
func TestNonImplementationRolesSkipWhilePaused(t *testing.T) {
	pc := runner.NewPauseCoordinator(runner.PauseOptions{Logger: discardLogger()})
	gate := newProviderGate(pc, nil, false, "claude", discardLogger())
	pauseProvider(t, pc, time.Now().Add(time.Hour))
	inner := &runner.SubprocessCoder{Provider: "claude", Binary: "/nonexistent/claude"}
	_, err := gate.gateCoder(inner, roleFix).Run(context.Background(), "p", t.TempDir())
	if !errors.Is(err, errProviderPaused) {
		t.Fatalf("err = %v, want errProviderPaused", err)
	}
}

// TestNonImplementationRolesSkipDuringProbe checks that a non-waiting call
// does not block while a recovery probe is in flight and logs the probe
// instead of a zero or stale next attempt.
func TestNonImplementationRolesSkipDuringProbe(t *testing.T) {
	clock := &manualClock{now: time.Date(2026, 12, 16, 21, 37, 0, 0, time.UTC)}
	pc := runner.NewPauseCoordinator(runner.PauseOptions{Clock: clock, Logger: discardLogger()})
	reset := clock.Now().Add(time.Hour)
	pauseProvider(t, pc, reset)
	clock.set(reset)
	probe, ok := pc.TryAcquire("claude", roleImplementation)
	if !ok || !probe.Probe() {
		t.Fatalf("probe = %+v, %v", probe, ok)
	}
	defer probe.Release()

	buf := &syncBuffer{}
	gate := newProviderGate(pc, clock, false, "claude", slog.New(slog.NewTextHandler(buf, nil)))
	harness := &scriptedCoder{step: func(int, string, string) (*runner.CoderResult, error) { return success() }}
	done := make(chan error, 1)
	go func() {
		_, err := gatedCoder{gate: gate, inner: harness, provider: "claude", role: roleArchive}.Run(context.Background(), "p", "")
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, errProviderPaused) {
			t.Fatalf("err = %v, want errProviderPaused", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("non-waiting call blocked on the in-flight probe")
	}
	if harness.calls() != 0 {
		t.Errorf("harness calls = %d, want 0", harness.calls())
	}
	out := logText(buf)
	if !strings.Contains(out, "probing=true") || strings.Contains(out, "next_attempt") {
		t.Errorf("skip log should report the probe without a next attempt:\n%s", out)
	}
}

// staleAfterWait sets up a worker whose issue becomes stale while it waits
// for a pause, and returns the worker, its log and the stale switch.
func staleAfterWait(gate *providerGate) (*issueWorker, *syncBuffer, *atomic.Bool, *atomic.Int32) {
	var stale atomic.Bool
	var revalidations atomic.Int32
	w := &issueWorker{
		gate: gate,
		revalidate: func(context.Context, int) error {
			revalidations.Add(1)
			if stale.Load() {
				return errImplementationStale
			}
			return nil
		},
	}
	return w, &syncBuffer{}, &stale, &revalidations
}

// TestImplementRevalidatesAfterWaitingBeforeFirstAttempt checks that a worker
// whose first attempt finds the provider paused by a sibling waits outside
// the harness and revalidates the issue before starting it.
func TestImplementRevalidatesAfterWaitingBeforeFirstAttempt(t *testing.T) {
	clock := &manualClock{now: time.Date(2026, 12, 16, 21, 37, 0, 0, time.UTC)}
	pc := runner.NewPauseCoordinator(runner.PauseOptions{Clock: clock, Logger: discardLogger()})
	gate := newProviderGate(pc, clock, false, "claude", discardLogger())
	reset := clock.Now().Add(time.Hour)
	pauseProvider(t, pc, reset)

	w, buf, stale, revalidations := staleAfterWait(gate)
	coder := &scriptedCoder{step: func(int, string, string) (*runner.CoderResult, error) { return success() }}
	done := make(chan error, 1)
	go func() {
		_, err := w.implement(context.Background(), slog.New(slog.NewTextHandler(buf, nil)), &github.Issue{Number: 9}, "p", t.TempDir(), coder, "claude")
		done <- err
	}()
	waitFor(t, "worker waiting", func() bool { return strings.Contains(logText(buf), "implementation waiting for provider quota pause") })

	// The issue is claimed elsewhere while paused; a sibling probe recovers.
	stale.Store(true)
	clock.set(reset)
	probe, ok := pc.TryAcquire("claude", roleReview)
	if !ok {
		t.Fatal("sibling probe not admitted")
	}
	probe.Done(nil)

	select {
	case err := <-done:
		if !errors.Is(err, errImplementationStale) {
			t.Fatalf("err = %v, want errImplementationStale", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("worker did not stop after the pause")
	}
	if coder.calls() != 0 || revalidations.Load() != 1 {
		t.Errorf("coder calls = %d, revalidations = %d; want 0 and 1", coder.calls(), revalidations.Load())
	}
}

// TestImplementRevalidatesAfterWaitingOnExtendedProbe checks that a second
// paused worker that loses the recovery probe waits across the probe and its
// deadline extension, revalidates before it would run, and never ends the
// pause itself when the issue turned stale meanwhile.
func TestImplementRevalidatesAfterWaitingOnExtendedProbe(t *testing.T) {
	clock := &manualClock{now: time.Date(2026, 12, 16, 21, 37, 0, 0, time.UTC)}
	pc := runner.NewPauseCoordinator(runner.PauseOptions{Clock: clock, Logger: discardLogger()})
	gate := newProviderGate(pc, clock, false, "claude", discardLogger())
	reset := clock.Now().Add(time.Hour)
	pauseProvider(t, pc, reset)

	// A sibling wins the probe at expiry.
	clock.set(reset)
	probe, ok := pc.TryAcquire("claude", roleImplementation)
	if !ok || !probe.Probe() {
		t.Fatalf("probe = %+v, %v", probe, ok)
	}

	w, buf, stale, revalidations := staleAfterWait(gate)
	coder := &scriptedCoder{step: func(int, string, string) (*runner.CoderResult, error) { return success() }}
	done := make(chan error, 1)
	go func() {
		_, err := w.implement(context.Background(), slog.New(slog.NewTextHandler(buf, nil)), &github.Issue{Number: 9}, "p", t.TempDir(), coder, "claude")
		done <- err
	}()
	waitFor(t, "worker waiting on probe", func() bool { return strings.Contains(logText(buf), "probing=true") })

	// The probe hits the quota again: the pause is extended.
	reset2 := reset.Add(time.Hour)
	probe.Done(quotaErr(reset2))
	time.Sleep(20 * time.Millisecond)
	if coder.calls() != 0 || revalidations.Load() != 0 {
		t.Fatalf("worker ran during the extension: calls=%d revalidations=%d", coder.calls(), revalidations.Load())
	}

	// The issue goes stale; the extended pause expires and the worker wakes
	// with the probe available.
	stale.Store(true)
	clock.set(reset2)
	if p, ok := pc.TryAcquire("claude", roleReview); ok {
		p.Release() // wake waiters without changing the pause
	}

	select {
	case err := <-done:
		if !errors.Is(err, errImplementationStale) {
			t.Fatalf("err = %v, want errImplementationStale", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("worker did not stop after the extended pause")
	}
	if coder.calls() != 0 || revalidations.Load() != 1 {
		t.Errorf("coder calls = %d, revalidations = %d; want 0 and 1", coder.calls(), revalidations.Load())
	}
	st := pc.Status("claude")
	if !st.Paused || st.Probing || !pc.Available("claude") {
		t.Errorf("stale worker changed the pause: %+v", st)
	}
}

// TestOnceQuotaNeverWaits checks that --once returns the first quota failure
// without waiting for the reset or retrying.
func TestOnceQuotaNeverWaits(t *testing.T) {
	w := &issueWorker{gate: newProviderGate(nil, nil, true, "claude", discardLogger())}
	coder := &scriptedCoder{step: func(int, string, string) (*runner.CoderResult, error) {
		return nil, quotaErr(time.Now().Add(time.Hour))
	}}
	_, err := w.implement(context.Background(), discardLogger(), &github.Issue{Number: 1}, "p", t.TempDir(), coder, "claude")
	if _, ok := runner.AsQuotaError(err); !ok {
		t.Fatalf("err = %v, want a QuotaError", err)
	}
	if coder.calls() != 1 {
		t.Errorf("coder calls = %d, want 1", coder.calls())
	}
}

// TestOnceQuotaIsStickyAcrossBatchAndIdle checks that one quota failure under
// --once skips every later call to the provider, including idle
// reconciliation, and fails the batch even when every worker succeeds.
func TestOnceQuotaIsStickyAcrossBatchAndIdle(t *testing.T) {
	gate := newProviderGate(nil, nil, true, "claude", discardLogger())
	reset := time.Date(2026, 12, 17, 0, 20, 0, 0, time.UTC).Add(24 * 365 * time.Hour)
	harness := &scriptedCoder{step: func(n int, _, _ string) (*runner.CoderResult, error) {
		if n == 1 {
			return nil, quotaErr(reset)
		}
		return success()
	}}
	call := func(ctx context.Context, role string) error {
		_, err := gatedCoder{gate: gate, inner: harness, provider: "claude", role: role}.Run(ctx, "p", "")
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
		if errors.Is(call(ctx, roleFix), errProviderPaused) {
			skippedCalls.Add(1)
		}
		return factory.WorkMerged
	})
	p.Poll = time.Hour // a retry or wait would hang the test
	p.Gate = gate
	buf, _ := capturePool(p)
	p.OnIdle = func(ctx context.Context) factory.IdleResult {
		if errors.Is(call(ctx, roleArchive), errProviderPaused) {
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
	if exitCode(res) != exitFailure || res.Report == nil {
		t.Fatalf("result = %+v, want logged exit 1", res)
	}
	logOnceReport(p.Logger, res.Report)
	lines := buf.lines()
	last := lines[len(lines)-1]
	for _, want := range []string{onceExitMessage, "failed=0", "quota_exhausted=claude@" + reset.Format(time.RFC3339), "exit_code=1"} {
		if !strings.Contains(last, want) {
			t.Errorf("exit line missing %q: %s", want, last)
		}
	}
}

// logText returns the captured log output.
func logText(b *syncBuffer) string { return strings.Join(b.lines(), "\n") }
