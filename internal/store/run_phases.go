package store

import (
	"slices"
	"time"
)

const (
	ReadyConfirmed = "ready_confirmed"
	ReadyObserved  = "ready_observed"
	DraftObserved  = "draft_observed"
	RepairCI       = "ci_repair"
	RepairDraft    = "repair_draft"
)

type RunPhases struct {
	LimitPauses []LimitPause `json:"limit_pauses,omitempty"`
	Events      []PhaseEvent `json:"events,omitempty"`
}

type LimitPause struct {
	Provider string     `json:"provider"`
	Start    time.Time  `json:"start"`
	End      *time.Time `json:"end,omitempty"`
}

type PhaseEvent struct {
	Kind    string    `json:"kind"`
	Time    time.Time `json:"ts"`
	HeadSHA string    `json:"head_sha,omitempty"`
}

func cloneRunPhases(p *RunPhases) *RunPhases {
	if p == nil {
		return nil
	}
	out := &RunPhases{LimitPauses: slices.Clone(p.LimitPauses), Events: slices.Clone(p.Events)}
	for i := range out.LimitPauses {
		pause := &out.LimitPauses[i]
		pause.Start = pause.Start.UTC()
		pause.End = utcPtr(pause.End)
	}
	for i := range out.Events {
		out.Events[i].Time = out.Events[i].Time.UTC()
	}
	return out
}
