package store

import (
	"context"
	"errors"
	"fmt"
	"os"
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
	WriteState(st FactoryState) error
	AppendProviderEvent(e ProviderEvent) error
}

// Ticker delivers heartbeat ticks. It mirrors *time.Ticker so tests can
// drive the heartbeat with a fake clock.
type Ticker interface {
	// C returns the channel on which ticks are delivered.
	C() <-chan time.Time
	// Stop turns off the ticker. No ticks are delivered afterwards.
	Stop()
}

type realTicker struct{ t *time.Ticker }

func (r realTicker) C() <-chan time.Time { return r.t.C }
func (r realTicker) Stop()               { r.t.Stop() }

func newRealTicker(d time.Duration) Ticker { return realTicker{time.NewTicker(d)} }

// WriterOptions configures a Writer. Zero values select defaults.
type WriterOptions struct {
	// QueueSize bounds queued ordinary updates (running summaries and provider
	// transitions) and, separately, pending progress IDs. Terminal run
	// summaries are admitted against a separate reserve of the same size, so
	// a full ordinary queue never rejects a run's final summary.
	QueueSize int
	// RecentLimit bounds the finished runs listed in a snapshot.
	RecentLimit int
	// Now returns the current time (time.Now by default).
	Now func() time.Time
	// Warn receives dropped-update and storage warnings. It is called only
	// from the writer goroutine, never from callers of Begin, Update or
	// Progress. Nil discards warnings.
	Warn func(error)

	// Repository is the normalized owner/repo published in state.json.
	Repository string
	// PID is the process ID published in state.json (os.Getpid by default).
	PID int
	// Slots is the configured slot capacity published in state.json.
	Slots int
	// DashboardAddr is the optional live dashboard address published in
	// state.json.
	DashboardAddr string
	// HeartbeatInterval is the period of state.json refreshes while the
	// factory runs (DefaultHeartbeatInterval by default). The heartbeat is
	// independent of worker activity and GitHub polling.
	HeartbeatInterval time.Duration
	// NewTicker creates the heartbeat ticker (a time.Ticker by default).
	NewTicker func(time.Duration) Ticker
	// ProviderHistory seeds the provider transitions shown in snapshots, for
	// example the history stored by a previous process. It never restores an
	// active pause.
	ProviderHistory []ProviderEvent
	// ProviderHistoryLimit bounds the transitions kept in a snapshot
	// (DefaultProviderHistoryLimit by default).
	ProviderHistoryLimit int
	// OnSnapshot, if set, receives every snapshot published because of
	// startup, run updates, progress or shutdown, for example to render
	// HTML. Heartbeat-only ticks never call it. It is called only from the
	// writer goroutine and must not block for long.
	OnSnapshot func(*Snapshot)
}

// TelemetryHealth reports telemetry losses since the writer started.
type TelemetryHealth struct {
	// DroppedUpdates counts updates rejected because their queue was full,
	// terminal run summaries rejected by a full reserve included.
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
	// Providers lists the most recent provider pause transitions, oldest
	// first. It is history only: a pause of a previous process is never
	// reinstated.
	Providers []ProviderEvent `json:"providers"`
}

// update is a full replacement of a run summary with an optional event.
type update struct {
	sum RunSummary
	ev  *Event
	// prov, when set, is a provider transition and sum is unused.
	prov *ProviderEvent
	// terminal marks a finished run summary, admitted against the reserve.
	terminal bool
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
//
// Accepted updates wait in one FIFO channel, so a run's updates are applied in
// the order they were accepted. Its capacity is the ordinary queue (QueueSize)
// plus an equal reserve that only terminal run summaries use; qmu counts both
// shares so neither can crowd out the other.
type Writer struct {
	st   *Store
	be   backend
	opts WriterOptions

	ch   chan update
	wake chan struct{}
	done chan struct{}

	qmu      sync.Mutex // guards the counts of accepted, not yet dequeued updates
	ordinary int
	terminal int
	reserve  int

	mu     sync.RWMutex // guards closed against sends on a closed channel
	closed bool

	ticker   Ticker
	stopOnce sync.Once

	idMu     sync.Mutex
	reserved map[string]struct{}

	progMu   sync.Mutex
	progress map[string]progressUpdate

	dropped         atomic.Int64 // rejected ordinary updates and progress IDs
	droppedTerminal atomic.Int64 // rejected terminal run summaries
	coalesced       atomic.Int64
	snap            atomic.Pointer[Snapshot]
	state           atomic.Pointer[FactoryState]
	startedAt       time.Time

	// State below is owned by the writer goroutine.
	runs          map[string]*runState
	agg           Aggregates
	runDirty      bool
	active        []*runState
	recent        []*runState
	storageErrors int64
	failing       int64
	lastErr       string
	reportedDrops int64
	reportedTerm  int64
	stateDirty    bool
	stateFailing  int64
	providers     []ProviderEvent
}

// NewWriter starts the telemetry writer for st, seeded with the runs found
// by Recover so statistics are rebuilt from stored summaries exactly once. An
// initial snapshot is published before NewWriter returns.
func NewWriter(st *Store, rec Recovery, opts WriterOptions) (*Writer, error) {
	ids, err := st.RunIDs()
	if err != nil {
		return nil, err
	}
	if opts.ProviderHistory == nil {
		limit := opts.ProviderHistoryLimit
		if limit <= 0 {
			limit = DefaultProviderHistoryLimit
		}
		hist, skipped, herr := st.ReadProviderEvents(limit)
		opts.ProviderHistory = hist
		// The writer goroutine has not started, so this is the only caller.
		if herr != nil && opts.Warn != nil {
			opts.Warn(fmt.Errorf("telemetry provider history unreadable, starting without it: %w", herr))
		}
		if skipped > 0 && opts.Warn != nil {
			opts.Warn(fmt.Errorf("telemetry provider history: ignored %d unreadable lines", skipped))
		}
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
	if opts.PID <= 0 {
		opts.PID = os.Getpid()
	}
	if opts.HeartbeatInterval <= 0 {
		opts.HeartbeatInterval = DefaultHeartbeatInterval
	}
	if opts.NewTicker == nil {
		opts.NewTicker = newRealTicker
	}
	if opts.ProviderHistoryLimit <= 0 {
		opts.ProviderHistoryLimit = DefaultProviderHistoryLimit
	}
	w := &Writer{
		st:       st,
		be:       be,
		opts:     opts,
		ch:       make(chan update, 2*opts.QueueSize),
		reserve:  opts.QueueSize,
		wake:     make(chan struct{}, 1),
		done:     make(chan struct{}),
		reserved: make(map[string]struct{}, len(ids)+len(runs)),
		progress: map[string]progressUpdate{},
		runs:     make(map[string]*runState, len(runs)),
		runDirty: true,
	}
	w.startedAt = opts.Now().UTC()
	for _, e := range tailProviderEvents(opts.ProviderHistory, opts.ProviderHistoryLimit) {
		w.providers = append(w.providers, cloneProviderEvent(e))
	}
	// The ticker exists before the goroutine starts so Close can stop it
	// before the writer drains pending updates.
	w.ticker = opts.NewTicker(opts.HeartbeatInterval)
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
// dropped because its queue is full or the writer is closed. Because each
// update replaces the whole summary, a dropped running update loses only its
// event.
//
// A finished summary (see RunSummary.Finished) is terminal: it is admitted
// against a bounded reserve that running updates cannot fill, so only a full
// reserve rejects it. Such a loss is counted in TelemetryHealth.DroppedUpdates
// and reported by its own warning; the caller's outcome is unaffected. Once a
// run has a terminal summary, later non-terminal updates and progress for it
// are ignored.
//
// True means accepted, not persisted: the writer goroutine stores it later and
// storage failures are counted in TelemetryHealth.StorageErrors. Close waits
// for the writer to attempt every accepted update, not for it to succeed.
func (w *Writer) Update(r RunSummary, ev *Event) bool {
	now := w.opts.Now().UTC()
	r.UpdatedAt = now
	if ev != nil {
		e := *ev
		if e.Step != nil {
			st := cloneStep(*e.Step)
			e.Step = &st
		}
		if e.Resume != nil {
			resume := *e.Resume
			e.Resume = &resume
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

// RecordProvider queues a sanitized provider pause transition for history.
// A zero Time defaults to now. It never blocks: it returns false if the
// transition was dropped because the queue is full or the writer is closed.
func (w *Writer) RecordProvider(e ProviderEvent) bool {
	if e.Time.IsZero() {
		e.Time = w.opts.Now()
	}
	e = cloneProviderEvent(e)
	return w.sendUpdate(update{prov: &e})
}

func (w *Writer) send(r RunSummary, ev *Event) bool {
	return w.sendUpdate(update{sum: r, ev: ev, terminal: r.Finished()})
}

func (w *Writer) sendUpdate(u update) bool {
	w.mu.RLock()
	defer w.mu.RUnlock()
	if w.closed {
		return false
	}
	if w.admit(u) {
		return true
	}
	if u.terminal {
		w.droppedTerminal.Add(1)
	} else {
		w.dropped.Add(1)
	}
	w.signal()
	return false
}

// admit enqueues u if its share of the queue has room. The counts cover every
// accepted update until the writer dequeues it, so the channel, sized for both
// shares, never fills and the send below cannot block.
func (w *Writer) admit(u update) bool {
	w.qmu.Lock()
	defer w.qmu.Unlock()
	n, limit := &w.ordinary, w.opts.QueueSize
	if u.terminal {
		n, limit = &w.terminal, w.reserve
	}
	if *n >= limit {
		return false
	}
	*n++
	w.ch <- u
	return true
}

// dequeued releases the queue share held by u. Only the writer goroutine
// calls it, right after receiving u.
func (w *Writer) dequeued(u update) {
	w.qmu.Lock()
	if u.terminal {
		w.terminal--
	} else {
		w.ordinary--
	}
	w.qmu.Unlock()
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

// Now returns the writer's current time in UTC, so callers timestamp steps
// with the same clock as the stored records.
func (w *Writer) Now() time.Time { return w.opts.Now().UTC() }

// Snapshot returns the latest published snapshot. It is never nil.
func (w *Writer) Snapshot() *Snapshot { return w.snap.Load() }

// State returns the factory state most recently built for state.json, or
// false before the writer goroutine published the initial state. The state
// is returned even if writing it to disk failed.
func (w *Writer) State() (FactoryState, bool) {
	st := w.state.Load()
	if st == nil {
		return FactoryState{}, false
	}
	return cloneState(*st), true
}

// Close stops accepting updates and heartbeats, then waits for the writer to
// attempt every update already accepted, terminal reserve included, publish a
// final snapshot and attempt a stopped state.json. It waits for attempts, not
// for storage to succeed; failures are counted in TelemetryHealth. It returns
// ctx.Err() if ctx ends first, and the writer keeps writing in the background:
// a nil return is the only sign that it stopped. Callers release the
// repository lock only after Close returns nil. After a ctx error they must
// keep the lock and call Close again, for example with context.Background()
// in a single waiter, until it returns nil. Close is idempotent.
func (w *Writer) Close(ctx context.Context) error {
	w.mu.Lock()
	if !w.closed {
		w.closed = true
		// Stop heartbeats first: the writer then drains pending updates and
		// publishes the stopped state last.
		w.stopTicker()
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

// stopTicker stops the heartbeat ticker exactly once.
func (w *Writer) stopTicker() { w.stopOnce.Do(w.ticker.Stop) }

func (w *Writer) loop() {
	defer close(w.done)
	defer w.stopTicker()
	// Startup publishes immediately, before any worker event.
	w.notify()
	w.writeState(ProcessRunning)
	for {
		open := true
		select {
		case u, ok := <-w.ch:
			open = ok
			if ok {
				w.dequeued(u)
				w.apply(u)
			}
		case <-w.wake:
		case <-w.ticker.C():
			// A heartbeat alone refreshes only state.json: no snapshot
			// callback and no run history. Close stops heartbeats; a tick
			// already delivered before the stop is ignored.
			if !w.isClosed() {
				w.writeState(ProcessRunning)
			}
			continue
		}
		// Capture progress first so its preceding Begin is included in
		// this batch. Only this goroutine consumes ch. Limit the drain to
		// the current backlog so continuous refills cannot starve snapshots.
		w.progMu.Lock()
		pending := w.progress
		w.progress = make(map[string]progressUpdate)
		w.progMu.Unlock()
		for n := len(w.ch); n > 0; n-- {
			u := <-w.ch
			w.dequeued(u)
			w.apply(u)
		}
		w.applyProgress(pending)
		w.reportDrops()
		w.publish()
		w.notify()
		if !open {
			w.writeState(ProcessStopped)
			return
		}
		// After Close begins only the final stopped state is written.
		if w.stateDirty && !w.isClosed() {
			w.writeState(ProcessRunning)
		}
	}
}

func (w *Writer) notify() {
	if w.opts.OnSnapshot != nil {
		w.opts.OnSnapshot(w.snap.Load())
	}
}

// writeState builds state.json from the latest snapshot and writes it.
// Failures are counted like other storage errors and republished in the
// snapshot health without calling OnSnapshot, so HTML and run history stay
// untouched; the next heartbeat retries.
func (w *Writer) writeState(status ProcessStatus) {
	snap := w.snap.Load()
	since := make(map[string]time.Time, len(snap.Active))
	for _, r := range snap.Active {
		if rs := w.runs[r.RunID]; rs != nil {
			since[r.RunID] = rs.stageSince
		}
	}
	st := buildState(FactoryState{
		Repository:    w.opts.Repository,
		PID:           w.opts.PID,
		StartedAt:     w.startedAt,
		HeartbeatAt:   w.opts.Now().UTC(),
		Status:        status,
		Slots:         w.opts.Slots,
		DashboardAddr: w.opts.DashboardAddr,
	}, snap.Active, since)
	w.stateDirty = false
	w.state.Store(&st)
	// state.json keeps its own failure streak so its warnings do not
	// interleave with those of run history.
	if err := w.be.WriteState(cloneState(st)); err != nil {
		w.storageErrors++
		w.lastErr = err.Error()
		w.stateFailing++
		if w.stateFailing == 1 {
			w.warn(fmt.Errorf("telemetry state.json write failed, continuing without it: %w", err))
		}
		w.publish()
		return
	}
	if w.stateFailing > 0 {
		w.warn(fmt.Errorf("telemetry state.json recovered after %d failed writes", w.stateFailing))
		w.stateFailing = 0
	}
}

func (w *Writer) apply(u update) {
	if u.prov != nil {
		w.applyProvider(*u.prov)
		return
	}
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
	// A finished run never returns to running: a stale update accepted after
	// its terminal summary must not resurrect it or count it twice.
	if rs.sum.Finished() && !u.sum.Finished() {
		w.warn(fmt.Errorf("telemetry: ignore running update for finished run %q", id))
		return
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
	w.runDirty = true
	w.stateDirty = true
	w.persist(rs, u.ev)
}

// applyProvider keeps the transition in the snapshot history and appends it
// to provider-events.jsonl. A failed append keeps the in-memory history.
func (w *Writer) applyProvider(e ProviderEvent) {
	w.providers = append(w.providers, e)
	if n := len(w.providers) - w.opts.ProviderHistoryLimit; n > 0 {
		w.providers = append([]ProviderEvent(nil), w.providers[n:]...)
	}
	if err := w.be.AppendProviderEvent(e); err != nil {
		w.storageFailed(err)
		return
	}
	w.storageOK()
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

// reportDrops warns about rejected updates. Lost terminal summaries get their
// own warning because, unlike a dropped running update, nothing later repairs
// them.
func (w *Writer) reportDrops() {
	d, term := w.dropped.Load(), w.droppedTerminal.Load()
	if d > w.reportedDrops {
		w.warn(fmt.Errorf("telemetry queue full: dropped %d updates", d-w.reportedDrops))
		w.reportedDrops = d
	}
	if term > w.reportedTerm {
		w.warn(fmt.Errorf("telemetry terminal reserve full: lost %d final run summaries; those runs can stay running until a restart marks them interrupted", term-w.reportedTerm))
		w.reportedTerm = term
	}
}

func (w *Writer) warn(err error) {
	if w.opts.Warn != nil {
		w.opts.Warn(err)
	}
}

// publish builds and atomically publishes a new immutable snapshot.
func (w *Writer) publish() {
	if w.runDirty {
		w.rebuildRuns()
	}
	snap := &Snapshot{
		GeneratedAt: w.opts.Now().UTC(),
		Active:      make([]RunSummary, len(w.active)),
		Recent:      make([]RunSummary, len(w.recent)),
		Aggregates:  w.agg,
		Health: TelemetryHealth{
			DroppedUpdates:    w.dropped.Load() + w.droppedTerminal.Load(),
			CoalescedProgress: w.coalesced.Load(),
			StorageErrors:     w.storageErrors,
			LastError:         w.lastErr,
		},
		Providers: make([]ProviderEvent, 0, len(w.providers)),
	}
	for _, e := range w.providers {
		snap.Providers = append(snap.Providers, cloneProviderEvent(e))
	}
	for i, rs := range w.active {
		snap.Active[i] = cloneSummary(rs.sum)
	}
	for i, rs := range w.recent {
		snap.Recent[i] = cloneSummary(rs.sum)
	}
	w.snap.Store(snap)
}

// Progress changes only active runs' notes, turns and update times. None
// affect aggregates or display order, so keep the ordered writer-owned
// references until the next full run update.
func (w *Writer) rebuildRuns() {
	all := make([]RunSummary, 0, len(w.runs))
	w.active = w.active[:0]
	var recent []*runState
	for _, rs := range w.runs {
		all = append(all, rs.sum)
		if rs.sum.Status == StatusRunning {
			w.active = append(w.active, rs)
		} else {
			recent = append(recent, rs)
		}
	}
	w.agg = Aggregate(all)
	sort.Slice(w.active, func(i, j int) bool {
		a, b := &w.active[i].sum, &w.active[j].sum
		if a.Slot != b.Slot {
			return a.Slot < b.Slot
		}
		if !a.StartedAt.Equal(b.StartedAt) {
			return a.StartedAt.Before(b.StartedAt)
		}
		return a.RunID < b.RunID
	})
	sort.Slice(recent, func(i, j int) bool {
		a, b := &recent[i].sum, &recent[j].sum
		if !a.UpdatedAt.Equal(b.UpdatedAt) {
			return a.UpdatedAt.After(b.UpdatedAt)
		}
		return a.RunID > b.RunID
	})
	if len(recent) > w.opts.RecentLimit {
		recent = recent[:w.opts.RecentLimit]
	}
	w.recent = append(w.recent[:0], recent...)
	w.runDirty = false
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

func cloneState(st FactoryState) FactoryState {
	if st.SlotActivity != nil {
		slots := make([]SlotState, len(st.SlotActivity))
		for i, s := range st.SlotActivity {
			s.StartedAt = clonePtr(s.StartedAt)
			s.StageSince = clonePtr(s.StageSince)
			slots[i] = s
		}
		st.SlotActivity = slots
	}
	return st
}

func cloneStep(s Step) Step {
	s.StartedAt = utcPtr(s.StartedAt)
	s.FinishedAt = utcPtr(s.FinishedAt)
	s.NumTurns = clonePtr(s.NumTurns)
	s.InputTokens = clonePtr(s.InputTokens)
	s.OutputTokens = clonePtr(s.OutputTokens)
	s.CostUSD = clonePtr(s.CostUSD)
	if s.ACP != nil {
		a := *s.ACP
		a.CachedReadTokens = clonePtr(a.CachedReadTokens)
		a.CachedWriteTokens = clonePtr(a.CachedWriteTokens)
		a.ThoughtTokens = clonePtr(a.ThoughtTokens)
		a.TotalTokens = clonePtr(a.TotalTokens)
		s.ACP = &a
	}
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
