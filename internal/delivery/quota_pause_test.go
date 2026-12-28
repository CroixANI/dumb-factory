package delivery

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

	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
)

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
	p, err := pc.Acquire(context.Background(), "claude", roleImplementation)
	if err != nil {
		t.Fatal(err)
	}
	p.Done(quotaErr(reset))
	if !pc.Status("claude").Paused {
		t.Fatal("provider not paused")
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
	resp, err := w.implement(context.Background(), discardLogger(), &github.Issue{Number: 4}, "workflow", dir, coder, "claude", fakeImplementationSnapshot)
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
	_, err := w.implement(context.Background(), discardLogger(), &github.Issue{Number: 4}, "p", t.TempDir(), coder, "claude", fakeImplementationSnapshot)
	if !errors.Is(err, errImplementationStale) {
		t.Fatalf("err = %v, want errImplementationStale", err)
	}
	if coder.calls() != 1 {
		t.Errorf("coder calls = %d, want 1", coder.calls())
	}
}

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
	if _, err := w.implement(context.Background(), discardLogger(), &github.Issue{Number: 4}, "p", t.TempDir(), coder, "claude", fakeImplementationSnapshot); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 2 {
		t.Errorf("revalidations = %d, want 2", calls.Load())
	}
}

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
	_, err := w.implement(ctx, logger, &github.Issue{Number: 4}, "p", t.TempDir(), coder, "claude", fakeImplementationSnapshot)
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
		want Result
	}{
		{"continuous", false, ResultCanceled},
		{"once", true, ResultFailed},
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
			_, err := w.implement(ctx, logger, &github.Issue{Number: 4}, "p", t.TempDir(), coder, "claude", fakeImplementationSnapshot)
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
		_, err := w.implement(context.Background(), slog.New(slog.NewTextHandler(buf, nil)), &github.Issue{Number: 9}, "p", t.TempDir(), coder, "claude", fakeImplementationSnapshot)
		done <- err
	}()
	waitFor(t, "worker waiting", func() bool { return strings.Contains(logText(buf), "implementation waiting for provider quota pause") })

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

func TestImplementRevalidatesAfterWaitingOnExtendedProbe(t *testing.T) {
	clock := &manualClock{now: time.Date(2026, 12, 16, 21, 37, 0, 0, time.UTC)}
	pc := runner.NewPauseCoordinator(runner.PauseOptions{Clock: clock, Logger: discardLogger()})
	gate := newProviderGate(pc, clock, false, "claude", discardLogger())
	reset := clock.Now().Add(time.Hour)
	pauseProvider(t, pc, reset)

	clock.set(reset)
	probe, ok := pc.TryAcquire("claude", roleImplementation)
	if !ok || !probe.Probe() {
		t.Fatalf("probe = %+v, %v", probe, ok)
	}

	w, buf, stale, revalidations := staleAfterWait(gate)
	coder := &scriptedCoder{step: func(int, string, string) (*runner.CoderResult, error) { return success() }}
	done := make(chan error, 1)
	go func() {
		_, err := w.implement(context.Background(), slog.New(slog.NewTextHandler(buf, nil)), &github.Issue{Number: 9}, "p", t.TempDir(), coder, "claude", fakeImplementationSnapshot)
		done <- err
	}()
	waitFor(t, "worker waiting on probe", func() bool { return strings.Contains(logText(buf), "probing=true") })

	reset2 := reset.Add(time.Hour)
	probe.Done(quotaErr(reset2))
	time.Sleep(20 * time.Millisecond)
	if coder.calls() != 0 || revalidations.Load() != 0 {
		t.Fatalf("worker ran during the extension: calls=%d revalidations=%d", coder.calls(), revalidations.Load())
	}

	stale.Store(true)
	clock.set(reset2)
	if p, ok := pc.TryAcquire("claude", roleReview); ok {
		p.Release()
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

func TestOnceQuotaNeverWaits(t *testing.T) {
	w := &issueWorker{gate: newProviderGate(nil, nil, true, "claude", discardLogger())}
	coder := &scriptedCoder{step: func(int, string, string) (*runner.CoderResult, error) {
		return nil, quotaErr(time.Now().Add(time.Hour))
	}}
	_, err := w.implement(context.Background(), discardLogger(), &github.Issue{Number: 1}, "p", t.TempDir(), coder, "claude", fakeImplementationSnapshot)
	if _, ok := runner.AsQuotaError(err); !ok {
		t.Fatalf("err = %v, want a QuotaError", err)
	}
	if coder.calls() != 1 {
		t.Errorf("coder calls = %d, want 1", coder.calls())
	}
}
