package store

import (
	"context"
	"errors"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	return c.now
}

type fakeTicker struct {
	c        chan time.Time
	interval time.Duration
	onStop   func()
	mu       sync.Mutex
	stopped  bool
}

func (f *fakeTicker) C() <-chan time.Time { return f.c }

func (f *fakeTicker) Stop() {
	f.mu.Lock()
	f.stopped = true
	f.mu.Unlock()
	if f.onStop != nil {
		f.onStop()
	}
}

func (f *fakeTicker) isStopped() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.stopped
}

func (f *fakeTicker) tick(t *testing.T, at time.Time) {
	t.Helper()
	select {
	case f.c <- at:
	case <-time.After(5 * time.Second):
		t.Fatal("writer did not receive heartbeat tick")
	}
}

type heartbeatHarness struct {
	w         *Writer
	be        *fakeBackend
	clock     *fakeClock
	ticker    *fakeTicker
	ws        *warnings
	snapMu    sync.Mutex
	snapCalls int
	lastSnap  *Snapshot
}

func (h *heartbeatHarness) lastSnapshot() *Snapshot {
	h.snapMu.Lock()
	defer h.snapMu.Unlock()
	return h.lastSnap
}

func newHeartbeatWriter(t *testing.T, slots int) *heartbeatHarness {
	t.Helper()
	return newHeartbeatWriterWith(t, slots, nil)
}

func newHeartbeatWriterWith(t *testing.T, slots int, onDrain func(DrainReport)) *heartbeatHarness {
	t.Helper()
	h := &heartbeatHarness{be: newFakeBackend(), clock: &fakeClock{now: t0}}
	h.ticker = &fakeTicker{c: make(chan time.Time), onStop: func() {
		h.be.set(func(f *fakeBackend) { f.ops = append(f.ops, "ticker:stop") })
	}}
	tickerReady := make(chan struct{})
	h.w, h.ws = newFakeWriter(t, h.be, WriterOptions{
		OnDrain:    onDrain,
		Now:        h.clock.Now,
		Repository: "owner/repo",
		PID:        4242,
		Slots:      slots,
		NewTicker: func(d time.Duration) Ticker {
			h.ticker.interval = d
			close(tickerReady)
			return h.ticker
		},
		OnSnapshot: func(s *Snapshot) {
			h.snapMu.Lock()
			h.snapCalls++
			h.lastSnap = s
			h.snapMu.Unlock()
		},
	})
	<-tickerReady
	return h
}

func (h *heartbeatHarness) snapshots() int {
	h.snapMu.Lock()
	defer h.snapMu.Unlock()
	return h.snapCalls
}

func (h *heartbeatHarness) states() []FactoryState {
	h.be.mu.Lock()
	defer h.be.mu.Unlock()
	return append([]FactoryState(nil), h.be.states...)
}

func (h *heartbeatHarness) ops() []string {
	h.be.mu.Lock()
	defer h.be.mu.Unlock()
	return append([]string(nil), h.be.ops...)
}

func (h *heartbeatHarness) waitState(t *testing.T, n int, cond func(FactoryState) bool) FactoryState {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		st := h.states()
		if len(st) >= n && (cond == nil || cond(st[len(st)-1])) {
			return st[len(st)-1]
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for state #%d; have %+v", n, st)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestHeartbeatStartupPublishesImmediately(t *testing.T) {
	h := newHeartbeatWriter(t, 2)
	if h.ticker.interval != DefaultHeartbeatInterval {
		t.Errorf("interval = %v, want %v", h.ticker.interval, DefaultHeartbeatInterval)
	}
	st := h.waitState(t, 1, nil)
	if st.SchemaVersion != StateSchemaVersion || st.Repository != "owner/repo" || st.PID != 4242 ||
		st.Status != ProcessRunning || st.Slots != 2 || st.BusySlots != 0 ||
		!st.StartedAt.Equal(t0) || !st.HeartbeatAt.Equal(t0) {
		t.Fatalf("initial state = %+v", st)
	}
	if len(st.SlotActivity) != 2 || st.SlotActivity[0] != (SlotState{Slot: 1}) || st.SlotActivity[1] != (SlotState{Slot: 2}) {
		t.Errorf("slot activity = %+v", st.SlotActivity)
	}
	if h.snapshots() != 1 {
		t.Errorf("initial snapshot callbacks = %d, want 1", h.snapshots())
	}
}

func TestHeartbeatIdleTicksOnlyRefreshState(t *testing.T) {
	h := newHeartbeatWriter(t, 1)
	h.waitState(t, 1, nil)
	for i := 2; i <= 4; i++ {
		at := h.clock.Advance(DefaultHeartbeatInterval)
		h.ticker.tick(t, at)
		st := h.waitState(t, i, nil)
		if !st.HeartbeatAt.Equal(at) || st.Status != ProcessRunning || !st.StartedAt.Equal(t0) {
			t.Fatalf("heartbeat %d = %+v, want heartbeat_at %v", i, st, at)
		}
	}
	if h.snapshots() != 1 {
		t.Errorf("heartbeat ticks triggered %d snapshot callbacks, want only the initial one", h.snapshots())
	}
	if got := strings.Join(h.ops(), ","); got != "tasks:written,daily:written,state:running,state:running,state:running,state:running" {
		t.Errorf("ops = %s", got)
	}
}

func TestHeartbeatBusySlots(t *testing.T) {
	h := newHeartbeatWriter(t, 3)
	h.waitState(t, 1, nil)

	r, err := h.w.Begin(RunSummary{Kind: KindIssue, IssueNumber: 99, Slot: 2, Stage: StageCoding})
	if err != nil {
		t.Fatal(err)
	}
	st := h.waitState(t, 2, func(s FactoryState) bool { return s.BusySlots == 1 })
	slot := st.SlotActivity[1]
	if !slot.Busy || slot.RunID != r.RunID || slot.IssueNumber != 99 || slot.Stage != StageCoding ||
		slot.StartedAt == nil || slot.StageSince == nil || !slot.StageSince.Equal(t0) {
		t.Fatalf("busy slot = %+v", slot)
	}
	if st.SlotActivity[0].Busy || st.SlotActivity[2].Busy {
		t.Errorf("idle slots reported busy: %+v", st.SlotActivity)
	}

	h.clock.Advance(time.Second)
	a, err := h.w.Begin(RunSummary{Kind: KindArchive, ArchiveChange: "chg", Slot: 3, Stage: StageArchiving})
	if err != nil {
		t.Fatal(err)
	}
	h.clock.Advance(time.Second)
	r.Stage = StageWaitingMerge
	r.Steps = []Step{{Role: "coding", Provider: "claude"}, {Role: "host"}}
	h.w.Update(r, &Event{Type: EventStage, Stage: StageWaitingMerge})
	st = h.waitState(t, 3, func(s FactoryState) bool {
		return s.BusySlots == 2 && s.SlotActivity[1].Stage == StageWaitingMerge
	})
	if p := st.SlotActivity[1].Provider; p != "claude" {
		t.Errorf("provider = %q, want claude", p)
	}
	if s := st.SlotActivity[1].StageSince; s == nil || !s.Equal(t0.Add(2*time.Second)) {
		t.Errorf("stage_since = %v", s)
	}
	if s := st.SlotActivity[2]; s.Kind != KindArchive || s.ArchiveChange != "chg" || s.RunID != a.RunID {
		t.Errorf("archive slot = %+v", s)
	}

	waitFor(t, h.w, "two active runs", func(s *Snapshot) bool { return len(s.Active) == 2 })
	snaps, events := h.snapshots(), len(h.be.eventTypes(r.RunID))
	before := len(h.states())
	at := h.clock.Advance(DefaultHeartbeatInterval)
	h.ticker.tick(t, at)
	st = h.waitState(t, before+1, nil)
	if !st.HeartbeatAt.Equal(at) || st.BusySlots != 2 || st.SlotActivity[1].RunID != r.RunID {
		t.Errorf("heartbeat while busy = %+v", st)
	}
	if h.snapshots() != snaps || len(h.be.eventTypes(r.RunID)) != events {
		t.Errorf("heartbeat touched history or snapshots: callbacks %d->%d events %d->%d",
			snaps, h.snapshots(), events, len(h.be.eventTypes(r.RunID)))
	}
}

func TestHeartbeatProgressDoesNotRewriteState(t *testing.T) {
	h := newHeartbeatWriter(t, 1)
	r, err := h.w.Begin(RunSummary{Slot: 1, Stage: StageCoding})
	if err != nil {
		t.Fatal(err)
	}
	h.waitState(t, 2, func(s FactoryState) bool { return s.BusySlots == 1 })
	h.w.Progress(r.RunID, "thinking", 2)
	waitFor(t, h.w, "progress", func(s *Snapshot) bool { return len(s.Active) == 1 && s.Active[0].CurrentTurn == 2 })
	if n := len(h.states()); n != 2 {
		t.Errorf("progress wrote state.json: %d writes, want 2", n)
	}
}

func TestHeartbeatWriteFailures(t *testing.T) {
	h := newHeartbeatWriter(t, 1)
	h.waitState(t, 1, nil)
	h.be.set(func(f *fakeBackend) { f.failState = errors.New("disk full") })

	for i := 0; i < 3; i++ {
		h.ticker.tick(t, h.clock.Advance(DefaultHeartbeatInterval))
	}
	r, err := h.w.Begin(RunSummary{Slot: 1, IssueNumber: 10, Stage: StageWaitingMerge, PRURL: "https://github.com/o/r/pull/42"})
	if err != nil {
		t.Fatal(err)
	}
	released := h.clock.Advance(time.Second)
	r.SlotTransitions = []SlotTransition{{Time: released, Slot: 0}}
	h.w.Update(r, nil)
	worker, err := h.w.Begin(RunSummary{Slot: 1, IssueNumber: 12, Stage: StageCoding})
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, h.w, "slot reused despite state failures", func(s *Snapshot) bool {
		return len(s.Active) == 1 && len(s.Waiting) == 1 && s.Health.StorageErrors >= 3 && s.Health.LastError == "disk full"
	})
	if n := h.ws.matching("state.json write failed"); n != 1 {
		t.Errorf("failure warnings = %d, want 1 per streak: %v", n, h.ws.list)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		st, ok := h.w.State()
		if ok && st.BusySlots == 1 && len(st.Waiting) == 1 && st.SlotActivity[0].RunID == worker.RunID {
			st.Waiting[0].PRURL = "changed"
			fresh, _ := h.w.State()
			if fresh.Waiting[0].PRURL != r.PRURL {
				t.Fatal("waiting PR aliased by caller")
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("in-memory state = %+v, %v", st, ok)
		}
		time.Sleep(time.Millisecond)
	}

	h.be.set(func(f *fakeBackend) { f.failState = nil })
	at := h.clock.Advance(DefaultHeartbeatInterval)
	h.ticker.tick(t, at)
	st := h.waitState(t, 2, func(s FactoryState) bool { return s.HeartbeatAt.Equal(at) })
	want := WaitingPR{RunID: r.RunID, IssueNumber: 10, PRURL: r.PRURL, Stage: StageWaitingMerge, WaitingSince: released}
	if st.BusySlots != 1 || st.SlotActivity[0].RunID != worker.RunID || len(st.Waiting) != 1 || st.Waiting[0] != want {
		t.Errorf("recovered state = %+v", st)
	}
	deadline = time.Now().Add(5 * time.Second)
	for h.ws.matching("state.json recovered") == 0 {
		if time.Now().After(deadline) {
			t.Fatalf("no recovery warning: %v", h.ws.list)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestHeartbeatIdleWriteFailureUpdatesHealth(t *testing.T) {
	h := newHeartbeatWriter(t, 1)
	h.waitState(t, 1, nil)
	h.be.set(func(f *fakeBackend) { f.failState = errors.New("disk full") })
	h.ticker.tick(t, h.clock.Advance(DefaultHeartbeatInterval))
	waitFor(t, h.w, "idle state failure in health", func(s *Snapshot) bool {
		return s.Health.StorageErrors == 1 && s.Health.LastError == "disk full"
	})
	if h.snapshots() != 1 {
		t.Errorf("failed heartbeat triggered %d snapshot callbacks, want only the initial one", h.snapshots())
	}
}

func TestHeartbeatShutdownOrder(t *testing.T) {
	h := newHeartbeatWriter(t, 2)
	h.waitState(t, 1, nil)

	gate := make(chan struct{})
	h.be.set(func(f *fakeBackend) { f.gate = gate })
	r, err := h.w.Begin(RunSummary{Slot: 1, Stage: StageCoding})
	if err != nil {
		t.Fatal(err)
	}
	now := h.clock.Advance(time.Second)
	r.Status, r.Stage, r.FinishedAt = StatusSucceeded, StageCompleted, &now
	h.w.Update(r, &Event{Type: EventStage, Stage: StageCompleted, Status: StatusSucceeded})

	closed := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		closed <- h.w.Close(ctx)
	}()
	for !h.w.isClosed() {
		time.Sleep(time.Millisecond)
	}
	close(gate)
	if err := <-closed; err != nil {
		t.Fatalf("Close: %v", err)
	}
	if !h.ticker.isStopped() {
		t.Error("ticker not stopped")
	}

	ops := h.ops()
	if ops[len(ops)-1] != "state:stopped" {
		t.Fatalf("last op = %q, want stopped state; ops %v", ops[len(ops)-1], ops)
	}
	stopAt, lastSummary := -1, -1
	for i, op := range ops {
		switch {
		case op == "ticker:stop":
			stopAt = i
		case strings.HasPrefix(op, "summary:"):
			lastSummary = i
		}
	}
	if stopAt < 0 || lastSummary < 0 || ops[lastSummary] != "summary:succeeded" {
		t.Fatalf("want ticker stop and drained run updates; ops %v", ops)
	}
	if stopAt > lastSummary {
		t.Errorf("ticker stopped after draining updates: %v", ops)
	}
	for _, op := range ops[stopAt+1 : len(ops)-1] {
		if op == "state:running" {
			t.Errorf("running state written after ticker stop: %v", ops)
		}
	}
	final := h.states()[len(h.states())-1]
	if final.Status != ProcessStopped || final.BusySlots != 0 || len(final.SlotActivity) != 2 {
		t.Errorf("stopped state = %+v", final)
	}
	if strings.Count(strings.Join(ops, ","), "state:stopped") != 1 {
		t.Errorf("stopped state written more than once: %v", ops)
	}
	n := len(ops)
	closeWriter(t, h.w)
	if len(h.ops()) != n {
		t.Errorf("second Close wrote more: %v", h.ops())
	}
}

func TestHeartbeatStoppedStateWriteFailure(t *testing.T) {
	h := newHeartbeatWriter(t, 1)
	h.waitState(t, 1, nil)
	h.be.set(func(f *fakeBackend) { f.failState = errors.New("read-only") })
	closeWriter(t, h.w)
	if st, ok := h.w.State(); !ok || st.Status != ProcessStopped {
		t.Errorf("in-memory state = %+v", st)
	}
	if h.ws.matching("read-only") != 1 {
		t.Errorf("warnings = %v", h.ws.list)
	}
}

func TestWriterStateFileOnDisk(t *testing.T) {
	s, _ := openTest(t)
	clock := &fakeClock{now: t0}
	w, err := NewWriter(s, Recovery{}, WriterOptions{Now: clock.Now, Repository: "o/r", Slots: 1})
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		st, err := s.ReadState()
		if err == nil {
			if st.Status != ProcessRunning || st.PID != os.Getpid() || st.Repository != "o/r" {
				t.Fatalf("state = %+v", st)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("state.json not written: %v", err)
		}
		time.Sleep(time.Millisecond)
	}
	checkPerm(t, s.StatePath(), FilePerm)
	closeWriter(t, w)
	st, err := s.ReadState()
	if err != nil || st.Status != ProcessStopped || st.SchemaVersion != StateSchemaVersion {
		t.Fatalf("stopped state = %+v, %v", st, err)
	}
}

func TestReadStateRejectsBadFiles(t *testing.T) {
	s, _ := openTest(t)
	if _, err := s.ReadState(); err == nil {
		t.Error("missing state.json accepted")
	}
	for _, data := range []string{
		"{not json", `{"schema_version": 99}`, `{}`, `{"schema_version": 0}`,
		`{"schema_version": 99, "repository": "o/r"}`, `{"schema_version": 1, "repository": "o/r", "slots": "many"}`,
	} {
		if err := WriteFileAtomic(s.StatePath(), []byte(data)); err != nil {
			t.Fatal(err)
		}
		if st, err := s.ReadState(); err == nil || !reflect.DeepEqual(st, FactoryState{}) {
			t.Errorf("ReadState of %q = %+v, %v; want an empty state and an error", data, st, err)
		}
	}
}

func TestBuildStateExtraAndUnnumberedSlots(t *testing.T) {
	active := []RunSummary{
		{RunID: "a", Slot: 0, StartedAt: t0},
		{RunID: "b", Slot: 1, StartedAt: t0},
		{RunID: "c", Slot: 1, StartedAt: t0.Add(time.Second)},
		{RunID: "d", Slot: 3, StartedAt: t0},
	}
	st := buildState(FactoryState{Slots: 2}, &Snapshot{Active: active}, nil)
	var got []string
	for _, s := range st.SlotActivity {
		got = append(got, s.RunID)
	}
	if strings.Join(got, ",") != "a,b,,d" || st.BusySlots != 3 {
		t.Errorf("slots = %q busy %d", got, st.BusySlots)
	}
}

func TestBuildStateClampsNegativeSlotsAndOmitsZeroStart(t *testing.T) {
	st := buildState(FactoryState{Slots: -3}, &Snapshot{}, nil)
	if st.Slots != 0 || len(st.SlotActivity) != 0 || st.BusySlots != 0 {
		t.Errorf("negative slots = %+v", st)
	}
	st = buildState(FactoryState{Slots: -1}, &Snapshot{Active: []RunSummary{{RunID: "a", Slot: 0}}}, nil)
	if len(st.SlotActivity) != 1 || st.SlotActivity[0].StartedAt != nil || st.SlotActivity[0].StageSince != nil {
		t.Errorf("zero start = %+v", st.SlotActivity)
	}
}
