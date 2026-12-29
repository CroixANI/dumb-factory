package hub

import (
	"math"
	"strconv"

	"dumb-factory/internal/panel"
	"dumb-factory/internal/stats"
)

type signalView struct {
	Title, Context           string
	Value, Sample, Threshold string
	Change                   *changeView
	Forecast                 *forecastView
}

type forecastView struct {
	Observed, Limit, Reset panel.Clock
	HoursEarly             string
}

func signalHours(hours float64) string {
	if hours > 0 && hours < 0.01 {
		return "<0.01"
	}
	return strconv.FormatFloat(math.Round(hours*100)/100, 'f', -1, 64)
}

func (b statisticsBuilder) signal(s stats.Signal) signalView {
	v := signalView{}
	format := unit(shareText)
	of := tasksSample
	switch s.Kind {
	case stats.CostPerTask:
		v.Title, format = "Median cost per task", costText
	case stats.PhaseTime:
		for _, row := range phaseRows {
			if row.phase == s.Phase {
				v.Title, format = row.name, secondsText
				v.Context = "median for tasks with time in this phase"
				if b.quiet && row.human {
					v.Context = "adjusted " + v.Context
				}
				break
			}
		}
	case stats.FirstRoundApprovals:
		v.Title, of = "First-round approvals", reviewedSample
	case stats.ReviewRounds:
		v.Title, format, of = "Average review rounds", roundsText, reviewedSample
	case stats.WeeklyPace:
		f := s.Forecast
		v.Title, v.Context = "Weekly limit", f.Provider
		if f.Group != "" {
			v.Context += " · " + f.Group
		}
		v.Value = shareText(f.UsedPercent / 100)
		v.Forecast = &forecastView{panel.NewClock(f.ObservedAt, b.at), panel.NewClock(f.LimitAt, b.at), panel.NewClock(f.ResetsAt, b.at), signalHours(f.ResetsAt.Sub(f.LimitAt).Hours())}
		return v
	case stats.NoEligibleTasks, stats.BlockedByMerges:
		v.Title, v.Context = "No eligible tasks", s.Repository
		if s.Kind == stats.BlockedByMerges {
			v.Title = "Blocked by merges"
			if b.quiet {
				v.Context += " · " + outsideLabel
			}
		}
		total := s.Slots.Total.Hours()
		v.Sample = signalHours(*s.Current.Value*total) + " of " + signalHours(total) + " slot hours"
		if s.Slots.Estimated {
			v.Sample += ", estimated"
		}
	case stats.Conflicts:
		v.Title = "Conflicts"
	case stats.FailedCI:
		v.Title = "Failed CI after Ready"
	case stats.Escalations:
		v.Title = "Escalations"
	case stats.TestTime:
		v.Title = "Test time"
		v.Sample = strconv.Itoa(s.Steps.Counted) + " of " + commandsSample.count(s.Steps.Total) + " in " + tasksSample.count(s.Current.Counted)
	}
	v.Value = format(*s.Current.Value)
	if v.Sample == "" {
		v.Sample = of.count(s.Current.Counted)
	}
	if s.Previous.Value != nil {
		v.Change = format.change(s.Current, s.Previous, of)
	} else {
		v.Threshold = shareText(s.Threshold)
	}
	return v
}
