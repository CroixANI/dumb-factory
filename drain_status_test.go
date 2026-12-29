package main

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"dumb-factory/internal/factory"
	"dumb-factory/internal/github"
	"dumb-factory/internal/readypr"
	"dumb-factory/internal/shutdown"
	"dumb-factory/internal/store"
)

type syncClock struct {
	mu sync.Mutex
	at time.Time
}

func (c *syncClock) set(at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at = at
}

func (c *syncClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

func (c *syncClock) advance(d time.Duration) time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at = c.at.Add(d)
	return c.at
}

func (e *teleEnv) state(what string, cond func(store.FactoryState) bool) store.FactoryState {
	e.t.Helper()
	var st store.FactoryState
	waitFor(e.t, what, func() bool {
		st, _ = e.store().ReadState()
		return cond(st)
	})
	return st
}

func TestFirstSignalPublishesDrainingUntilTheWorkersStop(t *testing.T) {
	mu := &syncClock{}
	mu.set(time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC))
	env := startTeleEnvAt(t, t.TempDir(), 3, mu.now)
	controller := shutdown.New(context.Background())
	defer env.tele.drainOnShutdown(controller.Execution())()
	coding, reviewing := env.beginIssueRun(1, 7), env.beginIssueRun(3, 9)
	env.state("two busy slots", func(st store.FactoryState) bool { return st.Status == store.ProcessRunning && st.BusySlots == 2 })

	signal := mu.advance(time.Second)
	controller.Stop()
	st := env.state("draining state", func(st store.FactoryState) bool { return st.Status == store.ProcessDraining })
	if st.DrainingSince == nil || !st.DrainingSince.Equal(signal) || st.BusySlots != 2 {
		t.Fatalf("draining state = %+v", st)
	}
	if snap := env.tele.w.Snapshot(); snap.Status != store.ProcessDraining || len(snap.Active) != 2 {
		t.Errorf("draining snapshot = %+v", snap)
	}
	waitFor(t, "drain start log", func() bool { return strings.Contains(logText(env.logs), drainStartedMessage) })
	logs := logText(env.logs)
	if !strings.Contains(logs, `busy_slots=2 running="slot 1: issue #7 stage preparing_worktree; slot 3: issue #9 stage preparing_worktree"`) {
		t.Errorf("drain start log does not name the running work:\n%s", logs)
	}

	for i := 0; i < 30; i++ {
		at := mu.advance(time.Minute)
		env.ticker.ch <- at
		env.state("heartbeat during the drain", func(st store.FactoryState) bool {
			return st.HeartbeatAt.Equal(at) && st.Status == store.ProcessDraining && st.BusySlots == 2
		})
	}

	env.finishRun(coding, store.StatusSucceeded, store.StageCompleted)
	env.state("one slot left", func(st store.FactoryState) bool { return st.BusySlots == 1 })
	waitFor(t, "slot finished log", func() bool { return strings.Contains(logText(env.logs), drainSlotDoneMessage) })
	logs = logText(env.logs)
	if !strings.Contains(logs, `slot=1 finished="slot 1: issue #7 stage preparing_worktree" busy_slots=1 running="slot 3: issue #9 stage preparing_worktree"`) {
		t.Errorf("slot finished log:\n%s", logs)
	}

	env.finishRun(reviewing, store.StatusInterrupted, "")
	env.tele.close(5 * time.Second)
	final, err := env.store().ReadState()
	if err != nil || final.Status != store.ProcessStopped || final.BusySlots != 0 || final.DrainingSince == nil || !final.DrainingSince.Equal(signal) {
		t.Fatalf("final state = %+v, %v", final, err)
	}
	if got := strings.Count(logText(env.logs), drainStartedMessage); got != 1 {
		t.Errorf("drain start logged %d times", got)
	}
}

func TestTelemetryStartsDrainBeforeSchedulingEnds(t *testing.T) {
	controller := shutdown.New(context.Background())
	start := time.Now().UTC()
	env := startTeleEnvAt(t, t.TempDir(), 1, func() time.Time {
		if controller.Scheduling().Err() != nil {
			return start.Add(time.Second)
		}
		return start
	})
	defer env.tele.drainOnShutdown(controller.Execution())()
	controller.Stop()
	st := env.state("draining state", func(st store.FactoryState) bool { return st.Status == store.ProcessDraining })
	if st.DrainingSince == nil || !st.DrainingSince.Equal(start) {
		t.Errorf("draining since %v, want %v before scheduling ended", st.DrainingSince, start)
	}
}

func TestPoolQuarantineStopsFreeSlotTime(t *testing.T) {
	clock := &syncClock{at: time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)}
	env := startTeleEnvMode(t, t.TempDir(), 2, clock.now, true)
	env.beginIssueRun(1, 7)
	env.state("one busy slot", func(st store.FactoryState) bool { return st.BusySlots == 1 })
	p := newTestPool(&fakeGitHub{issues: []int{7}}, 2, false, func(ctx context.Context, _ int, _ github.Issue, _ func(string)) factory.WorkResult {
		clock.advance(time.Second)
		readypr.FromContext(ctx).Quarantine(errors.New("checkout removal failed"))
		clock.advance(30 * time.Second)
		return factory.WorkFailed
	})
	p.MaxOpenIssuePRs = 2
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if result := runPool(ctx, p, env.tele); !result.Failed || ctx.Err() != nil {
		t.Fatalf("quarantine result = %+v, context error = %v", result, ctx.Err())
	}
	env.tele.close(5 * time.Second)
	daily, err := store.ReadDaily(env.store().DailyPath())
	if err != nil {
		t.Fatal(err)
	}
	if len(daily.Days) != 1 || len(daily.Days[0].Hours) != 1 {
		t.Fatalf("expected one recorded hour, got %+v", daily.Days)
	}
	hour := daily.Days[0].Hours[0]
	if hour.WorkingNS != (31*time.Second).Nanoseconds() || len(hour.FreeByReason) != 1 || hour.FreeByReason["no_tasks"] != time.Second.Nanoseconds() {
		t.Errorf("slot time = %+v, want 31s working and 1s free", hour)
	}
}

func TestTelemetryWithoutShutdownControllerNeverDrains(t *testing.T) {
	env := startTeleEnvAt(t, t.TempDir(), 1, nil)
	ctx, cancel := context.WithCancel(context.Background())
	stop := env.tele.drainOnShutdown(ctx)
	cancel()
	stop()
	env.tele.close(5 * time.Second)
	if st, err := env.store().ReadState(); err != nil || st.Status != store.ProcessStopped || st.DrainingSince != nil {
		t.Errorf("state = %+v, %v", st, err)
	}
	var none *telemetry
	none.drainOnShutdown(shutdown.New(context.Background()).Execution())()
}

func TestSecondFactoryReportsTheDrainingOwner(t *testing.T) {
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	root := t.TempDir()
	held, err := store.AcquireRepoLock(root, "a-b", "c")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = held.Release() }()
	s, err := store.Open(root, "a-b", "c")
	if err != nil {
		t.Fatal(err)
	}
	started, since := now.Add(-time.Hour), now.Add(-4*time.Minute)
	if err := s.WriteState(store.FactoryState{
		SchemaVersion: store.StateSchemaVersion, Repository: "a-b/c", PID: 31337, StartedAt: started, HeartbeatAt: now.Add(-5 * time.Second),
		Status: store.ProcessDraining, DrainingSince: &since, Slots: 2, BusySlots: 1, DashboardAddr: "127.0.0.1:8080",
		SlotActivity: []store.SlotState{{Slot: 1, Busy: true, Kind: store.KindIssue, IssueNumber: 7, Provider: "claude", Stage: store.StageReviewing}, {Slot: 2}},
	}); err != nil {
		t.Fatal(err)
	}
	logger, logs := bufLogger()
	var stderr bytes.Buffer
	l, code := acquireOwnership(logger, &stderr, func() time.Time { return now }, func() (string, error) { return root, nil }, "a-b", "c")
	if l != nil || code != exitFailure || !strings.Contains(logs.String(), "already owns this repository") {
		t.Fatalf("second factory = %v, %d: %s", l, code, logs)
	}
	out := stderr.String()
	for _, want := range []string{
		"repository a-b/c is already owned by another local dumb-factory process; exiting.\n",
		"Last observation 5s ago: pid 31337, uptime 59m55s, slots 1/2 busy\n",
		"The owner is stopping since 2026-12-18T11:56:00Z (3m55s before the last observation)",
		"  slot 1: issue #7 provider claude stage reviewing\n",
		"Dashboard: 127.0.0.1:8080\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("report misses %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "Status unavailable") {
		t.Errorf("draining owner reported as unavailable:\n%s", out)
	}
}
