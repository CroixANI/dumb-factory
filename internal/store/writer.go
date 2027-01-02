package store

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

const (
	DefaultQueueSize     = 256
	DefaultRecentLimit   = 50
	MaxProgressNoteBytes = 512
)

var ErrWriterClosed = errors.New("telemetry writer closed")

type backend interface {
	CreateRunDir(id string) error
	WriteSummary(r RunSummary) error
	AppendEvent(runID string, e Event) error
	WriteState(st FactoryState) error
	AppendProviderEvent(e ProviderEvent) error
	WriteReleases(o ReleaseObservation) error
	WriteReviews(o ReviewObservation) error
	WriteLimits(limits []ProviderLimits) error
	writeTaskData(data []byte) error
	WriteDaily(file DailyFile) error
}

type Ticker interface {
	C() <-chan time.Time
	Stop()
}

type realTicker struct{ t *time.Ticker }

func (r realTicker) C() <-chan time.Time { return r.t.C }
func (r realTicker) Stop()               { r.t.Stop() }

func newRealTicker(d time.Duration) Ticker { return realTicker{time.NewTicker(d)} }

type WriterOptions struct {
	QueueSize   int
	RecentLimit int
	Now         func() time.Time
	Warn        func(error)

	Repository           string
	Folder               string
	PID                  int
	Slots                int
	Continuous           bool
	DashboardAddr        string
	ToolVersions         []ToolVersion
	HeartbeatInterval    time.Duration
	NewTicker            func(time.Duration) Ticker
	ProviderHistory      []ProviderEvent
	ProviderHistoryLimit int
	Providers            []string
	OnSnapshot           func(*Snapshot)
	OnDrain              func(DrainReport)
	Releases             *ReleaseObservation
	Reviews              *ReviewObservation
	Limits               []ProviderLimits
	OwnerPRs             *OwnerPRs
	Agents               *ControlAgents
}

type TelemetryHealth struct {
	DroppedUpdates    int64  `json:"dropped_updates"`
	CoalescedProgress int64  `json:"coalesced_progress"`
	StorageErrors     int64  `json:"storage_errors"`
	LastError         string `json:"last_error,omitempty"`
}

type Snapshot struct {
	GeneratedAt   time.Time              `json:"generated_at"`
	UpdatedAt     time.Time              `json:"updated_at"`
	Status        ProcessStatus          `json:"status,omitempty"`
	DrainingSince *time.Time             `json:"draining_since,omitempty"`
	Active        []RunSummary           `json:"active"`
	Waiting       []RunSummary           `json:"waiting,omitempty"`
	Recent        []RunSummary           `json:"recent"`
	Aggregates    Aggregates             `json:"aggregates"`
	Health        TelemetryHealth        `json:"telemetry"`
	Providers     []ProviderEvent        `json:"providers"`
	Availability  []ProviderAvailability `json:"availability"`
	Tasks         TaskSummary            `json:"tasks"`
	Releases      *ReleaseOutcomes       `json:"releases,omitempty"`
	OwnerPRs      *OwnerPRs              `json:"owner_prs,omitempty"`
	Agents        *ControlAgents         `json:"agents,omitempty"`

	ProviderLimits []ProviderLimits `json:"provider_limits"`
}

type update struct {
	sum      RunSummary
	ev       *Event
	prov     *ProviderEvent
	releases *ReleaseObservation
	stall    *stallUpdate
	reviews  *ReviewObservation
	delivery *deliveryUpdate
	settle   *settleUpdate
	ownerPRs *ownerPRsUpdate
	terminal bool

	at        time.Time
	drain     bool
	stopSlots bool
	reasons   []freeSlotChange
}

type deliveryUpdate struct {
	runID    string
	evidence DeliveryEvidence
}

type settleUpdate struct {
	cycleID  string
	evidence DeliveryEvidence
}

type progressUpdate struct {
	note    string
	turn    int
	at      time.Time
	stageID string
	attempt int
}

func (p progressUpdate) appliesTo(active *Step) bool {
	if p.attempt == 0 {
		return true
	}
	return active != nil && active.StageID == p.stageID && active.Attempt == p.attempt
}

type runState struct {
	sum        RunSummary
	created    bool
	stageSince time.Time
}

type Writer struct {
	st   *Store
	be   backend
	opts WriterOptions

	ch   chan update
	wake chan struct{}
	done chan struct{}

	qmu            sync.Mutex
	ordinary       int
	terminal       int
	reserve        int
	drainQueued    bool
	slotStopQueued bool
	pendingReasons []freeSlotChange

	mu       sync.RWMutex
	closed   bool
	closedAt time.Time

	ticker   Ticker
	stopOnce sync.Once

	idMu     sync.Mutex
	reserved map[string]struct{}

	progMu        sync.Mutex
	progress      map[string]progressUpdate
	pendingLimits []pendingLimitReading
	pendingAgents *ControlAgents

	dropped         atomic.Int64
	droppedTerminal atomic.Int64
	coalesced       atomic.Int64
	snap            atomic.Pointer[Snapshot]
	unresolvedSnap  atomic.Pointer[[]UnresolvedDelivery]
	releases        atomic.Pointer[ReleaseObservation]
	reviews         atomic.Pointer[ReviewObservation]
	targetsSnap     atomic.Pointer[[]ReviewTarget]
	state           atomic.Pointer[FactoryState]
	startedAt       time.Time
	process         ProcessStatus
	drain           *drainState

	slotAt              time.Time
	slotCounts          slotCounts
	slotDispatchStopped bool

	runs            map[string]*runState
	cycles          *cycleIndex
	agg             Aggregates
	tasks           TaskSummary
	releaseOutcomes *ReleaseOutcomes
	limits          []ProviderLimits
	ownerPRs        *OwnerPRs
	agents          *ControlAgents
	daily           dailyHistory
	taskRecords     taskHistory
	unresolved      []UnresolvedDelivery
	targets         []ReviewTarget
	runDirty        bool
	active          []*runState
	recent          []*runState
	storageErrors   int64
	failing         int64
	lastErr         string
	reportedDrops   int64
	reportedTerm    int64
	stateDirty      bool
	stateFailing    int64
	providers       []ProviderEvent
	transitions     providerTransitions
	confirmed       map[string]time.Time
	changed         bool
	changedAt       time.Time
}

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
		if herr != nil && opts.Warn != nil {
			opts.Warn(fmt.Errorf("telemetry provider history unreadable, starting without it: %w", herr))
		}
		if skipped > 0 && opts.Warn != nil {
			opts.Warn(fmt.Errorf("telemetry provider history: ignored %d unreadable lines", skipped))
		}
	}
	if opts.Releases == nil {
		cached, rerr := st.ReadReleases()
		if rerr != nil && opts.Warn != nil {
			opts.Warn(fmt.Errorf("telemetry release observations unreadable, starting without them: %w", rerr))
		}
		opts.Releases = cached
	}
	if opts.Reviews == nil {
		cached, rerr := st.ReadReviews()
		if rerr != nil && opts.Warn != nil {
			opts.Warn(fmt.Errorf("telemetry review observations unreadable, starting without them: %w", rerr))
		}
		opts.Reviews = cached
	}
	if opts.Limits == nil {
		cached, lerr := st.ReadLimits()
		if lerr != nil && opts.Warn != nil {
			opts.Warn(fmt.Errorf("telemetry provider limits unreadable, starting without them: %w", lerr))
		}
		opts.Limits = cached
	}
	if opts.OwnerPRs == nil {
		if previous, serr := st.ReadState(); serr == nil {
			opts.OwnerPRs = previous.OwnerPRs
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
	opts.ToolVersions = slices.Clone(opts.ToolVersions)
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
		st:          st,
		be:          be,
		opts:        opts,
		ch:          make(chan update, 2*opts.QueueSize+2),
		reserve:     opts.QueueSize,
		wake:        make(chan struct{}, 1),
		done:        make(chan struct{}),
		reserved:    make(map[string]struct{}, len(ids)+len(runs)),
		progress:    map[string]progressUpdate{},
		runs:        make(map[string]*runState, len(runs)),
		cycles:      newCycleIndex(opts.Repository, runs),
		runDirty:    true,
		transitions: providerTransitions{},
		confirmed:   map[string]time.Time{},
		changed:     true,
		process:     ProcessRunning,
	}
	started := opts.Now()
	w.startedAt = started.UTC()
	if opts.Continuous {
		w.slotAt = started
	}
	for _, e := range tailProviderEvents(opts.ProviderHistory, opts.ProviderHistoryLimit) {
		w.providers = append(w.providers, cloneProviderEvent(e))
	}
	if opts.Releases != nil {
		cached := cloneReleaseObservation(*opts.Releases)
		w.releases.Store(&cached)
		w.releaseOutcomes = reconcileOutcomes(cached)
	}
	if opts.Reviews != nil {
		cached := cloneReviewObservation(*opts.Reviews)
		w.reviews.Store(&cached)
	}
	w.limits = normalizeLimits(opts.Limits)
	w.ownerPRs = opts.OwnerPRs.Clone()
	w.agents = clonePtr(opts.Agents)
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
	r.IssueTitle = boundIssueTitle(r.IssueTitle)
	r = w.st.normalized(cloneSummary(r))
	if len(r.StageTransitions) == 0 {
		r.RecordTransition(StageTransition{Time: r.StartedAt, Stage: r.Stage, Outcome: r.Status})
	}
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
		if e.Milestone != nil {
			m := *e.Milestone
			m.Time = m.Time.UTC()
			e.Milestone = &m
		}
		if e.CI != nil {
			ci := *e.CI
			ci.Time = ci.Time.UTC()
			e.CI = &ci
		}
		if e.ReviewRound != nil {
			rr := cloneReviewRound(*e.ReviewRound)
			e.ReviewRound = &rr
		}
		e.Delivery = cloneDelivery(e.Delivery)
		e.ChangeSize = clonePtr(e.ChangeSize)
		if e.ChangeSize != nil {
			e.ChangeSize.TestData = clonePtr(e.ChangeSize.TestData)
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

func (w *Writer) RecordProvider(e ProviderEvent) bool {
	if e.Time.IsZero() {
		e.Time = w.opts.Now()
	}
	e = cloneProviderEvent(e)
	return w.sendUpdate(update{prov: &e})
}

func (w *Writer) RecordDelivery(runID string, e DeliveryEvidence) bool {
	if e.At.IsZero() {
		e.At = w.opts.Now()
	}
	e.At = e.At.UTC()
	return w.sendUpdate(update{delivery: &deliveryUpdate{runID: runID, evidence: e}, terminal: true})
}

func (w *Writer) SettleCycle(cycleID string, e DeliveryEvidence) bool {
	e.At = e.At.UTC()
	return w.sendUpdate(update{settle: &settleUpdate{cycleID: cycleID, evidence: e}})
}

func (w *Writer) UnresolvedDeliveries() []UnresolvedDelivery {
	p := w.unresolvedSnap.Load()
	if p == nil {
		return nil
	}
	return slices.Clone(*p)
}

func (w *Writer) RecordReleases(o ReleaseObservation) bool {
	if o.ObservedAt.IsZero() {
		o.ObservedAt = w.opts.Now()
	}
	o = cloneReleaseObservation(o)
	return w.sendUpdate(update{releases: &o})
}

func (w *Writer) RecordMilestoneStall(number int, title string, at time.Time) bool {
	if at.IsZero() {
		at = w.opts.Now()
	}
	stall := ReleaseEscalation{MilestoneNumber: number, MilestoneTitle: title, Reason: EscalationMilestoneStalled, At: at}
	return w.sendUpdate(update{stall: &stallUpdate{milestone: number, stall: &stall}})
}

func (w *Writer) ClearMilestoneStall(number int) bool {
	return w.sendUpdate(update{stall: &stallUpdate{milestone: number}})
}

func (w *Writer) ReleaseObservation() (ReleaseObservation, bool) {
	o := w.releases.Load()
	if o == nil {
		return ReleaseObservation{}, false
	}
	return cloneReleaseObservation(*o), true
}

func (w *Writer) ReleaseOutcomes() (ReleaseOutcomes, bool) {
	o := w.releases.Load()
	if o == nil {
		return ReleaseOutcomes{}, false
	}
	return ReconcileReleases(*o), true
}

func (w *Writer) RecordReviews(o ReviewObservation) bool {
	if o.ObservedAt.IsZero() {
		o.ObservedAt = w.opts.Now()
	}
	o = cloneReviewObservation(o)
	return w.sendUpdate(update{reviews: &o})
}

func (w *Writer) RecordLimits(provider string, observedAt time.Time, entries []ProviderLimits) bool {
	completedAt := w.opts.Now().UTC()
	if observedAt.IsZero() {
		observedAt = completedAt
	}
	reading := CloneProviderLimits(entries)
	for i := range reading {
		reading[i].Provider, reading[i].ObservedAt = provider, observedAt
	}
	reading = normalizeLimits(reading)
	if len(reading) == 0 {
		return false
	}
	w.mu.RLock()
	defer w.mu.RUnlock()
	if w.closed {
		return false
	}
	w.progMu.Lock()
	w.pendingLimits = append(w.pendingLimits, pendingLimitReading{entries: reading, completedAt: completedAt})
	w.progMu.Unlock()
	w.signal()
	return true
}

func (w *Writer) SetAgents(agents ControlAgents) {
	w.mu.RLock()
	defer w.mu.RUnlock()
	if w.closed {
		return
	}
	w.progMu.Lock()
	w.pendingAgents = &agents
	w.progMu.Unlock()
	w.signal()
}

func (w *Writer) Refresh() { w.signal() }

func (w *Writer) Drain() bool {
	return w.sendUpdate(update{drain: true})
}

func (w *Writer) StopSlotDispatch() {
	if w.opts.Continuous {
		w.sendUpdate(update{stopSlots: true})
	}
}

func (w *Writer) ReviewObservation() (ReviewObservation, bool) {
	o := w.reviews.Load()
	if o == nil {
		return ReviewObservation{}, false
	}
	return cloneReviewObservation(*o), true
}

func (w *Writer) ReviewTargets() []ReviewTarget {
	p := w.targetsSnap.Load()
	if p == nil {
		return nil
	}
	out := slices.Clone(*p)
	for i := range out {
		out[i].ClosedAt = utcPtr(out[i].ClosedAt)
	}
	return out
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

func (w *Writer) admit(u update) bool {
	w.qmu.Lock()
	defer w.qmu.Unlock()
	if u.drain || u.stopSlots {
		queued := &w.drainQueued
		if u.stopSlots {
			queued = &w.slotStopQueued
		}
		if !*queued {
			*queued = true
			u.at = w.opts.Now()
			w.enqueue(u)
		}
		return true
	}
	n, limit := &w.ordinary, w.opts.QueueSize
	if u.terminal {
		n, limit = &w.terminal, w.reserve
	}
	if *n >= limit {
		return false
	}
	*n++
	if w.opts.Continuous || u.prov != nil {
		u.at = w.opts.Now()
	}
	w.enqueue(u)
	return true
}

func (w *Writer) enqueue(u update) {
	u.reasons, w.pendingReasons = w.pendingReasons, nil
	w.ch <- u
}

func (w *Writer) dequeued(u update) {
	if u.drain || u.stopSlots {
		return
	}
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

func (w *Writer) Progress(runID, note string, turn int) {
	w.queueProgress(runID, progressUpdate{note: note, turn: turn})
}

func (w *Writer) StepProgress(runID, stageID string, attempt int, note string, turn int) {
	if attempt <= 0 {
		return
	}
	w.queueProgress(runID, progressUpdate{note: note, turn: turn, stageID: stageID, attempt: attempt})
}

func (w *Writer) queueProgress(runID string, p progressUpdate) {
	p.note, p.at = truncateUTF8(p.note, MaxProgressNoteBytes), w.opts.Now().UTC()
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

func (w *Writer) Now() time.Time { return w.opts.Now().UTC() }

func (w *Writer) Snapshot() *Snapshot { return w.snap.Load() }

func (w *Writer) State() (FactoryState, bool) {
	st := w.state.Load()
	if st == nil {
		return FactoryState{}, false
	}
	return cloneState(*st), true
}

func (w *Writer) Close(ctx context.Context) error {
	w.mu.Lock()
	if !w.closed {
		w.closed = true
		if w.opts.Continuous {
			w.closedAt = w.opts.Now()
		}
		w.stopTicker()
		close(w.ch)
	}
	w.mu.Unlock()
	select {
	case <-w.done:
		return nil
	case <-ctx.Done():
	}
	select {
	case <-w.done:
		return nil
	default:
		return ctx.Err()
	}
}

func (w *Writer) stopTicker() { w.stopOnce.Do(w.ticker.Stop) }

func (w *Writer) loop() {
	defer close(w.done)
	defer w.stopTicker()
	w.initDaily()
	if w.opts.Continuous {
		w.updateSlotCounts(true)
	}
	w.notify()
	w.writeState(w.opts.Now(), true)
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
			if !w.isClosed() {
				if w.snap.Load().OwnerPRs.proofExpired(w.opts.Now()) {
					w.publish()
					w.notify()
				}
				w.writeState(w.opts.Now(), false)
			}
			continue
		}
		w.progMu.Lock()
		pending, limits, agents := w.progress, w.pendingLimits, w.pendingAgents
		w.progress = make(map[string]progressUpdate)
		w.pendingLimits, w.pendingAgents = nil, nil
		w.progMu.Unlock()
		for n := len(w.ch); n > 0; n-- {
			u := <-w.ch
			w.dequeued(u)
			w.apply(u)
		}
		w.flushFreeSlotReasons()
		w.applyProgress(pending)
		w.applyLimits(limits)
		w.applyAgents(agents)
		w.reportDrops()
		if !open {
			w.advanceSlotTime(w.closedAt)
			w.process, w.changed = ProcessStopped, true
		}
		w.publish()
		w.notify()
		if !open {
			w.writeState(w.opts.Now(), true)
			return
		}
		if now := w.opts.Now(); (w.stateDirty || w.daily.due(now)) && !w.isClosed() {
			w.writeState(now, false)
		}
	}
}

func (w *Writer) applyDrain(at time.Time) {
	if w.process != ProcessRunning {
		return
	}
	w.process, w.drain = ProcessDraining, &drainState{since: at}
	w.changed, w.stateDirty = true, true
}

func (w *Writer) drainingSince() *time.Time {
	if w.drain == nil {
		return nil
	}
	since := w.drain.since
	return &since
}

func (w *Writer) reportDrain(st FactoryState) {
	if w.drain == nil || w.opts.OnDrain == nil {
		return
	}
	if report, changed := w.drain.observe(st); changed {
		w.opts.OnDrain(report)
	}
}

func (w *Writer) notify() {
	if w.opts.OnSnapshot != nil {
		w.opts.OnSnapshot(w.snap.Load())
	}
}

func (w *Writer) writeState(now time.Time, forceDaily bool) {
	if w.opts.Continuous && w.process.Live() {
		w.mu.RLock()
		w.qmu.Lock()
		caughtUp := !w.closed && len(w.ch) == 0 && len(w.pendingReasons) == 0
		w.qmu.Unlock()
		w.mu.RUnlock()
		if caughtUp {
			w.advanceSlotTime(now)
		}
	}
	w.writeTasks(now)
	w.writeDaily(now, forceDaily)
	snap := w.snap.Load()
	since := make(map[string]time.Time, len(snap.Active))
	for _, r := range snap.Active {
		if rs := w.runs[r.RunID]; rs != nil {
			since[r.RunID] = rs.stageSince
		}
	}
	st := buildState(FactoryState{
		Repository:     w.opts.Repository,
		Folder:         w.opts.Folder,
		PID:            w.opts.PID,
		StartedAt:      w.startedAt,
		HeartbeatAt:    now.UTC(),
		Status:         w.process,
		DrainingSince:  w.drainingSince(),
		Slots:          w.opts.Slots,
		DashboardAddr:  w.opts.DashboardAddr,
		ToolVersions:   w.opts.ToolVersions,
		Today:          summarizeDay(snap.Aggregates.ByDay, now),
		AllTimeCostUSD: snap.Aggregates.Usage.CostUSD.Clone(),
	}, snap, since)
	w.stateDirty = false
	w.state.Store(&st)
	w.reportDrain(st)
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
	w.applyFreeSlotReasons(u.reasons)
	w.advanceSlotTime(u.at)
	if u.drain || u.stopSlots {
		if w.opts.Continuous {
			w.slotCounts.free = 0
			w.slotDispatchStopped = true
		}
		if u.drain {
			w.applyDrain(u.at.UTC())
		}
		return
	}
	if u.prov != nil {
		w.applyProvider(*u.prov, u.at)
		return
	}
	if u.delivery != nil {
		w.applyDelivery(*u.delivery)
		return
	}
	if u.settle != nil {
		w.applySettle(*u.settle)
		return
	}
	if u.releases != nil {
		w.applyReleases(*u.releases)
		return
	}
	if u.stall != nil {
		w.applyStall(*u.stall)
		return
	}
	if u.reviews != nil {
		w.applyReviews(*u.reviews)
		return
	}
	if u.ownerPRs != nil {
		w.applyOwnerPRs(*u.ownerPRs)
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
	if rs.sum.Finished() {
		if !u.sum.Finished() {
			w.warn(fmt.Errorf("telemetry: ignore running update for finished run %q", id))
		}
		return
	}
	assignmentChanged := u.sum.CurrentSlot() != rs.sum.CurrentSlot()
	slotsChanged := w.opts.Continuous && (assignmentChanged || u.sum.Status != rs.sum.Status || u.sum.Stage != rs.sum.Stage)
	keepProgress := !assignmentChanged && u.sum.ProgressNote == "" && u.sum.CurrentTurn == 0 &&
		u.sum.Status == StatusRunning && u.sum.Stage == rs.sum.Stage
	if assignmentChanged || u.sum.Stage != rs.sum.Stage {
		rs.stageSince = u.sum.UpdatedAt
	}
	w.identify(&rs.sum, &u.sum, u.ev)
	if keepProgress && !startsExecution(rs.sum.ActiveStep, u.sum.ActiveStep) {
		u.sum.ProgressNote = rs.sum.ProgressNote
		u.sum.CurrentTurn = rs.sum.CurrentTurn
	}
	if u.sum.Finished() {
		w.taskRecords.dirty = true
	}
	u.sum.Revision = nextRevision(rs.sum.Revision, u.sum.Revision)
	rs.sum = u.sum
	if slotsChanged {
		w.updateSlotCounts(!w.slotDispatchStopped)
	}
	recordConfirmations(w.confirmed, &rs.sum, w.startedAt)
	w.runDirty = true
	w.stateDirty = true
	w.changed = true
	w.persist(rs, u.ev)
}

func (w *Writer) identify(prev, next *RunSummary, ev *Event) {
	if prev.CycleID != "" {
		next.CycleID, next.RunSequence = prev.CycleID, prev.RunSequence
	}
	if next.RetryCause == "" {
		next.RetryCause, next.RetryStage = prev.RetryCause, prev.RetryStage
	}
	if next.MilestoneNumber <= 0 {
		next.MilestoneNumber = prev.MilestoneNumber
	}
	if next.FeatureNumber <= 0 {
		next.FeatureNumber = prev.FeatureNumber
	}
	if changes := canonicalChanges(next.ArchiveChanges); len(changes) > 0 {
		next.ArchiveChanges = changes
	} else {
		next.ArchiveChanges = slices.Clone(prev.ArchiveChanges)
	}
	if next.IssueTitle == "" {
		next.IssueTitle = prev.IssueTitle
	}
	next.IssueTitle = boundIssueTitle(next.IssueTitle)
	w.cycles.identify(next)
	assignStepIdentities(next)
	settleActiveStep(prev, next)
	assignStepIdentities(next)
	assignStepRetryCauses(next)
	assignActiveIdentity(next)
	assignTransitionOccurrences(next)
	reconcileReviewRounds(next)
	if ev != nil {
		stepIdentityFor(next, ev.Step)
	}
	next.Delivery = w.mergeDelivery(prev.Delivery, next)
	next.PRClosure = cloneDelivery(prev.PRClosure)
	next.ArchiveComparison = keepArchiveComparison(prev.ArchiveComparison, next.ArchiveComparison)
}

func (w *Writer) mergeDelivery(prev *DeliveryEvidence, next *RunSummary) *DeliveryEvidence {
	if next.Delivery == nil {
		return cloneDelivery(prev)
	}
	got, err := validDelivery(next, *next.Delivery, next.UpdatedAt)
	if err != nil {
		w.warn(fmt.Errorf("telemetry: ignore delivery evidence for run %q: %w", next.RunID, err))
		return cloneDelivery(prev)
	}
	return cloneDelivery(preferDelivery(prev, &got))
}

func (w *Writer) applyDelivery(d deliveryUpdate) {
	rs := w.runs[d.runID]
	if rs == nil {
		w.warn(fmt.Errorf("telemetry: ignore delivery evidence for unknown run %q", d.runID))
		return
	}
	got, err := validDelivery(&rs.sum, d.evidence, w.opts.Now().UTC())
	if err != nil {
		w.warn(fmt.Errorf("telemetry: ignore delivery evidence for run %q: %w", d.runID, err))
		return
	}
	switch {
	case got.Kind == DeliveryClosed:
		if rs.sum.PRClosure.closedPR(got.PRURL) {
			return
		}
		rs.sum.PRClosure = cloneDelivery(&got)
	case preferDelivery(rs.sum.Delivery, &got) == rs.sum.Delivery:
		return
	default:
		rs.sum.Delivery = cloneDelivery(&got)
		w.cycles.delivered(&rs.sum)
	}
	rs.sum.Revision = nextRevision(rs.sum.Revision, 0)
	w.taskRecords.dirty = true
	w.runDirty = true
	w.stateDirty = true
	w.changed = true
	w.persist(rs, &Event{
		Time: w.opts.Now().UTC(), Type: EventDelivery, Stage: rs.sum.Stage, Status: rs.sum.Status,
		BlueprintID: rs.sum.BlueprintID, Delivery: cloneDelivery(&got),
	})
}

func (w *Writer) applySettle(s settleUpdate) {
	e := s.evidence
	if e.Kind != DeliveryMerged && e.Kind != DeliveryClosed || e.At.IsZero() || e.PRURL == "" {
		w.warn(fmt.Errorf("telemetry: ignore reconciled delivery for cycle %q: %w: kind %q", s.cycleID, ErrUnsupportedDelivery, e.Kind))
		return
	}
	bound := boundRun(w.cycleRuns(s.cycleID))
	if bound == nil {
		w.warn(fmt.Errorf("telemetry: ignore reconciled delivery for cycle %q without a bound PR", s.cycleID))
		return
	}
	if !SamePR(bound.PRURL, e.PRURL) {
		w.warn(fmt.Errorf("telemetry: ignore reconciled delivery for cycle %q: %w: %s, cycle tracks %s", s.cycleID, ErrStaleDelivery, e.PRURL, bound.PRURL))
		return
	}
	w.applyDelivery(deliveryUpdate{runID: bound.RunID, evidence: e})
}

func (w *Writer) cycleRuns(id string) []*RunSummary {
	var out []*RunSummary
	for _, rs := range w.runs {
		if cycleKey(&rs.sum, w.cycles.cycleOf) == id {
			out = append(out, &rs.sum)
		}
	}
	orderCycleRuns(out)
	return out
}

func (w *Writer) applyProvider(e ProviderEvent, receivedAt time.Time) {
	w.changed = true
	w.stateDirty = true
	w.transitions.record(e, receivedAt)
	w.providers = append(w.providers, e)
	if n := len(w.providers) - w.opts.ProviderHistoryLimit; n > 0 {
		w.providers = append([]ProviderEvent(nil), w.providers[n:]...)
	}
	if w.opts.Continuous {
		w.updateSlotCounts(!w.slotDispatchStopped)
	}
	if err := w.be.AppendProviderEvent(e); err != nil {
		w.storageFailed(err)
		return
	}
	w.storageOK()
}

func (w *Writer) applyReleases(o ReleaseObservation) {
	if o.Repository == "" {
		o.Repository = w.opts.Repository
	}
	if w.opts.Repository != "" && !strings.EqualFold(o.Repository, w.opts.Repository) {
		w.warn(fmt.Errorf("telemetry: ignore release observations for repository %q", o.Repository))
		return
	}
	w.storeReleases(mergeReleaseObservation(w.releases.Load(), o))
}

func (w *Writer) applyStall(u stallUpdate) {
	merged, changed := applyStallUpdate(w.releases.Load(), u)
	if !changed {
		return
	}
	if merged.Repository == "" {
		merged.Repository = w.opts.Repository
	}
	w.storeReleases(merged)
}

func (w *Writer) storeReleases(merged ReleaseObservation) {
	w.releases.Store(&merged)
	outcomes := reconcileOutcomes(merged)
	if !sameReleaseOutcomes(w.releaseOutcomes, outcomes) {
		w.changed = true
	}
	w.releaseOutcomes = outcomes
	if err := w.be.WriteReleases(cloneReleaseObservation(merged)); err != nil {
		w.storageFailed(err)
		return
	}
	w.storageOK()
}

func (w *Writer) applyReviews(o ReviewObservation) {
	if o.Repository == "" {
		o.Repository = w.opts.Repository
	}
	if w.opts.Repository != "" && !strings.EqualFold(o.Repository, w.opts.Repository) {
		w.warn(fmt.Errorf("telemetry: ignore review observations for repository %q", o.Repository))
		return
	}
	merged := mergeReviewObservation(w.reviews.Load(), o)
	w.reviews.Store(&merged)
	if err := w.be.WriteReviews(cloneReviewObservation(merged)); err != nil {
		w.storageFailed(err)
		return
	}
	w.storageOK()
}

func (w *Writer) applyLimits(pending []pendingLimitReading) {
	if len(pending) == 0 {
		return
	}
	latest := map[string][]ProviderLimits{}
	now := w.opts.Now().UTC()
	for _, reading := range pending {
		entry := reading.entries[0]
		if olderLimitReading(latest[entry.Provider], entry, reading.completedAt) {
			continue
		}
		latest[entry.Provider] = reading.entries
		if !olderLimitReading(w.limits, entry, now) {
			w.recordDailyLimits(reading)
		}
	}
	limits, replaced := w.limits, false
	for _, reading := range latest {
		merged, accepted := replaceLimits(limits, reading, now)
		limits, replaced = merged, replaced || accepted
	}
	if !replaced {
		return
	}
	if !sameLimits(w.limits, limits) {
		w.changed = true
	}
	w.limits = limits
	if err := w.be.WriteLimits(CloneProviderLimits(limits)); err != nil {
		w.storageFailed(err)
		return
	}
	w.storageOK()
}

func (w *Writer) applyAgents(agents *ControlAgents) {
	if agents == nil || w.agents != nil && *w.agents == *agents {
		return
	}
	w.agents, w.changed = agents, true
}

func (w *Writer) applyProgress(pending map[string]progressUpdate) {
	ids := make([]string, 0, len(pending))
	for id := range pending {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		rs := w.runs[id]
		if rs == nil || rs.sum.Status != StatusRunning || rs.sum.SlotReleased() {
			continue
		}
		p := pending[id]
		if p.at.Before(rs.stageSince) || !p.appliesTo(rs.sum.ActiveStep) {
			continue
		}
		rs.sum.ProgressNote = p.note
		rs.sum.CurrentTurn = p.turn
		if p.at.After(rs.sum.UpdatedAt) {
			rs.sum.UpdatedAt = p.at
		}
		rs.sum.Revision = nextRevision(rs.sum.Revision, 0)
		w.changed = true
		w.persist(rs, &Event{Time: p.at, Type: EventProgress, Stage: rs.sum.Stage, Note: p.note, Turn: p.turn})
	}
}

func (w *Writer) persist(rs *runState, ev *Event) {
	id := rs.sum.RunID
	if !rs.created {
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
		ev.Slot = rs.sum.CurrentSlot()
		if ev.Step != nil {
			ev.Slot = ev.Step.Slot
		}
		if err := w.be.AppendEvent(id, *ev); err != nil {
			w.storageFailed(err)
			return
		}
	}
	w.storageOK()
}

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

func (w *Writer) publish() {
	now := w.opts.Now().UTC()
	if w.runDirty || w.agg.Last7Days == nil || w.agg.Last7Days.To != now.Format(DayLayout) {
		w.rebuildRuns(now)
	}
	health := TelemetryHealth{
		DroppedUpdates:    w.dropped.Load() + w.droppedTerminal.Load(),
		CoalescedProgress: w.coalesced.Load(),
		StorageErrors:     w.storageErrors,
		LastError:         w.lastErr,
	}
	if prev := w.snap.Load(); w.changed || prev == nil || prev.Health != health || prev.OwnerPRs.proofExpired(now) {
		w.changedAt = now
		w.changed = false
	}
	snap := &Snapshot{
		GeneratedAt:   now,
		UpdatedAt:     w.changedAt,
		Status:        w.process,
		DrainingSince: w.drainingSince(),
		Active:        make([]RunSummary, 0, len(w.active)),
		Recent:        make([]RunSummary, len(w.recent)),
		Aggregates:    w.agg,
		Health:        health,
		Providers:     make([]ProviderEvent, 0, len(w.providers)),
		Tasks:         cloneTaskSummary(w.tasks),
		Releases:      w.releaseOutcomes,
		OwnerPRs:      projectOwnerPRs(w.ownerPRs, w.runs, now),
		Agents:        clonePtr(w.agents),

		ProviderLimits: CloneProviderLimits(w.limits),
	}
	snap.Tasks.advance(snap.GeneratedAt)
	for _, e := range w.providers {
		snap.Providers = append(snap.Providers, cloneProviderEvent(e))
	}
	for _, rs := range w.active {
		if rs.sum.SlotReleased() {
			snap.Waiting = append(snap.Waiting, snapshotSummary(rs.sum))
		} else {
			snap.Active = append(snap.Active, snapshotSummary(rs.sum))
		}
	}
	for i, rs := range w.recent {
		snap.Recent[i] = snapshotSummary(rs.sum)
	}
	snap.Availability = buildAvailability(w.opts.Providers, w.transitions, w.confirmed, snap.Active)
	unresolved := slices.Clone(w.unresolved)
	w.unresolvedSnap.Store(&unresolved)
	targets := slices.Clone(w.targets)
	w.targetsSnap.Store(&targets)
	w.snap.Store(snap)
}

func (w *Writer) rebuildRuns(now time.Time) {
	all := make([]RunSummary, 0, len(w.runs))
	w.active = w.active[:0]
	var recent []*runState
	for _, rs := range w.runs {
		all = append(all, rs.sum)
		w.taskRecords.observeStart(rs.sum.StartedAt)
		if rs.sum.Status == StatusRunning {
			w.active = append(w.active, rs)
		} else {
			recent = append(recent, rs)
		}
	}
	w.agg = Aggregate(all, now)
	outcomes := ReduceCycles(all, w.cycles.cycleOf, now)
	w.unresolved = UnresolvedDeliveries(outcomes)
	w.targets = reviewTargets(w.runs, normalizedRepo(w.opts.Repository))
	w.tasks = SummarizeTasks(outcomes, 0)
	if len(w.taskRecords.history) != len(w.tasks.History) {
		w.taskRecords.dirty = true
	}
	w.taskRecords.history = w.tasks.History
	w.tasks.limitHistory(w.opts.RecentLimit)
	sort.Slice(w.active, func(i, j int) bool {
		return activeRunLess(&w.active[i].sum, &w.active[j].sum)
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

func activeRunLess(a, b *RunSummary) bool {
	if a.CurrentSlot() != b.CurrentSlot() {
		return a.CurrentSlot() < b.CurrentSlot()
	}
	if !a.StartedAt.Equal(b.StartedAt) {
		return a.StartedAt.Before(b.StartedAt)
	}
	return a.RunID < b.RunID
}

func snapshotSummary(r RunSummary) RunSummary {
	r.Phases = nil
	return cloneSummary(r)
}

func cloneSummary(r RunSummary) RunSummary {
	r.Phases = cloneRunPhases(r.Phases)
	r.SlotTransitions = slices.Clone(r.SlotTransitions)
	r.ArchiveChanges = slices.Clone(r.ArchiveChanges)
	r.DeliveryMilestones = slices.Clone(r.DeliveryMilestones)
	r.StageTransitions = slices.Clone(r.StageTransitions)
	r.CIObservations = slices.Clone(r.CIObservations)
	r.ChangeSizes = slices.Clone(r.ChangeSizes)
	for i := range r.ChangeSizes {
		r.ChangeSizes[i].TestData = clonePtr(r.ChangeSizes[i].TestData)
	}
	r.ReviewRounds = cloneReviewRounds(r.ReviewRounds)
	r.FinishedAt = clonePtr(r.FinishedAt)
	r.Delivery = clonePtr(r.Delivery)
	r.PRClosure = clonePtr(r.PRClosure)
	r.ArchiveComparison = cloneArchiveComparison(r.ArchiveComparison)
	if r.Steps != nil {
		steps := make([]Step, len(r.Steps))
		for i := range r.Steps {
			steps[i] = cloneStep(r.Steps[i])
		}
		r.Steps = steps
	}
	if r.ActiveStep != nil {
		active := cloneStep(*r.ActiveStep)
		r.ActiveStep = &active
	}
	return r
}

func cloneState(st FactoryState) FactoryState {
	st.Waiting = slices.Clone(st.Waiting)
	st.ToolVersions = slices.Clone(st.ToolVersions)
	st.OwnerPRs = st.OwnerPRs.Clone()
	st.UpdatedAt = clonePtr(st.UpdatedAt)
	st.DrainingSince = clonePtr(st.DrainingSince)
	st.Today = cloneDaySummary(st.Today)
	st.AllTimeCostUSD = st.AllTimeCostUSD.Clone()
	if st.Providers != nil {
		st.Providers = cloneAvailability(st.Providers)
	}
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
	s.CacheReadTokens = clonePtr(s.CacheReadTokens)
	s.CacheWriteTokens = clonePtr(s.CacheWriteTokens)
	s.ReasoningTokens = clonePtr(s.ReasoningTokens)
	s.CostUSD = clonePtr(s.CostUSD)
	s.Settings = clonePtr(s.Settings)
	if s.ACP != nil {
		a := *s.ACP
		a.CachedReadTokens = clonePtr(a.CachedReadTokens)
		a.CachedWriteTokens = clonePtr(a.CachedWriteTokens)
		a.ThoughtTokens = clonePtr(a.ThoughtTokens)
		a.TotalTokens = clonePtr(a.TotalTokens)
		s.ACP = &a
	}
	s.Codex = s.Codex.Clone()
	return s
}

func clonePtr[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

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
