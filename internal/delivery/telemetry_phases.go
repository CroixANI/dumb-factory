package delivery

import (
	"strings"
	"time"

	"dumb-factory/internal/store"
)

func (tr *runTrace) beginLimitPause(provider string, start time.Time) func(time.Time) {
	if tr == nil {
		return func(time.Time) {}
	}
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if tr.finished {
		return func(time.Time) {}
	}
	p := tr.sum.Phases
	index := len(p.LimitPauses)
	p.LimitPauses = append(p.LimitPauses, store.LimitPause{Provider: provider, Start: start.UTC()})
	tr.send(nil)
	return func(end time.Time) {
		tr.mu.Lock()
		defer tr.mu.Unlock()
		if !tr.finished {
			end = end.UTC()
			p.LimitPauses[index].End = &end
			tr.send(nil)
		}
	}
}

func (tr *runTrace) phase(kind, head string) {
	if tr == nil {
		return
	}
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if !tr.finished && tr.phaseLocked(tr.t.w.Now(), kind, head) {
		tr.send(nil)
	}
}

func (tr *runTrace) phaseLocked(now time.Time, kind, head string) bool {
	p := tr.sum.Phases
	var last, lastHead string
	if n := len(p.Events); n > 0 {
		last, lastHead = p.Events[n-1].Kind, p.Events[n-1].HeadSHA
	}
	repairing := last == store.RepairCI || last == store.RepairConflict || last == store.RepairDraft
	switch kind {
	case store.RepairCI, store.RepairConflict:
		if repairing {
			return false
		}
	case store.ReadyObserved:
		if last != "" && last != store.DraftObserved {
			return false
		}
	case store.DraftObserved:
		if last == kind || repairing {
			return false
		}
	case store.ReadyConfirmed:
		if last == kind && strings.EqualFold(lastHead, head) {
			return false
		}
	}
	p.Events = append(p.Events, store.PhaseEvent{Time: now.UTC(), Kind: kind, HeadSHA: head})
	return true
}

func (tr *runTrace) waitAfterRepair(head string) {
	if tr == nil {
		return
	}
	tr.mu.Lock()
	defer tr.mu.Unlock()
	events := tr.sum.Phases.Events
	if tr.finished || len(events) == 0 {
		return
	}
	switch events[len(events)-1].Kind {
	case store.RepairCI, store.RepairConflict:
		tr.phaseLocked(tr.t.w.Now(), store.ReadyConfirmed, head)
		tr.send(nil)
	}
}
