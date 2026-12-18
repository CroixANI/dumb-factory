package store

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

const (
	// DefaultQueueSize is the default capacity of the writer queue.
	DefaultQueueSize = 256
	// DefaultRecentLimit is the default number of finished runs in a
	// snapshot's recent history.
	DefaultRecentLimit = 50
	// MaxProgressNoteBytes bounds a progress note; longer notes are cut at a
	// UTF-8 boundary.
	MaxProgressNoteBytes = 512
)

// ErrWriterClosed is returned by Begin after Close.
var ErrWriterClosed = errors.New("telemetry writer closed")

// backend is the storage used by a Writer. *Store implements it.
type backend interface {
	CreateRunDir(id string) error
	WriteSummary(r RunSummary) error
	AppendEvent(runID string, e Event) error
}

// WriterOptions configures a Writer. Zero values select defaults.
type WriterOptions struct {
	// QueueSize bounds queued summaries and, separately, pending progress IDs.
	QueueSize int
	// RecentLimit bounds the finished runs listed in a snapshot.
	RecentLimit int
	// Now returns the current time (time.Now by default).
	Now func() time.Time
	// Warn receives dropped-update and storage warnings. It is called only
	// from the writer goroutine, never from callers of Begin, Update or
	// Progress. Nil discards warnings.
	Warn func(error)
}

// TelemetryHealth reports telemetry losses since the writer started.
type TelemetryHealth struct {
	// DroppedUpdates counts run updates rejected because the queue was full.
	DroppedUpdates int64 `json:"dropped_updates"`
	// CoalescedProgress counts progress updates replaced by a newer one
	// before the writer persisted them.
	CoalescedProgress int64 `json:"coalesced_progress"`
	// StorageErrors counts failed file system writes.
	StorageErrors int64 `json:"storage_errors"`
	// LastError is the most recent storage error, if any.
	LastError string `json:"last_error,omitempty"`
}

// Snapshot is an immutable view of telemetry published by the writer. Each
// publication is a new value that the writer never modifies afterwards;
// readers must treat it as read-only.
type Snapshot struct {
	GeneratedAt time.Time `json:"generated_at"`
	// Active lists running runs ordered by slot and start time.
	Active []RunSummary `json:"active"`
	// Recent lists the most recently updated finished runs, newest first.
	Recent     []RunSummary    `json:"recent"`
	Aggregates Aggregates      `json:"aggregates"`
	Health     TelemetryHealth `json:"telemetry"`
}

// update is a full replacement of a run summary with an optional event.
type update struct {
	sum RunSummary
	ev  *Event
}

type progressUpdate struct {
	note string
	turn int
	at   time.Time
}

type runState struct {
	sum        RunSummary
	created    bool
	stageSince time.Time
}

// Writer is the single telemetry writer of a factory. Any goroutine may call
// Begin, Update and Progress; they never block on storage. One goroutine
// serializes all writes, coalesces progress, keeps aggregates in memory and
// publishes immutable snapshots.
type Writer struct {
	st   *Store
	be   backend
	opts WriterOptions

	ch   chan update
	wake chan struct{}
	done chan struct{}

	mu     sync.RWMutex // guards closed against sends on a closed channel
	closed bool

	idMu     sync.Mutex
	reserved map[string]struct{}

	progMu   sync.Mutex
	progress map[string]progressUpdate

	dropped   atomic.Int64
	coalesced atomic.Int64
	snap      atomic.Pointer[Snapshot]

	// State below is owned by the writer goroutine.
	runs          map[string]*runState
	agg           Aggregates
	aggDirty      bool
	storageErrors int64
	failing       int64
	lastErr       string
	reportedDrops int64
}

// NewWriter starts the telemetry writer for st, seeded with the runs found
// by Recover so statistics are rebuilt from stored summaries exactly once. An
// initial snapshot is published before NewWriter returns.
func NewWriter(st *Store, rec Recovery, opts WriterOptions) (*Writer, error) {
	ids, err := st.RunIDs()
	if err != nil {
		return nil, err
	}
	return newWriter(st, st, ids, rec.Runs, opts), nil
}

func newWriter(st *Store, be backend, ids []string, runs []RunSummary, opts WriterOptions) *Writer {
	if opts.QueueSize <= 0 {
		opts.QueueSize = DefaultQueueSize
	}
	if opts.RecentLimit <= 0 {
		opts.RecentLimit = DefaultRecentLimit
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	w := &Writer{
		st:       st,
		be:       be,
		opts:     opts,
		ch:       make(chan update, opts.QueueSize),
		wake:     make(chan struct{}, 1),
		done:     make(chan struct{}),
		reserved: make(map[string]struct{}, len(ids)+len(runs)),
		progress: map[string]progressUpdate{},
		runs:     make(map[string]*runState, len(runs)),
		aggDirty: true,
	}
	for _, id := range ids {
		w.reserved[id] = struct{}{}
	}
	for i := range runs {
		r := cloneSummary(runs[i])
		w.reserved[r.RunID] = struct{}{}
		w.runs[r.RunID] = &runState{sum: r, created: true}
	}
	w.publish()
	go w.loop()
	return w
}

// Begin allocates a unique run ID and queues the initial summary of a new
// run. Zero StartedAt and UpdatedAt default to now and an empty status to
// running. The returned summary is the caller's copy to pass to later
// Update calls. A full queue drops only the initial write: the next Update
// carries the complete summary and creates the run.
func (w *Writer) Begin(r RunSummary) (RunSummary, error) {
	now := w.opts.Now().UTC()
	if r.StartedAt.IsZero() {
		r.StartedAt = now
	}
	r.UpdatedAt = now
	r.SchemaVersion = SchemaVersion
	if r.Status == "" {
		r.Status = StatusRunning
	}
	id, err := w.reserveID(r.StartedAt)
	if err != nil {
		return RunSummary{}, err
	}
	r.RunID = id
	r = w.st.normalized(cloneSummary(r))
	var ev *Event
	if r.Stage != "" {
		ev = &Event{Time: now, Type: EventStage, Stage: r.Stage, Status: r.Status, BlueprintID: r.BlueprintID}
	}
	if !w.send(cloneSummary(r), ev) && w.isClosed() {
		return r, ErrWriterClosed
	}
	return r, nil
}

func (w *Writer) reserveID(t time.Time) (string, error) {
	w.idMu.Lock()
	defer w.idMu.Unlock()
	for i := 0; i < maxRunIDTries; i++ {
		id, err := w.st.NewRunID(t)
		if err != nil {
			return "", err
		}
		if _, taken := w.reserved[id]; !taken {
			w.reserved[id] = struct{}{}
			return id, nil
		}
	}
	return "", errors.New("generate run id: too many collisions")
}

func (w *Writer) isReserved(id string) bool {
	w.idMu.Lock()
	defer w.idMu.Unlock()
	_, ok := w.reserved[id]
	return ok
}

// Update queues r as the complete new summary of its run, stamped with the
// current UpdatedAt, together with an optional event (a zero event time
// defaults to now). It never blocks: it returns false if the update was
// dropped because the queue is full or the writer is closed. Because each
// update replaces the whole summary, a dropped update loses only its event.
func (w *Writer) Update(r RunSummary, ev *Event) bool {
	now := w.opts.Now().UTC()
	r.UpdatedAt = now
	if ev != nil {
		e := *ev
		if e.Step != nil {
			st := cloneStep(*e.Step)
			e.Step = &st
		}
		if e.Time.IsZero() {
			e.Time = now
		} else {
			e.Time = e.Time.UTC()
		}
		ev = &e
	}
	return w.send(w.st.normalized(cloneSummary(r)), ev)
}

func (w *Writer) send(r RunSummary, ev *Event) bool {
	w.mu.RLock()
	defer w.mu.RUnlock()
	if w.closed {
		return false
	}
	select {
	case w.ch <- update{sum: r, ev: ev}:
		return true
	default:
		w.dropped.Add(1)
		w.signal()
		return false
	}
}

func (w *Writer) isClosed() bool {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.closed
}

// Progress records live progress of a running run. Only the latest progress
// per run is kept until the writer persists it, so progress never fills the
// queue. Notes longer than MaxProgressNoteBytes are truncated.
func (w *Writer) Progress(runID, note string, turn int) {
	p := progressUpdate{note: truncateUTF8(note, MaxProgressNoteBytes), turn: turn, at: w.opts.Now().UTC()}
	w.mu.RLock()
	defer w.mu.RUnlock()
	if w.closed {
		return
	}
	w.progMu.Lock()
	if _, pending := w.progress[runID]; pending {
		w.coalesced.Add(1)
	} else if len(w.progress) >= w.opts.QueueSize {
		w.progMu.Unlock()
		w.dropped.Add(1)
		w.signal()
		return
	}
	w.progress[runID] = p
	w.progMu.Unlock()
	w.signal()
}

func (w *Writer) signal() {
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

// Snapshot returns the latest published snapshot. It is never nil.
func (w *Writer) Snapshot() *Snapshot { return w.snap.Load() }

// Close stops accepting updates, waits for the writer to persist everything
// already queued and publish a final snapshot, and returns ctx.Err() if ctx
// ends first. Close is idempotent.
func (w *Writer) Close(ctx context.Context) error {
	w.mu.Lock()
	if !w.closed {
		w.closed = true
		close(w.ch)
	}
	w.mu.Unlock()
	select {
	case <-w.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (w *Writer) loop() {
	defer close(w.done)
	for {
		open := true
		select {
		case u, ok := <-w.ch:
			open = ok
			if ok {
				w.apply(u)
			}
		case <-w.wake:
		}
		// Capture progress first so its preceding Begin is included in
		// this batch. Only this goroutine consumes ch. Limit the drain to
		// the current backlog so continuous refills cannot starve snapshots.
		w.progMu.Lock()
		pending := w.progress
		w.progress = make(map[string]progressUpdate)
		w.progMu.Unlock()
		for n := len(w.ch); n > 0; n-- {
			w.apply(<-w.ch)
		}
		w.applyProgress(pending)
		w.reportDrops()
		w.publish()
		if !open {
			return
		}
	}
}

func (w *Writer) apply(u update) {
	id := u.sum.RunID
	rs := w.runs[id]
	if rs == nil {
		if ValidateRunID(id) != nil || !w.isReserved(id) {
			w.warn(fmt.Errorf("telemetry: ignore update for unknown run %q", id))
			return
		}
		rs = &runState{}
		w.runs[id] = rs
	}
	// Progress fields belong to the writer; keep them while the run stays
	// in the same stage and the update does not set its own.
	if u.sum.ProgressNote == "" && u.sum.CurrentTurn == 0 &&
		u.sum.Status == StatusRunning && u.sum.Stage == rs.sum.Stage {
		u.sum.ProgressNote = rs.sum.ProgressNote
		u.sum.CurrentTurn = rs.sum.CurrentTurn
	}
	if u.sum.Stage != rs.sum.Stage {
		rs.stageSince = u.sum.UpdatedAt
	}
	rs.sum = u.sum
	w.aggDirty = true
	w.persist(rs, u.ev)
}

func (w *Writer) applyProgress(pending map[string]progressUpdate) {
	ids := make([]string, 0, len(pending))
	for id := range pending {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		rs := w.runs[id]
		if rs == nil || rs.sum.Status != StatusRunning {
			continue
		}
		p := pending[id]
		// A later stage transition can overtake coalesced progress.
		if p.at.Before(rs.stageSince) {
			continue
		}
		rs.sum.ProgressNote = p.note
		rs.sum.CurrentTurn = p.turn
		if p.at.After(rs.sum.UpdatedAt) {
			rs.sum.UpdatedAt = p.at
		}
		w.persist(rs, &Event{Time: p.at, Type: EventProgress, Stage: rs.sum.Stage, Note: p.note, Turn: p.turn})
	}
}

// persist writes the run summary and appends ev. Failures are counted and
// warned about; the in-memory state stays authoritative and the next update
// of the run retries the full summary.
func (w *Writer) persist(rs *runState, ev *Event) {
	id := rs.sum.RunID
	if !rs.created {
		// Only recovered runs and successful creates establish ownership.
		if err := w.be.CreateRunDir(id); err != nil {
			w.storageFailed(err)
			return
		}
		rs.created = true
	}
	if err := w.be.WriteSummary(rs.sum); err != nil {
		w.storageFailed(err)
		return
	}
	if ev != nil {
		if err := w.be.AppendEvent(id, *ev); err != nil {
			w.storageFailed(err)
			return
		}
	}
	w.storageOK()
}

// storageFailed warns on the first failure of a streak only, so a broken
// disk cannot flood the log.
func (w *Writer) storageFailed(err error) {
	w.storageErrors++
	w.lastErr = err.Error()
	w.failing++
	if w.failing == 1 {
		w.warn(fmt.Errorf("telemetry storage failed, continuing without it: %w", err))
	}
}

func (w *Writer) storageOK() {
	if w.failing > 0 {
		w.warn(fmt.Errorf("telemetry storage recovered after %d failed writes", w.failing))
		w.failing = 0
	}
}

func (w *Writer) reportDrops() {
	d := w.dropped.Load()
	if d > w.reportedDrops {
		w.warn(fmt.Errorf("telemetry queue full: dropped %d updates", d-w.reportedDrops))
		w.reportedDrops = d
	}
}

func (w *Writer) warn(err error) {
	if w.opts.Warn != nil {
		w.opts.Warn(err)
	}
}

// publish builds and atomically publishes a new immutable snapshot.
func (w *Writer) publish() {
	all := make([]RunSummary, 0, len(w.runs))
	for _, rs := range w.runs {
		all = append(all, rs.sum)
	}
	if w.aggDirty {
		w.agg = Aggregate(all)
		w.aggDirty = false
	}
	snap := &Snapshot{
		GeneratedAt: w.opts.Now().UTC(),
		Active:      []RunSummary{},
		Recent:      []RunSummary{},
		Aggregates:  w.agg,
		Health: TelemetryHealth{
			DroppedUpdates:    w.dropped.Load(),
			CoalescedProgress: w.coalesced.Load(),
			StorageErrors:     w.storageErrors,
			LastError:         w.lastErr,
		},
	}
	var recent []RunSummary
	for i := range all {
		if all[i].Status == StatusRunning {
			snap.Active = append(snap.Active, cloneSummary(all[i]))
		} else {
			recent = append(recent, all[i])
		}
	}
	sort.Slice(snap.Active, func(i, j int) bool {
		a, b := snap.Active[i], snap.Active[j]
		if a.Slot != b.Slot {
			return a.Slot < b.Slot
		}
		if !a.StartedAt.Equal(b.StartedAt) {
			return a.StartedAt.Before(b.StartedAt)
		}
		return a.RunID < b.RunID
	})
	sort.Slice(recent, func(i, j int) bool {
		a, b := recent[i], recent[j]
		if !a.UpdatedAt.Equal(b.UpdatedAt) {
			return a.UpdatedAt.After(b.UpdatedAt)
		}
		return a.RunID > b.RunID
	})
	if len(recent) > w.opts.RecentLimit {
		recent = recent[:w.opts.RecentLimit]
	}
	for i := range recent {
		snap.Recent = append(snap.Recent, cloneSummary(recent[i]))
	}
	w.snap.Store(snap)
}

// cloneSummary deep-copies r so the writer and its readers never share
// mutable memory with callers.
func cloneSummary(r RunSummary) RunSummary {
	r.FinishedAt = clonePtr(r.FinishedAt)
	if r.Steps != nil {
		steps := make([]Step, len(r.Steps))
		for i := range r.Steps {
			steps[i] = cloneStep(r.Steps[i])
		}
		r.Steps = steps
	}
	return r
}

func cloneStep(s Step) Step {
	s.StartedAt = utcPtr(s.StartedAt)
	s.FinishedAt = utcPtr(s.FinishedAt)
	s.NumTurns = clonePtr(s.NumTurns)
	s.InputTokens = clonePtr(s.InputTokens)
	s.OutputTokens = clonePtr(s.OutputTokens)
	s.CostUSD = clonePtr(s.CostUSD)
	return s
}

func clonePtr[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

// truncateUTF8 cuts s to at most n bytes without splitting a rune.
func truncateUTF8(s string, n int) string {
	if len(s) <= n {
		return s
	}
	s = s[:n]
	for len(s) > 0 {
		r, size := utf8.DecodeLastRuneInString(s)
		if r != utf8.RuneError || size > 1 {
			break
		}
		s = s[:len(s)-1]
	}
	return s
}
