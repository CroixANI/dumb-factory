package store

import (
	"sort"
	"strings"
	"time"
)

const repairStopped = "repair_stopped"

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
	var previous *RunSummary
	for i, r := range runs {
		if r.PRURL != "" {
			if previous != nil && !SamePR(previous.PRURL, r.PRURL) && runClosureTime(previous).IsZero() &&
				!r.StartedAt.IsZero() && !r.StartedAt.After(p.delivery.End) {
				events = append(events, readyEvent{PhaseEvent{Kind: MilestoneClosed, Time: r.StartedAt}, previous})
			}
			previous = r
		}
		retryEnd := effectiveRunTime(r)
		phases := runReadyEvents(r)
		for _, e := range phases {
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
		closed := runClosureTime(r)
		if !closed.IsZero() && closed.Before(p.delivery.End) {
			events = append(events, readyEvent{PhaseEvent{Kind: MilestoneClosed, Time: closed}, r})
		}
		if stop, ok := interruptedReady(r, phases, runs[i+1:]); ok && !stop.Time.IsZero() && stop.Time.Before(p.delivery.End) &&
			(closed.IsZero() || stop.Time.Before(closed)) {
			events = append(events, readyEvent{stop, r})
		}
	}
	sort.SliceStable(events, func(i, j int) bool { return events[i].Time.Before(events[j].Time) })
	return events
}

func interruptedReady(r *RunSummary, phases []PhaseEvent, later []*RunSummary) (PhaseEvent, bool) {
	if len(phases) == 0 {
		if r.Status != StatusInterrupted || r.FinishedAt != nil || r.PRURL == "" {
			return PhaseEvent{}, false
		}
		if n := len(r.DeliveryMilestones); n > 0 {
			last := r.DeliveryMilestones[n-1]
			if last.Kind == MilestoneApproved {
				return PhaseEvent{Kind: ReadyObserved, Time: last.Time, HeadSHA: last.HeadSHA}, true
			}
		}
		return PhaseEvent{Kind: ReadyObserved, Time: r.StartedAt}, r.Stage == StagePublishingPR
	}
	last := phases[len(phases)-1]
	if last.Kind != RepairCI && last.Kind != RepairConflict || r.deliveredMerge() {
		return PhaseEvent{}, false
	}
	at := last.Time
	switch {
	case r.Status == StatusEscalated:
		if len(later) == 0 || later[0].PRURL != "" && !SamePR(later[0].PRURL, r.PRURL) {
			return PhaseEvent{}, false
		}
		at = later[0].StartedAt
	case r.FinishedAt != nil && !r.FinishedAt.IsZero():
		at = *r.FinishedAt
	case r.Status != StatusInterrupted:
		return PhaseEvent{}, false
	}
	return PhaseEvent{Kind: repairStopped, Time: at, HeadSHA: last.HeadSHA}, !at.Before(last.Time)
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
	var lastBoundary readyEvent
	for _, e := range p.readyEvents(runs) {
		switch e.Kind {
		case ReadyObserved, repairStopped:
			if open.run != nil && SamePR(open.run.PRURL, e.run.PRURL) {
				continue
			}
		case ReadyConfirmed, RepairConflict, RepairCI, RepairDraft, MilestoneRepairStarted, DraftObserved, MilestoneClosed:
		default:
			continue
		}
		lastBoundary = e
		mergedDuringRepair = open.run != nil && SamePR(open.run.PRURL, e.run.PRURL) && (e.Kind == RepairCI || e.Kind == RepairConflict) &&
			SamePR(e.run.PRURL, c.PRURL) && (e.run.deliveredMerge() || e.run.FinishedAt != nil && !e.run.FinishedAt.Before(p.delivery.End))
		if open.run != nil {
			p.finishReady(runs, open, e)
			open = readyEvent{}
		}
		switch e.Kind {
		case ReadyObserved, repairStopped:
			if e.Kind == ReadyObserved {
				p.AfterReadyUnknown = true
			}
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
	if start.Kind == ReadyObserved || start.Kind == repairStopped {
		if start.Kind == repairStopped && start.Time.Equal(end.Time) && end.Kind != RepairCI && end.Kind != RepairConflict {
			return
		}
		p.unknownReady(runs, start.run.PRURL, head, start, end.Time)
		return
	}
	wait := p.clip(start.Time, end.Time)
	parts := subtractIntervals([]Interval{wait}, p.busy)
	p.ready = append(p.ready, parts...)
	p.AfterReady += UnionDuration(parts)
	pass, last := readyCI(start, end.Time, head)
	if pass.IsZero() {
		replaced := end.Kind == RepairConflict || end.Kind == ReadyConfirmed
		if (replaced || end.Kind == RepairCI) && start.run == end.run && (last == CIFailed || replaced && last == CIPending) {
			return
		}
		p.unknownReady(runs, start.run.PRURL, head, start, end.Time)
		return
	}
	merge := subtractIntervals(parts, []Interval{{Start: wait.Start, End: pass}})
	if final {
		duration := UnionDuration(merge)
		p.FinalWait = &ReadySplit{CI: UnionDuration(parts) - duration, Merge: duration}
	}
	p.human(WaitMerge, final, merge)
}

func (p *phaseTimeline) unknownReady(runs []*RunSummary, prURL, head string, start readyEvent, end time.Time) {
	var bound time.Time
	if start.Kind == ReadyConfirmed {
		bound = start.Time
	} else if start.Kind == repairStopped && start.run.FinishedAt != nil && !start.run.FinishedAt.IsZero() {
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
	if start.Kind == repairStopped {
		if !bound.IsZero() && bound.Before(end) {
			parts := subtractIntervals([]Interval{p.clip(bound, end)}, p.retries)
			for _, part := range subtractIntervals(parts, p.busy) {
				p.AfterReadyUnknown = true
				p.unknown(WaitAfterReady, part.Start, part.End)
			}
			return
		}
		p.AfterReadyUnknown = true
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
