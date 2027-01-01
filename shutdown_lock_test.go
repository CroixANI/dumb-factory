package main

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/release"
	"dumb-factory/internal/shutdown"
	"dumb-factory/internal/store"
)

type snapshotGate struct {
	started chan struct{}
	armed   atomic.Bool
	release chan struct{}
	once    sync.Once
	opened  sync.Once
}

func newSnapshotGate() *snapshotGate {
	return &snapshotGate{started: make(chan struct{}), release: make(chan struct{})}
}

func (g *snapshotGate) onSnapshot(*store.Snapshot) {
	g.once.Do(func() { close(g.started) })
	if g.armed.Load() {
		<-g.release
	}
}

func (g *snapshotGate) arm()  { g.armed.Store(true) }
func (g *snapshotGate) open() { g.opened.Do(func() { close(g.release) }) }

func gatedTelemetry(t *testing.T, root string, logs *syncBuffer) (*telemetry, *snapshotGate) {
	t.Helper()
	st, err := store.Open(root, "o", "r")
	if err != nil {
		t.Fatal(err)
	}
	rec, err := st.Recover(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	gate := newSnapshotGate()
	w, err := store.NewWriter(st, rec, store.WriterOptions{
		Repository: "o/r",
		Slots:      1,
		NewTicker:  func(time.Duration) store.Ticker { return newManualTicker() },
		OnSnapshot: gate.onSnapshot,
	})
	if err != nil {
		t.Fatal(err)
	}
	tele := &telemetry{w: w, logger: slog.New(slog.NewTextHandler(logs, nil))}
	t.Cleanup(func() {
		gate.open()
		tele.close(5 * time.Second)
	})
	select {
	case <-gate.started:
	case <-time.After(5 * time.Second):
		t.Fatal("writer never published its startup snapshot")
	}
	return tele, gate
}

func ownRepo(t *testing.T, root string) *store.RepoLock {
	t.Helper()
	lock, code := acquireOwnership(discardLogger(), io.Discard, time.Now, stateRootFunc(root), "o", "r")
	if lock == nil || code != exitOK {
		t.Fatalf("acquire = %v, %d", lock, code)
	}
	return lock
}

func tryOwnRepo(t *testing.T, root string) bool {
	t.Helper()
	logs := &syncBuffer{}
	lock, code := acquireOwnership(slog.New(slog.NewTextHandler(logs, nil)), io.Discard, time.Now, stateRootFunc(root), "o", "r")
	if lock == nil {
		if code != exitFailure || !strings.Contains(logText(logs), "already owns this repository") {
			t.Fatalf("refused with %d, want a contention failure:\n%s", code, logText(logs))
		}
		return false
	}
	_ = lock.Release()
	return true
}

func TestShutdownKeepsLockWhileWriterDrainBlocked(t *testing.T) {
	for name, timeout := range map[string]time.Duration{"timeout": 20 * time.Millisecond, "canceled": 0} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			lock := ownRepo(t, root)
			logs := &syncBuffer{}
			tele, gate := gatedTelemetry(t, root, logs)

			gate.arm()
			if _, err := tele.w.Begin(store.RunSummary{
				BlueprintID: store.BlueprintIssue, Kind: store.KindIssue, IssueNumber: 7, Slot: 1,
				Stage: store.StageCoding, Status: store.StatusRunning,
			}); err != nil {
				t.Fatal(err)
			}

			pending := tele.close(timeout)
			if pending != tele.w {
				t.Fatalf("close returned %p, want the still-draining writer %p", pending, tele.w)
			}
			if out := logText(logs); !strings.Contains(out, "telemetry did not drain before shutdown") {
				t.Fatalf("close timeout not reported:\n%s", out)
			}

			returned := make(chan struct{})
			go func() {
				releaseOwnership(context.Background(), tele.logger, lock, pending, 20*time.Millisecond)
				close(returned)
			}()
			select {
			case <-returned:
			case <-time.After(5 * time.Second):
				t.Fatal("releaseOwnership blocked on the stuck writer: shutdown is unbounded")
			}
			if out := logText(logs); !strings.Contains(out, telemetryCutShortMessage) || strings.Contains(out, "stays held") {
				t.Errorf("cut telemetry not reported:\n%s", out)
			}
			if tryOwnRepo(t, root) {
				t.Fatal("repository lock was released while the telemetry writer was still draining")
			}

			gate.open()
			waitFor(t, "lock released after the writer finished", func() bool { return tryOwnRepo(t, root) })
			if st, ok := tele.w.State(); !ok || st.Status != store.ProcessStopped {
				t.Errorf("lock released before the writer published the stopped state: %+v", st)
			}
			if strings.Contains(logText(logs), "failed to release repository lock") {
				t.Errorf("release failed:\n%s", logText(logs))
			}

			logs = &syncBuffer{}
			again := startTelemetry(slog.New(slog.NewTextHandler(logs, nil)), stateRootFunc(root), "o", "r", testFolder, 1, false, &config.Config{}, nil, "", time.Now, nil)
			if again == nil {
				t.Fatalf("telemetry did not restart:\n%s", logText(logs))
			}
			t.Cleanup(func() { again.close(5 * time.Second) })
			if out := logText(logs); !strings.Contains(out, "recovered interrupted runs") {
				t.Errorf("restart did not recover the unfinished run:\n%s", out)
			}
			if got := again.w.Snapshot().Aggregates.Runs.Interrupted; got != 1 {
				t.Errorf("interrupted runs after restart = %d, want 1", got)
			}
		})
	}
}

func TestShutdownReleasesLockSynchronouslyAfterDrain(t *testing.T) {
	root := t.TempDir()
	lock := ownRepo(t, root)
	logs := &syncBuffer{}
	tele, _ := gatedTelemetry(t, root, logs)

	pending := tele.close(5 * time.Second)
	if pending != nil {
		t.Fatal("drained writer reported as pending")
	}
	if tryOwnRepo(t, root) {
		t.Fatal("lock was free before it was released")
	}
	releaseOwnership(context.Background(), tele.logger, lock, pending, time.Minute)
	if !tryOwnRepo(t, root) {
		t.Fatal("lock still held after a synchronous release")
	}
	if out := logText(logs); strings.Contains(out, telemetryCutShortMessage) || strings.Contains(out, telemetryLateMessage) {
		t.Errorf("graceful shutdown reported a slow writer:\n%s", out)
	}
}

func TestShutdownWithoutTelemetryReleasesLock(t *testing.T) {
	root := t.TempDir()
	lock := ownRepo(t, root)
	var tele *telemetry
	pending := tele.close(time.Second)
	if pending != nil {
		t.Fatal("nil telemetry reported a pending writer")
	}
	releaseOwnership(context.Background(), discardLogger(), lock, pending, time.Minute)
	if !tryOwnRepo(t, root) {
		t.Fatal("lock still held without telemetry")
	}
	releaseOwnership(context.Background(), discardLogger(), nil, nil, time.Minute)
}

func TestShutdownForcedDuringFinalTelemetryWait(t *testing.T) {
	root := t.TempDir()
	lock := ownRepo(t, root)
	logs := &syncBuffer{}
	tele, gate := gatedTelemetry(t, root, logs)
	gate.arm()
	pending := tele.close(0)
	if pending == nil {
		t.Fatal("blocked writer reported as drained")
	}

	c := shutdown.New(context.Background())
	c.Stop()
	returned := make(chan struct{})
	go func() {
		releaseOwnership(c.Execution(), tele.logger, lock, pending, time.Minute)
		close(returned)
	}()
	select {
	case <-returned:
		t.Fatal("the first signal ended the final wait")
	case <-time.After(20 * time.Millisecond):
	}
	c.Force()
	waitDone(t, returned)
	if !strings.Contains(logText(logs), telemetryCutShortMessage) {
		t.Errorf("cut telemetry not reported:\n%s", logText(logs))
	}
	if tryOwnRepo(t, root) {
		t.Error("a forced stop released the lock while the writer was running")
	}
	gate.open()
	waitFor(t, "lock released after the writer finished", func() bool { return tryOwnRepo(t, root) })
}

func TestArchiveCommandWaitsForLateTelemetry(t *testing.T) {
	h := newArchiveHarness(t)
	h.deliver = func(context.Context, int, []string, release.FeatureArchiveRunner) (release.FeatureArchiveResult, error) {
		return release.FeatureArchiveResult{Kind: release.FeatureArchiveNoWork}, nil
	}
	var tele *telemetry
	h.env.open = func(context.Context, *slog.Logger, string, *config.Config, *store.RepoLock) (featureArchiveSession, error) {
		var gate *snapshotGate
		tele, gate = gatedTelemetry(t, h.root, &syncBuffer{})
		gate.arm()
		return featureArchiveSession{authority: h, run: h.runner, close: func() *store.Writer {
			pending := tele.close(0)
			gate.open()
			return pending
		}}, nil
	}
	if code := h.run(archiveRequest{feature: 7}); code != exitOK {
		t.Fatalf("exit = %d:\n%s", code, h.out.String())
	}
	if out := h.out.String(); !strings.Contains(out, telemetryLateMessage) || strings.Contains(out, telemetryCutShortMessage) {
		t.Errorf("late telemetry not reported:\n%s", out)
	}
	if st, ok := tele.w.State(); !ok || st.Status != store.ProcessStopped {
		t.Errorf("the command returned before the stopped state: %+v", st)
	}
	h.assertLockReleased()
}
