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

type fakeBackend struct {
	mu         sync.Mutex
	gate       chan struct{}
	failCreate error
	failWrite  error
	failAppend error
	failState  error
	states     []FactoryState
	ops        []string
	created    map[string]int
	summaries  map[string]RunSummary
	events     map[string][]Event
	provider   []ProviderEvent
	failProv   error

	releases     []ReleaseObservation
	failReleases error
	reviews      []ReviewObservation
	failReviews  error
	limits       [][]ProviderLimits
	failLimits   error
	tasks        [][]byte
	failTasks    error
	daily        []DailyFile
	failDaily    error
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

func (f *fakeBackend) WriteReleases(o ReleaseObservation) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failReleases != nil {
		return f.failReleases
	}
	f.releases = append(f.releases, o)
	return nil
}

func (f *fakeBackend) WriteReviews(o ReviewObservation) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failReviews != nil {
		return f.failReviews
	}
	f.reviews = append(f.reviews, o)
	return nil
}

func (f *fakeBackend) WriteLimits(limits []ProviderLimits) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failLimits != nil {
		return f.failLimits
	}
	f.limits = append(f.limits, limits)
	return nil
}

func (f *fakeBackend) writeTaskData(data []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failTasks != nil {
		f.ops = append(f.ops, "tasks:failed")
		return f.failTasks
	}
	f.tasks = append(f.tasks, data)
	f.ops = append(f.ops, "tasks:written")
	return nil
}

func (f *fakeBackend) WriteDaily(file DailyFile) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failDaily != nil {
		f.ops = append(f.ops, "daily:failed")
		return f.failDaily
	}
	f.daily = append(f.daily, file)
	f.ops = append(f.ops, "daily:written")
	return nil
}

func (f *fakeBackend) set(fn func(f *fakeBackend)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(f)
}

func (f *fakeBackend) release() {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.gate == nil {
		return
	}
	select {
	case <-f.gate:
	default:
		close(f.gate)
	}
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
		be.release()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := w.Close(ctx); err != nil {
			t.Errorf("cleanup Close: %v", err)
		}
	})
	return w, ws
}

func waitDequeued(t *testing.T, w *Writer) {
	t.Helper()
	waitFor(t, w, "queue shares released", func(*Snapshot) bool {
		w.qmu.Lock()
		defer w.qmu.Unlock()
		return w.ordinary == 0 && w.terminal == 0
	})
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

	if _, err := w.Begin(RunSummary{Slot: 1}); err != nil {
		t.Fatal(err)
	}
	waitDequeued(t, w)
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
	for i := 0; i < 50; i++ {
		if err := w.Close(ctx); err != nil {
			t.Fatalf("Close of a drained writer with an expired context = %v", err)
		}
	}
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
	rec2, err := s.Recover(t0.Add(2 * time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if n := Aggregate(rec2.Runs, t0).Usage.Steps; n != 2 {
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
	waitDequeued(t, w)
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

func blockedFullQueue(t *testing.T, w *Writer, size int) RunSummary {
	t.Helper()
	r, err := w.Begin(RunSummary{Slot: 1, Stage: StageCoding})
	if err != nil {
		t.Fatal(err)
	}
	waitDequeued(t, w)
	for i := 0; i < size; i++ {
		r.Summary = fmt.Sprint("running ", i)
		if !w.Update(r, &Event{Type: EventStage, Stage: StageCoding}) {
			t.Fatalf("ordinary update %d rejected before the queue was full", i)
		}
	}
	r.Summary = "overflow"
	if w.Update(r, nil) {
		t.Fatal("ordinary update accepted by a full queue")
	}
	return r
}

func releaseGate(be *fakeBackend) {
	be.set(func(f *fakeBackend) {
		if f.gate != nil {
			close(f.gate)
			f.gate = nil
		}
	})
}

func TestWriterTerminalSummarySurvivesFullQueue(t *testing.T) {
	be := newFakeBackend()
	be.gate = make(chan struct{})
	w, _ := newFakeWriter(t, be, WriterOptions{QueueSize: 2})
	r := blockedFullQueue(t, w, 2)

	r.Status = StatusSucceeded
	r.Summary = "merged"
	done := make(chan bool, 1)
	go func() { done <- w.Update(r, &Event{Type: EventStage, Stage: StageCompleted, Status: StatusSucceeded}) }()
	select {
	case ok := <-done:
		if !ok {
			t.Error("one-shot terminal update rejected by a full ordinary queue")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("terminal update blocked on storage")
	}

	releaseGate(be)
	closeWriter(t, w)
	got, ok := be.summary(r.RunID)
	if !ok || got.Status != StatusSucceeded || got.Summary != "merged" {
		t.Errorf("persisted summary = %+v, %v; want the succeeded run", got, ok)
	}
	if s := w.Snapshot(); len(s.Active) != 0 || s.Aggregates.Runs.Succeeded != 1 {
		t.Errorf("snapshot keeps the finished run running: active %d, runs %+v", len(s.Active), s.Aggregates.Runs)
	}
}

func finish(r RunSummary, status Status, summary string) RunSummary {
	r.Status = status
	r.Summary = summary
	return r
}

func stageEvent(status Status) *Event {
	return &Event{Type: EventStage, Stage: StageCompleted, Status: status}
}

func indexOf(ops []string, op string) int {
	for i, o := range ops {
		if o == op {
			return i
		}
	}
	return -1
}

func TestWriterFullTerminalReserveIsObservable(t *testing.T) {
	be := newFakeBackend()
	be.gate = make(chan struct{})
	w, ws := newFakeWriter(t, be, WriterOptions{QueueSize: 1})

	r1, _ := w.Begin(RunSummary{Slot: 1})
	waitDequeued(t, w)
	r2, _ := w.Begin(RunSummary{Slot: 2})
	if _, err := w.Begin(RunSummary{Slot: 3}); err != nil {
		t.Fatal(err)
	}
	if !w.Update(finish(r1, StatusFailed, "one"), stageEvent(StatusFailed)) {
		t.Fatal("terminal update rejected while the reserve had room")
	}
	if w.Update(finish(r2, StatusSucceeded, "two"), stageEvent(StatusSucceeded)) {
		t.Fatal("terminal update accepted by a full reserve")
	}
	if w.Update(finish(r2, StatusSucceeded, "two"), nil) {
		t.Fatal("terminal update without event accepted by a full reserve")
	}
	if d, term := w.dropped.Load(), w.droppedTerminal.Load(); d != 1 || term != 2 {
		t.Errorf("before drain dropped %d ordinary and %d terminal, want 1 and 2", d, term)
	}

	releaseGate(be)
	closeWriter(t, w)
	if h := w.Snapshot().Health; h.DroppedUpdates != 3 {
		t.Errorf("health = %+v, want 3 dropped updates, terminal included", h)
	}
	if n := ws.matching("terminal reserve full: lost 2 final run summaries"); n != 1 {
		t.Errorf("terminal loss warnings = %d: %v", n, ws.list)
	}
	if n := ws.matching("queue full: dropped 1 updates"); n != 1 {
		t.Errorf("ordinary drop warnings = %d: %v", n, ws.list)
	}
	if got, _ := be.summary(r1.RunID); got.Status != StatusFailed {
		t.Errorf("accepted terminal not persisted: %+v", got)
	}
	if got, _ := be.summary(r2.RunID); got.Status != StatusRunning {
		t.Errorf("rejected terminal changed the run: %+v", got)
	}
	if runs := w.Snapshot().Aggregates.Runs; runs.Total != 2 || runs.Failed != 1 || runs.Running != 1 {
		t.Errorf("runs = %+v", runs)
	}
}

func TestWriterTerminalUpdateRecoversDroppedBegin(t *testing.T) {
	be := newFakeBackend()
	be.gate = make(chan struct{})
	w, _ := newFakeWriter(t, be, WriterOptions{QueueSize: 1})
	for slot := 1; slot <= 2; slot++ {
		if _, err := w.Begin(RunSummary{Slot: slot}); err != nil {
			t.Fatal(err)
		}
		if slot == 1 {
			waitDequeued(t, w)
		}
	}
	r, err := w.Begin(RunSummary{Slot: 3, IssueNumber: 7})
	if err != nil {
		t.Fatal(err)
	}
	if got := w.dropped.Load(); got != 1 {
		t.Fatalf("dropped %d, want only the third Begin", got)
	}
	if !w.Update(finish(r, StatusSucceeded, "merged"), stageEvent(StatusSucceeded)) {
		t.Fatal("terminal update rejected")
	}
	releaseGate(be)
	closeWriter(t, w)
	got, ok := be.summary(r.RunID)
	if !ok || got.Status != StatusSucceeded || got.IssueNumber != 7 {
		t.Errorf("run with dropped Begin = %+v, %v", got, ok)
	}
	if runs := w.Snapshot().Aggregates.Runs; runs.Succeeded != 1 {
		t.Errorf("runs = %+v", runs)
	}
}

func TestWriterStaleUpdatesCannotResurrectFinishedRun(t *testing.T) {
	be := newFakeBackend()
	be.gate = make(chan struct{})
	w, ws := newFakeWriter(t, be, WriterOptions{QueueSize: 2})
	r := blockedFullQueue(t, w, 2)
	w.Progress(r.RunID, "before completion", 3)
	if !w.Update(finish(r, StatusSucceeded, "merged"), stageEvent(StatusSucceeded)) {
		t.Fatal("terminal update rejected")
	}
	releaseGate(be)
	waitFor(t, w, "run finished", func(s *Snapshot) bool { return s.Aggregates.Runs.Succeeded == 1 })

	if !w.Update(finish(r, StatusFailed, "late closure"), stageEvent(StatusFailed)) {
		t.Fatal("late terminal update did not reach the writer")
	}
	stale := r
	stale.Summary = "stale"
	w.Update(stale, &Event{Type: EventStage, Stage: StageCoding, Status: StatusRunning})
	w.Progress(r.RunID, "after completion", 9)
	closeWriter(t, w)

	got, _ := be.summary(r.RunID)
	if got.Status != StatusSucceeded || got.Summary != "merged" || got.ProgressNote != "" || got.CurrentTurn != 0 {
		t.Errorf("persisted run = %+v", got)
	}
	s := w.Snapshot()
	if len(s.Active) != 0 || s.Aggregates.Runs.Total != 1 || s.Aggregates.Runs.Succeeded != 1 {
		t.Errorf("snapshot active %d, runs %+v", len(s.Active), s.Aggregates.Runs)
	}
	if len(s.Recent) != 1 || s.Recent[0].Summary != "merged" {
		t.Errorf("recent runs = %+v", s.Recent)
	}
	if ws.matching("ignore running update for finished run") != 1 {
		t.Errorf("no stale update warning: %v", ws.list)
	}
	if types := strings.Join(be.eventTypes(r.RunID), ","); types != "stage,stage,stage,stage" {
		t.Errorf("events = %s", types)
	}
	if last := be.events[r.RunID][3]; last.Status != StatusSucceeded {
		t.Errorf("terminal event is not last: %+v", last)
	}
}

func TestWriterCloseDrainsTerminalReserveBeforeStopped(t *testing.T) {
	be := newFakeBackend()
	be.gate = make(chan struct{})
	w, _ := newFakeWriter(t, be, WriterOptions{QueueSize: 2})
	r := blockedFullQueue(t, w, 2)
	if !w.Update(finish(r, StatusFailed, "failed"), stageEvent(StatusFailed)) {
		t.Fatal("terminal update rejected")
	}

	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := w.Close(canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled Close = %v", err)
	}
	if w.Update(finish(r, StatusSucceeded, "late"), nil) {
		t.Error("closed writer accepted an update")
	}
	if got, ok := be.summary(r.RunID); ok && got.Status != StatusRunning {
		t.Fatalf("terminal state persisted while storage was blocked: %+v", got)
	}

	releaseGate(be)
	closeWriter(t, w)
	got, _ := be.summary(r.RunID)
	if got.Status != StatusFailed || got.Summary != "failed" {
		t.Errorf("accepted terminal update lost by Close: %+v", got)
	}
	be.mu.Lock()
	ops := append([]string(nil), be.ops...)
	be.mu.Unlock()
	if done, stopped := indexOf(ops, "summary:failed"), indexOf(ops, "state:stopped"); done < 0 || stopped < done || stopped != len(ops)-1 {
		t.Errorf("stopped state not published after the terminal summary: %v", ops)
	}
	if s := w.Snapshot(); len(s.Active) != 0 || s.Aggregates.Runs.Failed != 1 {
		t.Errorf("final snapshot active %d, runs %+v", len(s.Active), s.Aggregates.Runs)
	}
}

func TestWriterOverlappingRunsFinishIndependently(t *testing.T) {
	be := newFakeBackend()
	be.gate = make(chan struct{})
	w, _ := newFakeWriter(t, be, WriterOptions{QueueSize: 2})
	r1, _ := w.Begin(RunSummary{Slot: 1})
	waitDequeued(t, w)
	r2, _ := w.Begin(RunSummary{Slot: 2})
	r3, _ := w.Begin(RunSummary{Slot: 3})
	if w.Update(r3, nil) {
		t.Fatal("ordinary queue not full")
	}
	if !w.Update(finish(r1, StatusSucceeded, "one"), stageEvent(StatusSucceeded)) ||
		!w.Update(finish(r2, StatusEscalated, "two"), stageEvent(StatusEscalated)) {
		t.Fatal("terminal updates of two runs rejected by a full ordinary queue")
	}
	releaseGate(be)
	r3.Summary = "still running"
	waitFor(t, w, "queue drained", func(*Snapshot) bool { return w.Update(r3, nil) })
	closeWriter(t, w)

	for id, want := range map[string]Status{r1.RunID: StatusSucceeded, r2.RunID: StatusEscalated, r3.RunID: StatusRunning} {
		if got, _ := be.summary(id); got.Status != want {
			t.Errorf("run %s status = %q, want %q", id, got.Status, want)
		}
	}
	s := w.Snapshot()
	if len(s.Active) != 1 || s.Active[0].RunID != r3.RunID || s.Aggregates.Runs.Total != 3 {
		t.Errorf("snapshot active %+v, runs %+v", s.Active, s.Aggregates.Runs)
	}
}

func TestWriterConcurrentTerminalAccounting(t *testing.T) {
	const workers = 64
	be := newFakeBackend()
	be.gate = make(chan struct{})
	w, _ := newFakeWriter(t, be, WriterOptions{QueueSize: 4})

	type outcome struct {
		run      RunSummary
		accepted bool
	}
	out := make(chan outcome, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(slot int) {
			defer wg.Done()
			r, err := w.Begin(RunSummary{Slot: slot, Stage: StageCoding})
			if err != nil {
				t.Error(err)
				return
			}
			w.Update(r, nil)
			w.Progress(r.RunID, "working", 1)
			r = finish(r, StatusSucceeded, "merged")
			out <- outcome{r, w.Update(r, stageEvent(StatusSucceeded))}
		}(i)
	}
	wg.Wait()
	close(out)
	releaseGate(be)
	closeWriter(t, w)

	accepted, rejected := 0, 0
	for o := range out {
		got, ok := be.summary(o.run.RunID)
		if o.accepted {
			accepted++
			if !ok || got.Status != StatusSucceeded {
				t.Errorf("accepted terminal update of %s not persisted: %+v, %v", o.run.RunID, got, ok)
			}
			continue
		}
		rejected++
		if ok && got.Status != StatusRunning {
			t.Errorf("rejected terminal update of %s was persisted: %+v", o.run.RunID, got)
		}
	}
	h := w.Snapshot().Health
	if term := w.droppedTerminal.Load(); rejected == 0 || accepted < 4 || term != int64(rejected) || h.DroppedUpdates < term {
		t.Errorf("accepted %d, rejected %d terminal, health %+v", accepted, rejected, h)
	}
	if got := w.Snapshot().Aggregates.Runs.Succeeded; got != accepted {
		t.Errorf("succeeded runs = %d, want %d accepted", got, accepted)
	}
}

func TestSlotTransitionSnapshotsPreserveLegacySlotAndHistory(t *testing.T) {
	w, _ := newFakeWriter(t, newFakeBackend(), WriterOptions{Slots: 2})
	r, err := w.Begin(RunSummary{Slot: 2, Stage: StageWaitingMerge})
	if err != nil {
		t.Fatal(err)
	}
	initial := waitFor(t, w, "inline merge wait", func(s *Snapshot) bool {
		return len(s.Active) == 1
	})
	r.SlotTransitions = []SlotTransition{{Time: t0, Slot: 0}}
	if !w.Update(r, nil) {
		t.Fatal("waiting update dropped")
	}
	r.SlotTransitions[0].Slot = 1
	waiting := waitFor(t, w, "released slot", func(s *Snapshot) bool {
		return len(s.Waiting) == 1
	})
	r.SlotTransitions = []SlotTransition{{Time: t0, Slot: 0}, {Time: t0.Add(time.Minute), Slot: 1}}
	r.Stage = StageFixing
	if !w.Update(r, nil) {
		t.Fatal("repair update dropped")
	}
	closeWriter(t, w)
	active := w.Snapshot().Active
	if len(initial.Waiting) != 0 || initial.Active[0].CurrentSlot() != 2 || len(initial.Active[0].SlotTransitions) != 0 {
		t.Fatalf("legacy inline snapshot = %+v", initial)
	}
	if len(waiting.Active) != 0 || waiting.Waiting[0].CurrentSlot() != 0 || waiting.Waiting[0].Slot != 2 || waiting.Aggregates.Runs.Running != 1 {
		t.Fatalf("released snapshot = %+v", waiting)
	}
	if len(active) != 1 || active[0].Slot != 2 || active[0].CurrentSlot() != 1 || active[0].RunID != r.RunID {
		t.Fatalf("repair snapshot = %+v", active)
	}
}

func TestWriterMovesTheSevenDaysAfterMidnight(t *testing.T) {
	clock := &fakeClock{now: time.Date(2026, 12, 18, 23, 59, 0, 0, time.UTC)}
	w, _ := newFakeWriter(t, newFakeBackend(), WriterOptions{Now: clock.Now})
	r, err := w.Begin(RunSummary{})
	if err != nil {
		t.Fatal(err)
	}
	r.Status = StatusSucceeded
	r.Steps = []Step{{Provider: "claude", Role: "coding"}}
	w.Update(r, nil)
	before := waitFor(t, w, "finished run", func(s *Snapshot) bool { return len(s.Recent) == 1 })
	days := jsonString(t, before.Aggregates.Last7Days)

	clock.Advance(2 * time.Minute)
	w.RecordReviews(ReviewObservation{})
	after := waitFor(t, w, "next day", func(s *Snapshot) bool { return s.Aggregates.Last7Days.To == "2026-12-19" })
	if after.Aggregates.Last7Days.From != "2026-12-13" || findKey(t, after.Aggregates.Last7Days.ByProvider, "claude").Steps != 1 {
		t.Errorf("window = %+v", after.Aggregates.Last7Days)
	}
	if !after.UpdatedAt.Equal(before.UpdatedAt) {
		t.Errorf("a new day moved the last data change from %v to %v", before.UpdatedAt, after.UpdatedAt)
	}
	if got := jsonString(t, before.Aggregates.Last7Days); got != days {
		t.Errorf("published window changed to %s, want %s", got, days)
	}

	clock.Advance(6 * 24 * time.Hour)
	w.RecordReviews(ReviewObservation{})
	quiet := waitFor(t, w, "quiet week", func(s *Snapshot) bool { return s.Aggregates.Last7Days.To == "2026-12-25" })
	if got := quiet.Aggregates.Last7Days; len(got.ByProvider) != 0 || got.ByProvider == nil {
		t.Errorf("window without work = %+v", got)
	}
}

func TestWriterWithoutTheCurrentTimeHasNoSevenDays(t *testing.T) {
	w, _ := newFakeWriter(t, newFakeBackend(), WriterOptions{Now: func() time.Time { return time.Time{} }})
	w.RecordProvider(ProviderEvent{Provider: "claude"})
	s := waitFor(t, w, "second publish", func(s *Snapshot) bool { return len(s.Providers) == 1 })
	if s.Aggregates.Last7Days != nil {
		t.Errorf("window = %+v, want none", s.Aggregates.Last7Days)
	}
}
