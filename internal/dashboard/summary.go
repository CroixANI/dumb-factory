package dashboard

import "dumb-factory/internal/store"

const distributionShares = 20

type statView struct {
	Label    string
	Value    string
	State    string
	Steps    int
	Measured int
	Coverage bool
	Partial  bool
}

func metricStat(label string, m metricView) statView {
	s := statView{Label: label, Value: m.Text, Steps: m.Eligible, Measured: m.Measured, Coverage: true, Partial: m.State == "partial"}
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
	Glyph   string
	Count   int
	Share   int
}

type distributionView struct {
	Total    int
	Finished int
	Open     int
	Outcomes []outcomeView
}

func newDistribution(c store.TaskCounts, finished int) distributionView {
	d := distributionView{Total: c.Total, Finished: finished, Open: c.Running + c.Waiting}
	add := func(outcome store.TaskStatus, glyph string, count int) {
		o := outcomeView{Outcome: string(outcome), Glyph: glyph, Count: count}
		if count > 0 && c.Total > 0 {
			o.Share = max(1, (count*distributionShares+c.Total/2)/c.Total)
		}
		d.Outcomes = append(d.Outcomes, o)
	}
	add(store.TaskSucceeded, "✓", c.Succeeded)
	add(store.TaskFailed, "✕", c.Failed)
	add(store.TaskEscalated, "↑", c.Escalated)
	add(store.TaskInterrupted, "⊘", c.Interrupted)
	add(store.TaskWaiting, "‖", c.Waiting)
	add(store.TaskRunning, "●", c.Running)
	if c.Unknown > 0 {
		add(store.TaskUnknown, "?", c.Unknown)
	}
	return d
}
