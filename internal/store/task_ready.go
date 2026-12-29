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

func runReadyEvents(r *RunSummary) []PhaseEvent {
	if r.Phases != nil {
		return r.Phases.Events
	}
	var events []PhaseEvent
	for _, m := range r.DeliveryMilestones {
		kind := m.Kind
		switch kind {
		case MilestoneReady:
			kind = ReadyObserved
		case MilestoneRepairStarted:
		default:
			continue
		}
		events = append(events, PhaseEvent{Kind: kind, Time: m.Time, HeadSHA: m.HeadSHA})
	}
	return events
}

func (p *phaseTimeline) readyEvents(runs []*RunSummary) []readyEvent {
	var events []readyEvent
	for i, r := range runs {
		retryEnd := effectiveRunTime(r)
		for _, e := range runReadyEvents(r) {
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
	var mergedDuringRepair bool
	var lastBoundary PhaseEvent
	for _, e := range p.readyEvents(runs) {
		switch e.Kind {
		case ReadyObserved:
			if open.run != nil && SamePR(open.run.PRURL, e.run.PRURL) {
				continue
			}
		case ReadyConfirmed, RepairConflict, RepairCI, RepairDraft, MilestoneRepairStarted, DraftObserved, MilestoneClosed:
		default:
			continue
		}
		lastBoundary = e.PhaseEvent
		mergedDuringRepair = open.run != nil && SamePR(open.run.PRURL, e.run.PRURL) && (e.Kind == RepairCI || e.Kind == RepairConflict) &&
			e.run.deliveredMerge() && SamePR(e.run.PRURL, c.PRURL)
		if open.run != nil {
			p.finishReady(runs, open, e)
			open = readyEvent{}
		}
		switch e.Kind {
		case ReadyObserved:
			p.AfterReadyUnknown = true
			if draft.IsZero() {
				open = e
			}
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
	case merged && mergedDuringRepair:
		return
	case merged || p.AfterReadyUnknown && len(p.UnknownWaits) == 0:
		p.AfterReadyUnknown = true
		if len(runs) == 0 || runs[len(runs)-1].Status != StatusEscalated {
			p.unknownReady(runs, c.PRURL, c.mergedHead, lastBoundary, p.delivery.End)
		}
	}
}

func (p *phaseTimeline) finishReady(runs []*RunSummary, start, end readyEvent) {
	final := end.Kind == MilestoneMerged
	head := start.HeadSHA
	if final {
		head = end.HeadSHA
	}
	if start.Kind == ReadyObserved {
		p.unknownReady(runs, start.run.PRURL, head, start.PhaseEvent, end.Time)
		return
	}
	wait := p.clip(start.Time, end.Time)
	parts := subtractIntervals([]Interval{wait}, p.busy)
	p.ready = append(p.ready, parts...)
	p.AfterReady += UnionDuration(parts)
	pass, last := readyCI(start, end.Time, head)
	if pass.IsZero() {
		repair := end.Kind == RepairConflict || end.Kind == RepairCI
		if repair && start.run == end.run && (last == CIFailed || end.Kind == RepairConflict && last == CIPending) {
			return
		}
		p.unknownReady(runs, start.run.PRURL, head, start.PhaseEvent, end.Time)
		return
	}
	merge := subtractIntervals(parts, []Interval{{Start: wait.Start, End: pass}})
	if final {
		duration := UnionDuration(merge)
		p.FinalWait = &ReadySplit{CI: UnionDuration(parts) - duration, Merge: duration}
	}
	p.human(WaitMerge, final, merge)
}

func (p *phaseTimeline) unknownReady(runs []*RunSummary, prURL, head string, start PhaseEvent, end time.Time) {
	var bound time.Time
	if start.Kind == ReadyConfirmed {
		bound = start.Time
	}
	for _, r := range runs {
		for _, o := range r.CIObservations {
			if o.Conclusion != CIPending && o.Conclusion != CIFailed || !matchesReadyCI(r, o, prURL, head, end) {
				continue
			}
			if o.Time.Before(start.Time) || o.Time.Equal(start.Time) && start.Kind != ReadyObserved {
				continue
			}
			if o.Time.After(bound) {
				bound = o.Time
			}
		}
	}
	p.unknown(WaitAfterReady, bound, end)
}

func matchesReadyCI(r *RunSummary, o CIObservation, prURL, head string, end time.Time) bool {
	return head != "" && strings.EqualFold(o.HeadSHA, head) && !o.Time.IsZero() && !o.Time.After(end) &&
		SamePR(firstNonEmpty(o.PRURL, r.PRURL), prURL)
}

func readyCI(start readyEvent, end time.Time, head string) (pass time.Time, last string) {
	var atStart CIObservation
	for _, o := range start.run.CIObservations {
		if !knownCIConclusion(o.Conclusion) || !matchesReadyCI(start.run, o, start.run.PRURL, head, end) {
			continue
		}
		if !o.Time.After(start.Time) {
			atStart = o
		} else if o.Conclusion == CIPassed && pass.IsZero() {
			pass = o.Time
		}
		last = o.Conclusion
	}
	if atStart.Conclusion == CIPassed {
		pass = start.Time
	}
	return
}
