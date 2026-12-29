package store

import (
	"sort"
	"time"
)

type TaskPhases struct {
	Coding            time.Duration `json:"coding_ns"`
	Review            time.Duration `json:"review_ns"`
	Fix               time.Duration `json:"fix_ns"`
	ConflictRepair    time.Duration `json:"conflict_repair_ns"`
	LimitPause        time.Duration `json:"limit_pause_ns"`
	AfterReady        time.Duration `json:"after_ready_ns"`
	Other             time.Duration `json:"other_ns"`
	LimitPauseUnknown bool          `json:"limit_pause_unknown,omitempty"`
	AfterReadyUnknown bool          `json:"after_ready_unknown,omitempty"`
	FinalWait         *ReadySplit   `json:"final_wait,omitempty"`
	HumanWaits        []HumanWait   `json:"human_waits,omitempty"`
	UnknownWaits      []UnknownWait `json:"unknown_waits,omitempty"`
}

type ReadySplit struct {
	CI    time.Duration `json:"ci_ns"`
	Merge time.Duration `json:"merge_ns"`
}

const (
	WaitMerge      = "merge"
	WaitEscalation = "escalation"
	WaitAfterReady = "after_ready"
	WaitDraft      = "draft"
)

type HumanWait struct {
	Reason string    `json:"reason"`
	Start  time.Time `json:"start"`
	End    time.Time `json:"end"`
	Final  bool      `json:"final,omitempty"`
}

type UnknownWait struct {
	Reason string     `json:"reason"`
	Start  *time.Time `json:"start,omitempty"`
	End    *time.Time `json:"end,omitempty"`
}

type phaseTimeline struct {
	TaskPhases
	delivery Interval
	busy     []Interval
	ready    []Interval
	retries  []Interval
}

func taskPhases(c *CycleOutcome, runs []*RunSummary) *TaskPhases {
	if c.StartedAt.IsZero() || c.EffectiveAt.Before(c.StartedAt) {
		return nil
	}
	p := phaseTimeline{delivery: Interval{Start: c.StartedAt.UTC(), End: c.EffectiveAt.UTC()}}
	p.recordWork(runs)
	p.recordReady(c, runs)
	p.recordEscalations(c, runs)
	p.Other = p.delivery.Duration() - p.Coding - p.Review - p.Fix - p.ConflictRepair - p.LimitPause - p.AfterReady
	sort.SliceStable(p.HumanWaits, func(i, j int) bool { return p.HumanWaits[i].Start.Before(p.HumanWaits[j].Start) })
	return &p.TaskPhases
}

func (p *phaseTimeline) clip(start, end time.Time) Interval {
	if start.Before(p.delivery.Start) {
		start = p.delivery.Start
	}
	if end.After(p.delivery.End) {
		end = p.delivery.End
	}
	return Interval{Start: start.UTC(), End: end.UTC()}
}

func (p *phaseTimeline) recordWork(runs []*RunSummary) {
	work := map[string][]Interval{}
	var pauses, unfinished []Interval
	for _, r := range runs {
		for i := range r.Steps {
			s := &r.Steps[i]
			if s.WorkerID == WorkerHost || s.StartedAt == nil || s.FinishedAt == nil || s.StartedAt.IsZero() {
				continue
			}
			stage := stepStageID(s)
			work[stage] = append(work[stage], p.clip(*s.StartedAt, *s.FinishedAt))
		}
		if r.Phases == nil {
			p.LimitPauseUnknown = true
			p.AfterReadyUnknown = true
			continue
		}
		for _, pause := range r.Phases.LimitPauses {
			if pause.Start.IsZero() || pause.End == nil || pause.End.Before(pause.Start) {
				p.LimitPauseUnknown = true
				if !pause.Start.IsZero() {
					unfinished = append(unfinished, p.clip(pause.Start, effectiveRunTime(r)))
				}
				continue
			}
			pauses = append(pauses, p.clip(pause.Start, *pause.End))
		}
	}
	p.Coding = p.claim(work[implementationStageID])
	p.Review = p.claim(work[reviewStageID])
	p.Fix = p.claim(work[fixStageID])
	p.ConflictRepair = p.claim(work[StageIDConflictRepair])
	p.LimitPause = p.claim(pauses)
	p.busy = append(p.busy, unfinished...)
}

func (p *phaseTimeline) claim(intervals []Interval) time.Duration {
	free := subtractIntervals(MergeIntervals(intervals), p.busy)
	p.busy = append(p.busy, free...)
	return UnionDuration(free)
}

func (p *phaseTimeline) unknown(reason string, start, end time.Time) {
	w := UnknownWait{Reason: reason}
	if !start.IsZero() && !end.IsZero() && !end.Before(start) {
		w.Start, w.End = utcPtr(&start), utcPtr(&end)
	}
	p.UnknownWaits = append(p.UnknownWaits, w)
}

func (p *phaseTimeline) human(reason string, final bool, intervals []Interval) {
	for _, span := range subtractIntervals(intervals, p.retries) {
		p.HumanWaits = append(p.HumanWaits, HumanWait{Reason: reason, Start: span.Start.UTC(), End: span.End.UTC(), Final: final})
	}
}

func (p *phaseTimeline) recordEscalations(c *CycleOutcome, runs []*RunSummary) {
	var gaps []Interval
	for i, r := range runs {
		if r.Status != StatusEscalated {
			continue
		}
		var start, end time.Time
		if r.FinishedAt != nil {
			start = *r.FinishedAt
		}
		if i+1 < len(runs) {
			end = runs[i+1].StartedAt
			if !start.IsZero() && !end.IsZero() {
				gaps = append(gaps, p.clip(start, end))
				continue
			}
		} else if c.Reason == DeliveryMerged || c.Reason == DeliveryClosed {
			end = c.EffectiveAt
		} else {
			end = runClosureTime(r)
		}
		p.unknown(WaitEscalation, start, end)
	}
	other := subtractIntervals(MergeIntervals(gaps), append(p.busy, p.ready...))
	p.human(WaitEscalation, false, other)
}
