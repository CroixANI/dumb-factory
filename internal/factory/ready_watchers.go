package factory

import (
	"cmp"
	"context"
	"log/slog"
	"slices"
	"time"

	"dumb-factory/internal/github"
	"dumb-factory/internal/readypr"
)

const (
	maxProvisionalReads = 3
	defaultReadTimeout  = 30 * time.Second
)

type readyWatch struct {
	owner   claimOwner
	pr      readypr.Identity
	monitor readypr.Monitor
	due     time.Time
	reads   int
	settled bool
	held    bool

	rechecked bool
}

type readyWatchers struct {
	claims   *slotClaims
	rotation []*readyWatch
	queue    []*readyWatch

	readTimeout time.Duration
}

func (w *readyWatchers) add(owner claimOwner, pr readypr.Identity, monitor readypr.Monitor) *readyWatch {
	watch := &readyWatch{owner: owner, pr: pr, monitor: monitor}
	w.rotation = append(w.rotation, watch)
	return watch
}

func (w *readyWatchers) deadline() (time.Time, bool) {
	if len(w.rotation) == 0 {
		return time.Time{}, false
	}
	due := w.rotation[0].due
	for _, watch := range w.rotation[1:] {
		if watch.due.Before(due) {
			due = watch.due
		}
	}
	return due, true
}

func (w *readyWatchers) poll(ctx context.Context, logger *slog.Logger, now func() time.Time) *claimCompletion {
	if len(w.rotation) == 0 {
		return nil
	}
	at := now()
	for _, watch := range w.rotation {
		if ctx.Err() == nil && at.Before(watch.due) {
			continue
		}
		o := w.observe(ctx, watch, logger, now)
		if o.Terminal != "" {
			return w.finish(watch, o.Terminal)
		}
		w.rotation = append(removeWatch(w.rotation, watch), watch)
		break
	}
	return nil
}

func removeWatch(watches []*readyWatch, watch *readyWatch) []*readyWatch {
	if i := slices.Index(watches, watch); i >= 0 {
		return slices.Delete(watches, i, i+1)
	}
	return watches
}

func (w *readyWatchers) observe(ctx context.Context, watch *readyWatch, logger *slog.Logger, now func() time.Time) readypr.Observation {
	if ctx.Err() != nil {
		return readypr.Observation{Terminal: readypr.Canceled}
	}
	readTimeout := w.readTimeout
	if readTimeout <= 0 {
		readTimeout = defaultReadTimeout
	}
	readCtx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	o := watch.monitor.Observe(w.claims.watchContext(readCtx, watch.owner))
	if readCtx.Err() == context.DeadlineExceeded && ctx.Err() == nil && (o.Terminal == readypr.Canceled || o.Terminal == "") {
		o = readypr.Observation{After: readTimeout, Err: readCtx.Err(), Provisional: true}
	}
	if o.Err != nil {
		logger.Warn("Ready PR observation incomplete", "repo", watch.pr.Repo, "pr", watch.pr.Number, "err", o.Err)
	}
	watch.due = now().Add(o.After)
	watch.reads++
	watch.settled = watch.settled || !o.Provisional || o.Repair.Head != "" || watch.reads >= maxProvisionalReads
	if o.Repair.Head == "" {
		w.queue = removeWatch(w.queue, watch)
	} else if !slices.Contains(w.queue, watch) {
		w.queue = append(w.queue, watch)
	}
	if o.Hold != readypr.HoldUnknown && o.Terminal == "" {
		w.setHeld(watch, o.Hold == readypr.HoldPresent, logger)
	}
	return o
}

func (w *readyWatchers) setHeld(watch *readyWatch, held bool, logger *slog.Logger) {
	watch.held = held
	watch.rechecked = watch.rechecked && held
	if held {
		w.leaveSlot(watch, logger)
	}
	w.claims.setHeld(watch.owner, held)
}

func (w *readyWatchers) leaveSlot(watch *readyWatch, logger *slog.Logger) {
	slot := w.claims.slotOf(watch.owner)
	if slot == 0 {
		return
	}
	pending, ok := w.claims.transferToPending(watch.owner, watch.pr)
	if !ok {
		return
	}
	watch.owner = pending
	watch.monitor.Assign(0)
	w.recheckPending()
	logger.Info("PR left its slot: it is a Draft or waits for a person", "slot", slot, "issue", pending.issue, "pr", watch.pr.Number)
}

func (w *readyWatchers) recheckPending() {
	for _, watch := range w.rotation {
		if watch.held {
			watch.rechecked = watch.awaitsReturn()
		} else if w.claims.slotOf(watch.owner) == 0 {
			watch.readAgain()
		}
	}
}

func (w *readyWatch) readAgain() {
	w.due, w.reads, w.settled = time.Time{}, 0, false
}

func (w *readyWatchers) recheckReturned(prs []github.OpenPRClaim) {
	if !w.claims.keepSlots {
		return
	}
	returned := make(map[readypr.Identity]bool, len(prs))
	for _, pr := range prs {
		returned[readypr.Identify(pr.Repo, pr.Number)] = !pr.Held
	}
	for _, watch := range w.rotation {
		if !watch.held || !returned[watch.pr] {
			watch.rechecked = false
		} else if !watch.rechecked {
			watch.rechecked = true
			watch.readAgain()
		}
	}
}

func (w *readyWatch) awaitsReturn() bool {
	return w.rechecked && w.reads < maxProvisionalReads
}

func (w *readyWatchers) awaitsReturned() bool {
	return w.returning() != 0
}

func (w *readyWatchers) returning() int {
	count := 0
	for _, watch := range w.rotation {
		if watch.awaitsReturn() {
			count++
		}
	}
	return count
}

func (w *readyWatchers) candidates() (repairs, waiting []*readyWatch) {
	if !w.claims.keepSlots {
		return nil, nil
	}
	for _, watch := range w.queue {
		if w.claims.slotOf(watch.owner) == 0 {
			repairs = append(repairs, watch)
		}
	}
	for _, watch := range w.rotation {
		if !watch.held && w.claims.slotOf(watch.owner) == 0 && !slices.Contains(repairs, watch) {
			waiting = append(waiting, watch)
		}
	}
	slices.SortFunc(waiting, func(a, b *readyWatch) int { return cmp.Compare(a.pr.Number, b.pr.Number) })
	return repairs, waiting
}

func (w *readyWatchers) fillSlots(ctx context.Context, unread bool, logger *slog.Logger) bool {
	repairs, waiting := w.candidates()
	returning := w.returning()
	contested := unread || len(repairs)+len(waiting)+returning > w.claims.free()
	unsettled := func(watch *readyWatch) bool { return !watch.settled }
	for _, watch := range repairs {
		if contested && unsettled(watch) || !w.holdSlot(ctx, watch, logger) {
			return true
		}
	}
	if contested && len(waiting) != 0 && (unread || returning != 0 || slices.ContainsFunc(waiting, unsettled)) {
		return true
	}
	for _, watch := range waiting {
		if !w.holdSlot(ctx, watch, logger) {
			return true
		}
	}
	return false
}

func (w *readyWatchers) holdSlot(ctx context.Context, watch *readyWatch, logger *slog.Logger) bool {
	slot, owner := w.claims.assignSlot(ctx, watch.owner)
	if slot == 0 {
		return false
	}
	watch.owner = owner
	watch.monitor.Assign(slot)
	logger.Info("Ready PR holds a slot until it is merged or closed", "slot", slot, "issue", owner.issue, "pr", watch.pr.Number)
	return true
}

type pausedRepairs struct {
	waiting bool
	retryAt time.Time
}

func (w *readyWatchers) nextRepair() (*readyWatch, pausedRepairs) {
	var paused pausedRepairs
	for _, watch := range w.queue {
		if w.claims != nil && w.claims.keepSlots && w.claims.slotOf(watch.owner) == 0 {
			continue
		}
		ready, retryAt := watch.monitor.CoderReady()
		if ready {
			return watch, pausedRepairs{}
		}
		paused.waiting = true
		paused.retryAt = earlierRetry(paused.retryAt, retryAt)
	}
	return nil, paused
}

func (w *readyWatchers) remove(watch *readyWatch) {
	w.rotation = removeWatch(w.rotation, watch)
	w.queue = removeWatch(w.queue, watch)
}

func (w *readyWatchers) finish(watch *readyWatch, outcome readypr.Outcome) *claimCompletion {
	w.remove(watch)
	watch.monitor.Finish(outcome)
	return &claimCompletion{owner: watch.owner, result: readyResult(outcome)}
}

func (p *Pool) admitRepair(ctx, sched context.Context, run *poolRun, logger *slog.Logger, now func() time.Time, done chan<- claimCompletion) bool {
	w := &run.watchers
	watch, _ := w.nextRepair()
	if watch == nil {
		return false
	}
	o := w.observe(sched, watch, logger, now)
	if o.Terminal != "" {
		p.finish(run, *w.finish(watch, o.Terminal), logger, now)
		return true
	}
	if o.Repair.Head == "" {
		return false
	}
	if ready, _, _ := p.dispatchReady(); !ready {
		return false
	}
	if ready, _ := watch.monitor.CoderReady(); !ready {
		return false
	}
	slot, owner := run.claims.slotOf(watch.owner), watch.owner
	if slot == 0 {
		slot, owner = run.claims.assignSlot(sched, watch.owner)
	}
	if slot == 0 {
		return false
	}
	w.remove(watch)
	go func() {
		outcome := readypr.Canceled
		if ctx.Err() == nil {
			repairCtx := ctx
			if run.claims.stopDispatch != nil {
				repairCtx = readypr.WithHandoff(ctx, &readypr.Handoff{Quarantine: func(err error) { run.claims.quarantine(owner, err) }})
			}
			outcome = watch.monitor.Repair(repairCtx, slot, o.Repair)
		}
		event := claimCompletion{owner: owner}
		if outcome == "" {
			event.pr, event.monitor = watch.pr, watch.monitor
		} else {
			watch.monitor.Finish(outcome)
			event.result = readyResult(outcome)
		}
		done <- event
	}()
	return true
}
