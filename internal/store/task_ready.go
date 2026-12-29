package store

import (
	"sort"
	"strings"
	"time"
)

type readyEvent struct {
	PhaseEvent
	run *RunSummary
}

func (p *phaseTimeline) readyEvents(runs []*RunSummary) []readyEvent {
	var events []readyEvent
	for i, r := range runs {
		if r.Phases == nil {
			for _, m := range r.DeliveryMilestones {
				if m.Kind == MilestoneReady {
					events = append(events, readyEvent{PhaseEvent{Kind: ReadyObserved, Time: m.Time}, r})
					break
				}
			}
			continue
		}
		retryEnd := effectiveRunTime(r)
		for _, e := range r.Phases.Events {
			if e.Time.IsZero() || e.Time.After(p.delivery.End) {
				continue
			}
			events = append(events, readyEvent{e, r})
			if (e.Kind == ReadyObserved || e.Kind == ReadyConfirmed) && e.Time.Before(retryEnd) {
				retryEnd = e.Time
			}
		}
		if i > 0 && (r.Kind == KindResume || r.RetryCause != "") && !r.StartedAt.IsZero() {
			p.retries = append(p.retries, p.clip(r.StartedAt, retryEnd))
		}
		if closed := runClosureTime(r); !closed.IsZero() && closed.Before(p.delivery.End) {
			events = append(events, readyEvent{PhaseEvent{Kind: MilestoneClosed, Time: closed}, r})
		}
	}
	sort.SliceStable(events, func(i, j int) bool { return events[i].Time.Before(events[j].Time) })
	return events
}

func runClosureTime(r *RunSummary) time.Time {
	if r.PRClosure.closedPR(r.PRURL) {
		return r.PRClosure.At
	}
	for _, m := range r.DeliveryMilestones {
		if m.Kind == MilestoneClosed {
			return m.Time
		}
	}
	return time.Time{}
}

func (p *phaseTimeline) recordReady(c *CycleOutcome, runs []*RunSummary) {
	var open readyEvent
	var draft time.Time
	unconfirmed := false
	for _, e := range p.readyEvents(runs) {
		switch e.Kind {
		case ReadyObserved:
			if open.run == nil || !SamePR(open.run.PRURL, e.run.PRURL) {
				p.AfterReadyUnknown = true
				unconfirmed = true
			}
			continue
		case ReadyConfirmed, RepairConflict, RepairCI, DraftObserved, MilestoneClosed:
		default:
			continue
		}
		if open.run != nil {
			p.finishReady(runs, open, e)
			open = readyEvent{}
		} else if unconfirmed && draft.IsZero() {
			p.unknown(WaitAfterReady, time.Time{}, e.Time)
		}
		unconfirmed = false
		switch e.Kind {
		case ReadyConfirmed:
			if !draft.IsZero() {
				p.unknown(WaitDraft, draft, e.Time)
				draft = time.Time{}
			}
			open = e
		case DraftObserved:
			if draft.IsZero() {
				draft = e.Time
			}
		case MilestoneClosed:
			if !draft.IsZero() {
				p.unknown(WaitDraft, draft, e.Time)
				draft = time.Time{}
			}
		}
	}
	merged := c.Reason == DeliveryMerged
	switch {
	case open.run != nil && (!merged || SamePR(open.run.PRURL, c.PRURL)):
		p.finishReady(runs, open, readyEvent{PhaseEvent: PhaseEvent{Kind: string(c.Reason), Time: p.delivery.End, HeadSHA: c.mergedHead}})
	case !draft.IsZero():
		p.AfterReadyUnknown = p.AfterReadyUnknown || merged
		p.unknown(WaitDraft, draft, p.delivery.End)
	case unconfirmed || merged || p.AfterReadyUnknown && len(p.UnknownWaits) == 0:
		p.AfterReadyUnknown = true
		if len(runs) == 0 || runs[len(runs)-1].Status != StatusEscalated {
			p.unknown(WaitAfterReady, time.Time{}, p.delivery.End)
		}
	}
}

func (p *phaseTimeline) finishReady(runs []*RunSummary, start, end readyEvent) {
	wait := p.clip(start.Time, end.Time)
	parts := subtractIntervals([]Interval{wait}, p.busy)
	p.ready = append(p.ready, parts...)
	p.AfterReady += UnionDuration(parts)
	final := end.Kind == MilestoneMerged
	head := start.HeadSHA
	if final {
		head = end.HeadSHA
	}
	pass, last, bound := readyCI(runs, start, end.Time, head)
	if pass.IsZero() {
		repair := end.Kind == RepairConflict || end.Kind == RepairCI
		if repair && start.run == end.run && (last == CIFailed || end.Kind == RepairConflict && last == CIPending) {
			return
		}
		p.unknown(WaitAfterReady, bound, end.Time)
		return
	}
	merge := subtractIntervals(parts, []Interval{{Start: wait.Start, End: pass}})
	if final {
		duration := UnionDuration(merge)
		p.FinalWait = &ReadySplit{CI: UnionDuration(parts) - duration, Merge: duration}
	}
	p.human(WaitMerge, final, merge)
}

func readyCI(runs []*RunSummary, start readyEvent, end time.Time, head string) (pass time.Time, last string, bound time.Time) {
	bound = start.Time
	if head == "" {
		return
	}
	var atStart CIObservation
	for _, r := range runs {
		for _, o := range r.CIObservations {
			if o.Time.IsZero() || o.Time.After(end) || !strings.EqualFold(o.HeadSHA, head) ||
				!SamePR(firstNonEmpty(o.PRURL, r.PRURL), start.run.PRURL) || !knownCIConclusion(o.Conclusion) {
				continue
			}
			if o.Conclusion != CIPassed && o.Time.After(bound) {
				bound = o.Time
			}
			if r != start.run {
				continue
			}
			if !o.Time.After(start.Time) {
				atStart = o
			} else if o.Conclusion == CIPassed && pass.IsZero() {
				pass = o.Time
			}
			last = o.Conclusion
		}
	}
	if atStart.Conclusion == CIPassed {
		pass = start.Time
	}
	return
}
