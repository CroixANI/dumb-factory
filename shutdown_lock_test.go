package main

import (
	"io"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"dumb-factory/internal/store"
)

// snapshotGate holds the real telemetry writer inside its OnSnapshot callback,
// the way a stuck dashboard or storage write would. The callback blocks only
// once the test arms the gate, so startup is not affected.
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

// gatedTelemetry starts a real writer over root whose snapshot callback the
// returned gate can block, wrapped as the process telemetry. It is closed on
// cleanup after the gate is opened, so a failing test cannot hang.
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

// ownRepo takes the real repository lock for o/r under root.
func ownRepo(t *testing.T, root string) *store.RepoLock {
	t.Helper()
	lock, code := acquireOwnership(discardLogger(), io.Discard, time.Now, stateRootFunc(root), "o", "r")
	if lock == nil || code != exitOK {
		t.Fatalf("acquire = %v, %d", lock, code)
	}
	return lock
}

// tryOwnRepo reports whether another invocation could take the lock now, and
// checks that a refusal is a contention failure.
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

// TestShutdownKeepsLockWhileWriterDrainBlocked checks that a telemetry close
// that times out (or is already canceled) stays bounded but does not unlock
// the repository while the writer is still writing, that the lock is released
// once the writer finishes, and that a restart then recovers the run the first
// process left unfinished.
func TestShutdownKeepsLockWhileWriterDrainBlocked(t *testing.T) {
	for name, timeout := range map[string]time.Duration{"timeout": 20 * time.Millisecond, "canceled": 0} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			lock := ownRepo(t, root)
			logs := &syncBuffer{}
			tele, gate := gatedTelemetry(t, root, logs)

			// The writer blocks in its snapshot callback while it applies the run.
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

			// The shutdown path returns promptly and hands the lock to a waiter.
			returned := make(chan struct{})
			go func() {
				releaseOwnership(tele.logger, lock, pending)
				close(returned)
			}()
			select {
			case <-returned:
			case <-time.After(5 * time.Second):
				t.Fatal("releaseOwnership blocked on the stuck writer: shutdown is unbounded")
			}
			if !strings.Contains(logText(logs), "repository lock stays held until the telemetry writer finishes") {
				t.Errorf("handoff not reported:\n%s", logText(logs))
			}
			if tryOwnRepo(t, root) {
				t.Fatal("repository lock was released while the telemetry writer was still draining")
			}

			// Once the writer finishes, the waiter releases the lock.
			gate.open()
			waitFor(t, "lock released after the writer finished", func() bool { return tryOwnRepo(t, root) })
			if st, ok := tele.w.State(); !ok || st.Status != store.ProcessStopped {
				t.Errorf("lock released before the writer published the stopped state: %+v", st)
			}
			if strings.Contains(logText(logs), "failed to release repository lock") {
				t.Errorf("release failed:\n%s", logText(logs))
			}

			// A restart recovers the run the first process never finished.
			logs = &syncBuffer{}
			again := startTelemetry(slog.New(slog.NewTextHandler(logs, nil)), stateRootFunc(root), "o", "r", 1, "", time.Now, nil)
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

// TestShutdownReleasesLockSynchronouslyAfterDrain checks the graceful path:
// when the writer drained within its timeout, close returns no pending writer
// and the lock is free as soon as releaseOwnership returns.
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
	releaseOwnership(tele.logger, lock, pending)
	if !tryOwnRepo(t, root) {
		t.Fatal("lock still held after a synchronous release")
	}
	if out := logText(logs); strings.Contains(out, "stays held") {
		t.Errorf("graceful shutdown handed off the lock:\n%s", out)
	}
}

// TestShutdownWithoutTelemetryReleasesLock checks that a factory running
// without telemetry releases the lock at once, and that a nil lock is safe.
func TestShutdownWithoutTelemetryReleasesLock(t *testing.T) {
	root := t.TempDir()
	lock := ownRepo(t, root)
	var tele *telemetry
	pending := tele.close(time.Second)
	if pending != nil {
		t.Fatal("nil telemetry reported a pending writer")
	}
	releaseOwnership(discardLogger(), lock, pending)
	if !tryOwnRepo(t, root) {
		t.Fatal("lock still held without telemetry")
	}
	releaseOwnership(discardLogger(), nil, nil)
}
