package store

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeBackend records writes in memory and can block or fail them.
type fakeBackend struct {
	mu         sync.Mutex
	gate       chan struct{} // when non-nil, every operation waits on it
	failCreate error
	failWrite  error
	failAppend error
	failState  error
	states     []FactoryState
	ops        []string // ordered log of successful operations
	created    map[string]int
	summaries  map[string]RunSummary
	events     map[string][]Event
	provider   []ProviderEvent
	failProv   error
}

func newFakeBackend() *fakeBackend {
	return &fakeBackend{created: map[string]int{}, summaries: map[string]RunSummary{}, events: map[string][]Event{}}
}

func (f *fakeBackend) wait() {
	f.mu.Lock()
	g := f.gate
	f.mu.Unlock()
	if g != nil {
		<-g
	}
}

func (f *fakeBackend) CreateRunDir(id string) error {
	f.wait()
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failCreate != nil {
		return f.failCreate
	}
	f.created[id]++
	if f.created[id] > 1 {
		return fmt.Errorf("create %s: %w", id, fs.ErrExist)
	}
	return nil
}

func (f *fakeBackend) WriteSummary(r RunSummary) error {
	f.wait()
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failWrite != nil {
		return f.failWrite
	}
	if f.created[r.RunID] == 0 {
		return fmt.Errorf("run %s: %w", r.RunID, fs.ErrNotExist)
	}
	f.summaries[r.RunID] = cloneSummary(r)
	f.ops = append(f.ops, "summary:"+string(r.Status))
	return nil
}

func (f *fakeBackend) AppendEvent(id string, e Event) error {
	f.wait()
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failAppend != nil {
		return f.failAppend
	}
	f.events[id] = append(f.events[id], e)
	f.ops = append(f.ops, "event:"+e.Type)
	return nil
}

// WriteState ignores the gate so blocked run writes stay the only stall.
func (f *fakeBackend) WriteState(st FactoryState) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failState != nil {
		return f.failState
	}
	f.states = append(f.states, st)
	f.ops = append(f.ops, "state:"+string(st.Status))
	return nil
}

func (f *fakeBackend) AppendProviderEvent(e ProviderEvent) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failProv != nil {
		return f.failProv
	}
	f.provider = append(f.provider, e)
	return nil
}

func (f *fakeBackend) set(fn func(f *fakeBackend)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(f)
}

func (f *fakeBackend) summary(id string) (RunSummary, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, ok := f.summaries[id]
	return r, ok
}

func (f *fakeBackend) eventTypes(id string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, e := range f.events[id] {
		out = append(out, e.Type)
	}
	return out
}

// warnings collects writer warnings safely.
type warnings struct {
	mu   sync.Mutex
	list []string
}

func (w *warnings) add(err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.list = append(w.list, err.Error())
}

func (w *warnings) matching(sub string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := 0
	for _, s := range w.list {
		if strings.Contains(s, sub) {
			n++
		}
	}
	return n
}

func fixedClock() func() time.Time {
	var mu sync.Mutex
	now := t0
	return func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		now = now.Add(time.Millisecond)
		return now
	}
}

func newFakeWriter(t *testing.T, be *fakeBackend, opts WriterOptions) (*Writer, *warnings) {
	t.Helper()
	s, _ := openTest(t)
	ws := &warnings{}
	opts.Warn = ws.add
	if opts.Now == nil {
		opts.Now = fixedClock()
	}
	w := newWriter(s, be, nil, nil, opts)
	t.Cleanup(func() {
		be.set(func(f *fakeBackend) {
			if f.gate != nil {
				select {
				case <-f.gate:
				default:
					close(f.gate)
				}
			}
		})
		_ = w.Close(context.Background())
	})
	return w, ws
}

func waitFor(t *testing.T, w *Writer, what string, cond func(*Snapshot) bool) *Snapshot {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		s := w.Snapshot()
		if cond(s) {
			return s
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s; last snapshot %+v", what, s)
		}
		time.Sleep(time.Millisecond)
	}
}

func closeWriter(t *testing.T, w *Writer) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := w.Close(ctx); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

func TestWriterPersistsRunAndPublishesSnapshots(t *testing.T) {
	s, _ := openTest(t)
	ws := &warnings{}
	w, err := NewWriter(s, Recovery{}, WriterOptions{Now: fixedClock(), Warn: ws.add})
	if err != nil {
		t.Fatal(err)
	}
	initial := w.Snapshot()
	if initial == nil || len(initial.Active) != 0 || initial.Aggregates.Runs.Total != 0 {
		t.Fatalf("initial snapshot = %+v", initial)
	}

	r, err := w.Begin(RunSummary{Kind: KindIssue, IssueNumber: 97, Slot: 2, BlueprintID: BlueprintIssue, Stage: StageCoding})
	if err != nil {
		t.Fatal(err)
	}
	if r.RunID == "" || r.Status != StatusRunning || r.SchemaVersion != SchemaVersion || r.StartedAt.IsZero() {
		t.Fatalf("Begin = %+v", r)
	}
	waitFor(t, w, "active run", func(s *Snapshot) bool { return len(s.Active) == 1 })

	w.Progress(r.RunID, "editing writer.go", 3)
	waitFor(t, w, "progress", func(s *Snapshot) bool {
		return len(s.Active) == 1 && s.Active[0].CurrentTurn == 3
	})

	st := Step{Role: "coding", Provider: "claude", Model: "opus", DurationMS: 1500, CostUSD: ptr(0.25), InputTokens: ptr(int64(10))}
	r.Steps = append(r.Steps, st)
	if !w.Update(r, &Event{Type: EventStep, Step: &st}) {
		t.Fatal("Update dropped")
	}
	// The progress note survives a summary update in the same stage.
	snap := waitFor(t, w, "step", func(s *Snapshot) bool { return s.Aggregates.Usage.Steps == 1 })
	if snap.Active[0].ProgressNote != "editing writer.go" {
		t.Errorf("progress note lost: %+v", snap.Active[0])
	}

	now := t0.Add(time.Hour)
	r.Status, r.Stage, r.FinishedAt = StatusSucceeded, StageCompleted, &now
	w.Update(r, &Event{Type: EventStage, Stage: StageCompleted, Status: StatusSucceeded})
	closeWriter(t, w)

	final := w.Snapshot()
	if len(final.Active) != 0 || len(final.Recent) != 1 || final.Recent[0].RunID != r.RunID {
		t.Fatalf("final snapshot = %+v", final)
	}
	if final.Aggregates.Runs.Succeeded != 1 || *final.Aggregates.Usage.CostUSD.Total != 0.25 {
		t.Errorf("final aggregates = %+v", final.Aggregates)
	}

	got, err := s.ReadSummary(r.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != StatusSucceeded || len(got.Steps) != 1 || got.IssueNumber != 97 {
		t.Errorf("stored summary = %+v", got)
	}
	log, err := s.ReadEvents(r.RunID)
	if err != nil {
		t.Fatal(err)
	}
	var types []string
	for _, e := range log.Events {
		types = append(types, e.Type)
	}
	if want := "stage,progress,step,stage"; strings.Join(types, ",") != want {
		t.Errorf("events = %v, want %s", types, want)
	}
	if ws.matching("") != 0 {
		t.Errorf("unexpected warnings: %v", ws.list)
	}
	checkPerm(t, filepath.Join(s.Dir(), RunsDirName, r.RunID), DirPerm)

	// Updates after Close are rejected without blocking.
	if w.Update(r, nil) {
		t.Error("Update after Close accepted")
	}
	if _, err := w.Begin(RunSummary{}); !errors.Is(err, ErrWriterClosed) {
		t.Errorf("Begin after Close = %v", err)
	}
	w.Progress(r.RunID, "late", 9)
	if err := w.Close(context.Background()); err != nil {
		t.Errorf("second Close: %v", err)
	}
}

func TestWriterConcurrentSlots(t *testing.T) {
	s, _ := openTest(t)
	w, err := NewWriter(s, Recovery{}, WriterOptions{QueueSize: 4096})
	if err != nil {
		t.Fatal(err)
	}
	const slots, retries = 8, 3
	var wg sync.WaitGroup
	ids := make(chan string, slots*retries)
	for slot := 1; slot <= slots; slot++ {
		wg.Add(1)
		go func(slot int) {
			defer wg.Done()
			for attempt := 0; attempt < retries; attempt++ {
				r, err := w.Begin(RunSummary{Slot: slot, IssueNumber: 1, Stage: StageCoding})
				if err != nil {
					t.Error(err)
					return
				}
				ids <- r.RunID
				for turn := 1; turn <= 20; turn++ {
					w.Progress(r.RunID, "working", turn)
				}
				st := Step{Role: "coding", Provider: "claude", DurationMS: 10, CostUSD: ptr(1.0)}
				r.Steps = append(r.Steps, st)
				w.Update(r, &Event{Type: EventStep, Step: &st})
				r.Status, r.Stage = StatusSucceeded, StageCompleted
				w.Update(r, &Event{Type: EventStage, Stage: StageCompleted})
				_ = w.Snapshot()
			}
		}(slot)
	}
	wg.Wait()
	closeWriter(t, w)
	close(ids)

	seen := map[string]bool{}
	for id := range ids {
		if seen[id] {
			t.Errorf("duplicate run id %s", id)
		}
		seen[id] = true
		got, err := s.ReadSummary(id)
		if err != nil || got.Status != StatusSucceeded {
			t.Errorf("run %s = %+v, %v", id, got, err)
		}
	}
	agg := w.Snapshot().Aggregates
	if agg.Runs.Total != slots*retries || agg.Runs.Succeeded != slots*retries {
		t.Errorf("runs = %+v", agg.Runs)
	}
	if agg.Usage.Steps != slots*retries || *agg.Usage.CostUSD.Total != slots*retries {
		t.Errorf("usage = %+v", agg.Usage)
	}
}

func TestWriterOverloadNeverBlocksWorkers(t *testing.T) {
	be := newFakeBackend()
	be.gate = make(chan struct{})
	w, ws := newFakeWriter(t, be, WriterOptions{QueueSize: 2})

	done := make(chan RunSummary)
	go func() {
		r, err := w.Begin(RunSummary{Slot: 1, Stage: StageCoding})
		if err != nil {
			t.Error(err)
		}
		for i := 0; i < 100; i++ {
			r.Summary = fmt.Sprint("update ", i)
			w.Update(r, &Event{Type: EventStage, Stage: StageCoding})
			w.Progress(r.RunID, "busy", i)
		}
		done <- r
	}()
	var r RunSummary
	select {
	case r = <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("workers stalled on blocked storage")
	}

	be.set(func(f *fakeBackend) { close(f.gate); f.gate = nil })
	r.Summary = "final"
	// The queue may still be draining; retry until the final state is
	// accepted, as a worker's next update would.
	waitFor(t, w, "final update accepted", func(*Snapshot) bool { return w.Update(r, nil) })
	closeWriter(t, w)

	h := w.Snapshot().Health
	if h.DroppedUpdates == 0 || h.CoalescedProgress == 0 {
		t.Errorf("health = %+v, want dropped and coalesced updates", h)
	}
	if ws.matching("telemetry queue full") == 0 {
		t.Errorf("no overflow warning: %v", ws.list)
	}
	got, ok := be.summary(r.RunID)
	if !ok || got.Summary != "final" {
		t.Errorf("final summary = %+v, %v", got, ok)
	}
}

func TestWriterRecoversFromDroppedBegin(t *testing.T) {
	be := newFakeBackend()
	be.gate = make(chan struct{})
	w, _ := newFakeWriter(t, be, WriterOptions{QueueSize: 1})

	// The gate holds the first write. The second fills the only queue slot.
	if _, err := w.Begin(RunSummary{Slot: 1}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, w, "first dequeue", func(*Snapshot) bool { return len(w.ch) == 0 })
	if _, err := w.Begin(RunSummary{Slot: 1}); err != nil {
		t.Fatal(err)
	}
	r, err := w.Begin(RunSummary{Slot: 2, IssueNumber: 5})
	if err != nil {
		t.Fatal(err)
	}
	if got := w.dropped.Load(); got != 1 {
		t.Fatalf("dropped %d updates, want exactly the third Begin", got)
	}
	be.set(func(f *fakeBackend) { close(f.gate); f.gate = nil })
	waitFor(t, w, "queue drained", func(*Snapshot) bool { return w.Update(r, nil) })
	closeWriter(t, w)
	if got, ok := be.summary(r.RunID); !ok || got.IssueNumber != 5 {
		t.Errorf("run with dropped Begin not created: %+v %v", got, ok)
	}
}

func TestWriterCloseDrainsQueue(t *testing.T) {
	be := newFakeBackend()
	be.gate = make(chan struct{})
	w, _ := newFakeWriter(t, be, WriterOptions{QueueSize: 64})

	var runs []RunSummary
	for i := 0; i < 20; i++ {
		r, err := w.Begin(RunSummary{Slot: i, Stage: StageCoding})
		if err != nil {
			t.Fatal(err)
		}
		r.Status = StatusFailed
		w.Update(r, &Event{Type: EventStage, Stage: StageFailed})
		runs = append(runs, r)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := w.Close(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Close with blocked storage = %v, want deadline exceeded", err)
	}

	be.set(func(f *fakeBackend) { close(f.gate); f.gate = nil })
	closeWriter(t, w)
	for _, r := range runs {
		got, ok := be.summary(r.RunID)
		if !ok || got.Status != StatusFailed {
			t.Errorf("run %s not drained: %+v", r.RunID, got)
		}
		if types := be.eventTypes(r.RunID); strings.Join(types, ",") != "stage,stage" {
			t.Errorf("run %s events = %v", r.RunID, types)
		}
	}
	if n := w.Snapshot().Aggregates.Runs.Failed; n != 20 {
		t.Errorf("failed runs = %d", n)
	}
}

func TestWriterStorageFailuresAreNonFatal(t *testing.T) {
	be := newFakeBackend()
	be.failCreate = errors.New("disk full")
	w, ws := newFakeWriter(t, be, WriterOptions{})

	r, err := w.Begin(RunSummary{Slot: 1, Stage: StageCoding})
	if err != nil {
		t.Fatal(err)
	}
	snap := waitFor(t, w, "storage error", func(s *Snapshot) bool { return s.Health.StorageErrors == 1 })
	if len(snap.Active) != 1 || snap.Health.LastError != "disk full" {
		t.Errorf("snapshot after failure = %+v", snap)
	}

	// A failing streak warns once.
	be.set(func(f *fakeBackend) { f.failCreate = nil; f.failWrite = errors.New("read-only") })
	for i := 0; i < 3; i++ {
		r.Summary = fmt.Sprint(i)
		w.Update(r, nil)
	}
	waitFor(t, w, "more errors", func(s *Snapshot) bool { return s.Health.StorageErrors == 4 })
	if n := ws.matching("telemetry storage failed"); n != 1 {
		t.Errorf("failure warnings = %d, want 1: %v", n, ws.list)
	}

	be.set(func(f *fakeBackend) { f.failWrite = nil; f.failAppend = errors.New("io") })
	r.Summary = "after recovery"
	w.Update(r, &Event{Type: EventStage, Stage: StageCoding})
	waitFor(t, w, "append error", func(s *Snapshot) bool { return s.Health.StorageErrors == 5 })

	be.set(func(f *fakeBackend) { f.failAppend = nil })
	w.Update(r, nil)
	closeWriter(t, w)
	if ws.matching("recovered after 5 failed writes") != 1 {
		t.Errorf("no recovery warning: %v", ws.list)
	}
	if got, ok := be.summary(r.RunID); !ok || got.Summary != "after recovery" {
		t.Errorf("summary after recovery = %+v", got)
	}
}

func TestWriterIgnoresUnknownRuns(t *testing.T) {
	be := newFakeBackend()
	w, ws := newFakeWriter(t, be, WriterOptions{})
	w.Update(RunSummary{RunID: "never-begun", Status: StatusRunning}, nil)
	w.Update(RunSummary{RunID: "../x", Status: StatusRunning}, nil)
	w.Progress("never-begun", "x", 1)
	closeWriter(t, w)
	if n := ws.matching("unknown run"); n != 2 {
		t.Errorf("unknown run warnings = %d: %v", n, ws.list)
	}
	if s := w.Snapshot(); s.Aggregates.Runs.Total != 0 || len(be.summaries) != 0 {
		t.Errorf("unknown runs recorded: %+v", s.Aggregates.Runs)
	}
}

func TestWriterProgressIgnoredForFinishedRuns(t *testing.T) {
	be := newFakeBackend()
	w, _ := newFakeWriter(t, be, WriterOptions{})
	r, _ := w.Begin(RunSummary{Stage: StageCoding})
	r.Status = StatusFailed
	w.Update(r, nil)
	waitFor(t, w, "finished", func(s *Snapshot) bool { return len(s.Recent) == 1 })
	w.Progress(r.RunID, strings.Repeat("é", MaxProgressNoteBytes), 2)
	closeWriter(t, w)
	if got, _ := be.summary(r.RunID); got.ProgressNote != "" || got.CurrentTurn != 0 {
		t.Errorf("finished run took progress: %+v", got)
	}
}

func TestWriterSnapshotsAreImmutable(t *testing.T) {
	be := newFakeBackend()
	w, _ := newFakeWriter(t, be, WriterOptions{})
	r, _ := w.Begin(RunSummary{Stage: StageCoding})
	r.Steps = []Step{{Role: "coding", CostUSD: ptr(1.0)}}
	w.Update(r, nil)
	snap := waitFor(t, w, "step", func(s *Snapshot) bool { return s.Aggregates.Usage.Steps == 1 })

	// Mutating the caller's copy or a published snapshot affects neither
	// the writer nor later snapshots.
	*r.Steps[0].CostUSD = 99
	r.Steps[0].Role = "mutated"
	snap.Active[0].Steps[0].Role = "mutated"
	*snap.Active[0].Steps[0].CostUSD = 42
	w.Progress(r.RunID, "next", 1)
	next := waitFor(t, w, "progress", func(s *Snapshot) bool { return s != snap && len(s.Active) == 1 && s.Active[0].CurrentTurn == 1 })
	if st := next.Active[0].Steps[0]; st.Role != "coding" || *st.CostUSD != 1 {
		t.Errorf("writer state mutated: %+v cost %v", st, *st.CostUSD)
	}
	if got, _ := be.summary(r.RunID); *got.Steps[0].CostUSD != 1 {
		t.Errorf("stored cost = %v", *got.Steps[0].CostUSD)
	}
}

func TestWriterRecentHistoryBounded(t *testing.T) {
	be := newFakeBackend()
	w, _ := newFakeWriter(t, be, WriterOptions{RecentLimit: 3})
	var last string
	for i := 0; i < 5; i++ {
		r, _ := w.Begin(RunSummary{})
		r.Status = StatusSucceeded
		w.Update(r, nil)
		last = r.RunID
	}
	closeWriter(t, w)
	s := w.Snapshot()
	if len(s.Recent) != 3 || s.Recent[0].RunID != last || s.Aggregates.Runs.Total != 5 {
		t.Errorf("recent = %d (first %s), total %d", len(s.Recent), s.Recent[0].RunID, s.Aggregates.Runs.Total)
	}
}

func TestWriterRestartWithoutDoubleCounting(t *testing.T) {
	s, _ := openTest(t)
	w, err := NewWriter(s, Recovery{}, WriterOptions{})
	if err != nil {
		t.Fatal(err)
	}
	done, _ := w.Begin(RunSummary{Slot: 1, Stage: StageCoding})
	done.Steps = []Step{{Role: "coding", Provider: "claude", DurationMS: 100, CostUSD: ptr(0.0), InputTokens: ptr(int64(7))}}
	done.Status, done.Stage = StatusSucceeded, StageCompleted
	w.Update(done, nil)
	open, _ := w.Begin(RunSummary{Slot: 2, Stage: StageReviewing})
	open.Steps = []Step{{Role: "coding", Provider: "codex", DurationMS: 200}}
	w.Update(open, &Event{Type: EventStep, Step: &open.Steps[0]})
	closeWriter(t, w)
	before := w.Snapshot().Aggregates

	rec, err := s.Recover(t0.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(rec.Interrupted) != 1 || rec.Interrupted[0] != open.RunID {
		t.Fatalf("interrupted = %v", rec.Interrupted)
	}
	w2, err := NewWriter(s, rec, WriterOptions{})
	if err != nil {
		t.Fatal(err)
	}
	snap := w2.Snapshot()
	if len(snap.Active) != 0 {
		t.Errorf("interrupted run shown as active: %+v", snap.Active)
	}
	agg := snap.Aggregates
	if agg.Runs.Total != 2 || agg.Runs.Interrupted != 1 || agg.Runs.Succeeded != 1 {
		t.Errorf("runs after restart = %+v", agg.Runs)
	}
	if got, want := jsonString(t, agg.Usage), jsonString(t, before.Usage); got != want {
		t.Errorf("usage after restart = %s, want %s", got, want)
	}
	checkMetric(t, "cost", agg.Usage.CostUSD, ptr(0.0), 1, 2)

	// A new attempt gets a fresh ID and adds exactly one run.
	next, err := w2.Begin(RunSummary{Slot: 2, Stage: StageCoding})
	if err != nil {
		t.Fatal(err)
	}
	if next.RunID == open.RunID || next.RunID == done.RunID {
		t.Errorf("reused run id %s", next.RunID)
	}
	closeWriter(t, w2)
	if n := w2.Snapshot().Aggregates.Runs.Total; n != 3 {
		t.Errorf("runs after new attempt = %d", n)
	}
	// Recovering again does not add the runs twice either.
	rec2, err := s.Recover(t0.Add(2 * time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if n := Aggregate(rec2.Runs).Usage.Steps; n != 2 {
		t.Errorf("steps after second restart = %d", n)
	}
}

func TestStoreRunIDHelpers(t *testing.T) {
	s, _ := openTest(t)
	id, err := s.NewRunID(t0)
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateRunID(id); err != nil || !strings.HasPrefix(id, "20261218T020702Z-") {
		t.Fatalf("NewRunID = %q, %v", id, err)
	}
	if err := s.CreateRunDir(id); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateRunDir(id); !errors.Is(err, fs.ErrExist) {
		t.Errorf("second CreateRunDir = %v, want ErrExist", err)
	}
	if err := s.CreateRunDir("../x"); !errors.Is(err, ErrInvalidRunID) {
		t.Errorf("CreateRunDir(../x) = %v", err)
	}
	ids, err := s.RunIDs()
	if err != nil || len(ids) != 1 || ids[0] != id {
		t.Errorf("RunIDs = %v, %v", ids, err)
	}
	s.randRead = func([]byte) (int, error) { return 0, errors.New("no entropy") }
	if _, err := s.NewRunID(t0); err == nil {
		t.Error("NewRunID ignored rand failure")
	}
}

func TestTruncateUTF8(t *testing.T) {
	cases := []struct {
		in   string
		n    int
		want string
	}{
		{"abc", 5, "abc"},
		{"abcdef", 3, "abc"},
		{"aé", 2, "a"},
		{"éé", 3, "é"},
	}
	for _, c := range cases {
		if got := truncateUTF8(c.in, c.n); got != c.want {
			t.Errorf("truncateUTF8(%q, %d) = %q, want %q", c.in, c.n, got, c.want)
		}
	}
}

func TestWriterBeginOwnsQueuedSummary(t *testing.T) {
	be := newFakeBackend()
	be.gate = make(chan struct{})
	w, _ := newFakeWriter(t, be, WriterOptions{})
	cost := 1.0
	r, err := w.Begin(RunSummary{Steps: []Step{{Role: "coding", CostUSD: &cost}}})
	if err != nil {
		t.Fatal(err)
	}
	cost = 2
	if *r.Steps[0].CostUSD != 1 {
		t.Fatal("returned summary aliases input")
	}
	*r.Steps[0].CostUSD = 3
	r.Steps[0].Role = "changed"
	close(be.gate)
	closeWriter(t, w)
	for _, got := range []RunSummary{be.summaries[r.RunID], w.Snapshot().Active[0]} {
		if st := got.Steps[0]; st.Role != "coding" || *st.CostUSD != 1 {
			t.Errorf("Begin retained caller data: %+v, cost %v", st, *st.CostUSD)
		}
	}
}

func TestWriterPublishesDuringRefill(t *testing.T) {
	s, _ := openTest(t)
	var w *Writer
	var initial *Snapshot
	var calls int
	// An unknown run triggers a warning synchronously on the writer.
	// Refill the channel on every warning until a snapshot is published.
	published := make(chan int, 1)
	w = newWriter(s, newFakeBackend(), nil, nil, WriterOptions{QueueSize: 1, Warn: func(error) {
		calls++
		if w.Snapshot() != initial || calls == 10 {
			published <- calls
			return
		}
		w.Update(RunSummary{}, nil)
	}})
	defer closeWriter(t, w)
	initial = w.Snapshot()
	w.Update(RunSummary{}, nil)
	select {
	case n := <-published:
		if n > 3 {
			t.Errorf("first snapshot still missing after %d updates", n-1)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("writer stalled")
	}
}

func TestWriterUsesUTC(t *testing.T) {
	be := newFakeBackend()
	now := t0.In(time.FixedZone("local", 3600))
	w, _ := newFakeWriter(t, be, WriterOptions{Now: func() time.Time { return now }})
	r, err := w.Begin(RunSummary{Stage: StageCoding})
	if err != nil {
		t.Fatal(err)
	}
	w.Update(r, &Event{Type: EventStage})
	explicit := now.Add(-time.Minute)
	w.Update(r, &Event{Type: EventStage, Time: explicit, Step: &Step{StartedAt: &explicit}})
	w.Progress(r.RunID, "working", 1)
	closeWriter(t, w)
	events := be.events[r.RunID]
	if len(events) != 4 {
		t.Fatalf("got %d events, want 4", len(events))
	}
	for i, want := range []time.Time{now, now, explicit, now} {
		if got := events[i].Time; got != want.UTC() {
			t.Errorf("event %d time = %v, want %v", i, got, want.UTC())
		}
	}
	if *events[2].Step.StartedAt != explicit.UTC() || w.Snapshot().Active[0].UpdatedAt != now.UTC() {
		t.Error("step or progress timestamp not normalized")
	}
}

func TestWriterRejectsUnexpectedDirectory(t *testing.T) {
	be := newFakeBackend()
	be.gate = make(chan struct{})
	w, _ := newFakeWriter(t, be, WriterOptions{})
	r, err := w.Begin(RunSummary{Stage: StageCoding})
	if err != nil {
		t.Fatal(err)
	}
	be.set(func(f *fakeBackend) {
		f.created[r.RunID] = 1
		close(f.gate)
	})
	closeWriter(t, w)
	if len(be.summaries) != 0 || len(be.events) != 0 || w.Snapshot().Health.StorageErrors != 1 {
		t.Fatal("writer did not reject an unexpected run directory")
	}
}

func TestWriterPendingProgressBoundedAndStageScoped(t *testing.T) {
	be := newFakeBackend()
	be.gate = make(chan struct{})
	w, _ := newFakeWriter(t, be, WriterOptions{QueueSize: 1})
	r, err := w.Begin(RunSummary{Stage: StageCoding})
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, w, "blocked write", func(*Snapshot) bool { return len(w.ch) == 0 })
	w.Progress(r.RunID, "coding", 1)
	w.Progress(r.RunID, "still coding", 2)
	w.Progress("another-run", "overflow", 1)
	r.Stage = StageReviewing
	if !w.Update(r, nil) {
		t.Fatal("stage update dropped")
	}
	close(be.gate)
	closeWriter(t, w)
	s := w.Snapshot()
	if s.Health.DroppedUpdates != 1 || s.Health.CoalescedProgress != 1 {
		t.Fatalf("unexpected progress accounting: %+v", s.Health)
	}
	if got := s.Active[0]; got.Stage != StageReviewing || got.ProgressNote != "" || got.CurrentTurn != 0 {
		t.Fatalf("stale progress crossed stage boundary: %+v", got)
	}
}

func TestWriterProgressKeepsRecentHistoryIndependent(t *testing.T) {
	w, _ := newFakeWriter(t, newFakeBackend(), WriterOptions{RecentLimit: 1})
	first, _ := w.Begin(RunSummary{Slot: 1})
	first.Status = StatusSucceeded
	w.Update(first, nil)
	second, _ := w.Begin(RunSummary{Slot: 2})
	before := waitFor(t, w, "one finished and one active", func(s *Snapshot) bool {
		return len(s.Recent) == 1 && len(s.Active) == 1
	})
	before.Recent[0].RunID = "mutated"
	w.Progress(second.RunID, "working", 2)
	next := waitFor(t, w, "progress", func(s *Snapshot) bool {
		return len(s.Active) == 1 && s.Active[0].CurrentTurn == 2
	})
	if len(next.Recent) != 1 || next.Recent[0].RunID != first.RunID || before.Active[0].CurrentTurn != 0 {
		t.Fatal("progress shared mutable run data across snapshots")
	}
	second.Status = StatusSucceeded
	w.Update(second, nil)
	closeWriter(t, w)
	final := w.Snapshot()
	if len(final.Active) != 0 || len(final.Recent) != 1 || final.Recent[0].RunID != second.RunID || final.Aggregates.Runs.Succeeded != 2 {
		t.Fatal("completion did not refresh run history and totals")
	}
}
