package factory

import (
	"context"
	"log/slog"
	"slices"
	"time"

	"dumb-factory/internal/readypr"
)

type readyWatch struct {
	owner   claimOwner
	pr      readypr.Identity
	monitor readypr.Monitor
	due     time.Time
}

type readyWatchers struct {
	claims   *slotClaims
	rotation []*readyWatch
	queue    []*readyWatch
}

func (w *readyWatchers) add(owner claimOwner, pr readypr.Identity, monitor readypr.Monitor) {
	w.rotation = append(w.rotation, &readyWatch{owner: owner, pr: pr, monitor: monitor})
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
	const readTimeout = 30 * time.Second
	readCtx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	o := watch.monitor.Observe(w.claims.watchContext(readCtx, watch.owner))
	if readCtx.Err() == context.DeadlineExceeded && ctx.Err() == nil && (o.Terminal == readypr.Canceled || o.Terminal == "") {
		o = readypr.Observation{After: readTimeout, Err: readCtx.Err()}
	}
	if o.Err != nil {
		logger.Warn("Ready PR observation incomplete", "repo", watch.pr.Repo, "pr", watch.pr.Number, "err", o.Err)
	}
	watch.due = now().Add(o.After)
	if o.Repair.Head == "" {
		w.queue = removeWatch(w.queue, watch)
	} else if !slices.Contains(w.queue, watch) {
		w.queue = append(w.queue, watch)
	}
	return o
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
	watch := w.queue[0]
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
	slot, owner := run.claims.assignRepair(sched, watch.owner)
	if slot == 0 {
		return false
	}
	w.remove(watch)
	go func() {
		outcome := readypr.Canceled
		if ctx.Err() == nil {
			repairCtx := readypr.WithHandoff(ctx, &readypr.Handoff{Quarantine: func(err error) { run.claims.quarantine(owner, err) }})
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
