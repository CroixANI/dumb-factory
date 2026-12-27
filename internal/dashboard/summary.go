package dashboard

import (
	"dumb-factory/internal/panel"
	"dumb-factory/internal/store"
)

const distributionShares = 20

type statView struct {
	Label    string
	Value    string
	Exact    string
	State    string
	Steps    int
	Measured int
	Coverage bool
	Partial  bool
}

func metricStat(label string, m metricView) statView {
	s := statView{Label: label, Value: m.Text, Exact: m.Exact, Steps: m.Eligible, Measured: m.Measured, Coverage: true, Partial: m.State == "partial"}
	switch {
	case m.Eligible == 0:
		s.Value, s.State, s.Coverage = "no data", "nodata", false
	case m.State == "unknown":
		s.State = "unknown"
	}
	return s
}

func durationStat(label string, u usageView) statView {
	s := statView{Label: label, Value: u.AvgTime, Steps: u.Steps}
	if u.Steps == 0 {
		s.Value, s.State = "no data", "nodata"
	}
	return s
}

type outcomeView struct {
	Outcome string
	Word    string
	Class   string
	Glyph   string
	Count   int
	Share   int
	NoData  bool
}

type countedView struct {
	Count int
	Word  string
}

type distributionView struct {
	ID          string
	TotalID     string
	Label       string
	Note        string
	Empty       string
	Unit        string
	Unavailable bool
	Stale       bool
	CompleteAt  panel.Time
	Total       int
	Finished    int
	Open        int
	Details     []countedView
	Outcomes    []outcomeView
}

func (d *distributionView) add(outcome, word string, chip chipView, count int) {
	o := outcomeView{Outcome: outcome, Word: word, Class: chip.Class, Glyph: chip.Glyph, Count: count}
	if count > 0 && d.Total > 0 {
		o.Share = max(1, (count*distributionShares+d.Total/2)/d.Total)
	}
	d.Outcomes = append(d.Outcomes, o)
}

func plural(count int, one, many string) string {
	if count == 1 {
		return one
	}
	return many
}

func newDistribution(c store.TaskCounts, finished int) distributionView {
	d := distributionView{
		ID:       "task-counts",
		TotalID:  "task-total",
		Label:    "Task outcomes",
		Note:     "One entry per task. Retries add physical runs, not tasks.",
		Empty:    "No tasks recorded yet. Outcomes appear here when a slot picks up an issue.",
		Unit:     plural(c.Total, "task", "tasks"),
		Total:    c.Total,
		Finished: finished,
		Open:     c.Running + c.Waiting,
	}
	d.Details = []countedView{{Count: d.Finished, Word: "finished"}, {Count: d.Open, Word: "open"}}
	add := func(status store.TaskStatus, count int) {
		word := string(status)
		d.add(word, word, chipView{Class: word, Glyph: outcomeGlyph(word)}, count)
	}
	add(store.TaskSucceeded, c.Succeeded)
	add(store.TaskFailed, c.Failed)
	add(store.TaskEscalated, c.Escalated)
	add(store.TaskInterrupted, c.Interrupted)
	add(store.TaskWaiting, c.Waiting)
	add(store.TaskRunning, c.Running)
	if c.Unknown > 0 {
		add(store.TaskUnknown, c.Unknown)
	}
	return d
}
