package hub

import (
	"fmt"
	"math"
	"strconv"
	"time"

	"dumb-factory/internal/panel"
	"dumb-factory/internal/stats"
)

const (
	comparisonHeadroom = 1.06
	shareScaleFactor   = 3
)

type checkView struct {
	Key, Kind     string
	Title, Name   string
	State         stats.SignalState
	Value, Detail string
	Change        *changeView
	Rule, Scale   string
	Sample, Need  string
	Fill, Mark    string
	Forecast      *forecastView
}

type forecastView struct {
	Observed, Limit, Reset panel.Clock
	Early                  string
	UsedUp                 bool
}

func (c checkView) Fired() bool { return c.State == stats.SignalFired }

func (c checkView) Within() bool { return c.State == stats.SignalWithin }

type signalsView struct {
	Checks                      []checkView
	Fired, Within, Insufficient int
	Available                   bool
}

func (s signalsView) Cards() []checkView { return s.Checks[:s.Fired] }

func (s signalsView) Total() int { return len(s.Checks) }

func (b statisticsBuilder) signals(report stats.Report) signalsView {
	v := signalsView{Available: report.SignalsAvailable}
	for _, state := range []stats.SignalState{stats.SignalFired, stats.SignalWithin, stats.SignalInsufficient} {
		for _, check := range report.Checks {
			if check.State == state {
				v.Checks = append(v.Checks, b.check(check))
			}
		}
	}
	for _, check := range v.Checks {
		switch check.State {
		case stats.SignalFired:
			v.Fired++
		case stats.SignalWithin:
			v.Within++
		default:
			v.Insufficient++
		}
	}
	return v
}

func (b statisticsBuilder) check(s stats.Signal) checkView {
	v := checkView{Key: string(s.Kind), Kind: string(s.Kind), State: s.State}
	switch s.Kind {
	case stats.WeeklyPace:
		b.weeklyCheck(&v, s.Forecast)
	case stats.CostPerTask, stats.PhaseTime, stats.FirstRoundApprovals, stats.ReviewRounds:
		b.comparisonCheck(&v, s)
	default:
		b.shareCheck(&v, s)
	}
	if v.Title == "" {
		v.Title = v.Name
	}
	return v
}

func (b statisticsBuilder) comparisonCheck(v *checkView, s stats.Signal) {
	format, what := unit(secondsText), "tasks"
	switch s.Kind {
	case stats.CostPerTask:
		format = costText
		v.Name = "Median cost per task"
		v.Rule = fmt.Sprintf("≥%g× previous median", stats.MinCostFactor)
	case stats.FirstRoundApprovals:
		format, what = shareText, "reviewed tasks"
		v.Name = "First-round approvals"
		v.Rule = "<" + shareText(stats.ApprovalFloor) + " and lower than before"
	case stats.ReviewRounds:
		format, what = roundsText, "reviewed tasks"
		v.Name = "Review rounds"
		v.Rule = fmt.Sprintf("+%g rounds", stats.MinRoundIncrease)
	default:
		v.Key += "-" + string(s.Phase)
		for _, row := range phaseRows {
			if row.phase == s.Phase {
				v.Name = row.name
				if b.quiet && row.human {
					v.Name += ", " + adjustedLabel
				}
			}
		}
		v.Title = v.Name + " takes longer"
		v.Name += " time"
		v.Rule = fmt.Sprintf("≥%g× previous median and +%dm", stats.MinPhaseFactor, int(stats.MinPhaseIncrease.Minutes()))
		what = "tasks with this phase"
	}
	v.Value = figureText(format, s.Current)
	v.Sample = fmt.Sprintf("%d %s now, %d before", s.Current.Counted, what, s.Previous.Counted)
	if s.Previous.Value != nil && s.Kind != stats.FirstRoundApprovals {
		v.Rule += " (" + format(s.Threshold) + ")"
	}
	if s.State == stats.SignalInsufficient {
		v.Need = fmt.Sprintf("needs %d in each period", stats.MinSignalTasks)
		if min(s.Current.Counted, s.Previous.Counted) >= stats.MinSignalTasks {
			v.Need = "needs complete records in both periods"
		}
		return
	}
	v.Change = format.change(s.Current, s.Previous).toned(s.Kind != stats.FirstRoundApprovals)
	scale := max(*s.Current.Value, s.Threshold) * comparisonHeadroom
	if s.Kind == stats.FirstRoundApprovals {
		scale = 1
	}
	v.setBar(*s.Current.Value, s.Threshold, scale)
}

func (b statisticsBuilder) shareCheck(v *checkView, s stats.Signal) {
	v.Value, v.Rule = figureText(shareText, s.Current), "≥"+shareText(s.Threshold)
	part := 0
	if s.Current.Value != nil {
		part = int(math.Round(*s.Current.Value * float64(s.Current.Counted)))
	}
	affected := fmt.Sprintf("%d of %d ", part, s.Current.Counted)
	v.Need = fmt.Sprintf("needs %d tasks", stats.MinSignalTasks)
	switch s.Kind {
	case stats.Conflicts:
		v.Name, v.Detail = "Conflicts", affected+"needed a conflict repair"
		v.Rule += " of deliveries"
		v.Sample = count(s.Current.Counted, "delivery", "deliveries")
	case stats.FailedCI:
		v.Name, v.Detail = "Failed CI after Ready", affected+"failed CI after Ready"
		v.Rule += " of deliveries"
		v.Sample = count(s.Current.Counted, "delivery with a CI result", "deliveries with a CI result")
	case stats.Escalations:
		v.Name, v.Detail = "Escalations", affected+"were escalated"
		v.Rule += " of finished tasks"
		v.Sample = count(s.Current.Counted, "finished task", "finished tasks")
	case stats.TestTime:
		v.Name, v.Detail = "Test time", "of coding and fix time"
		v.Rule += " of coding and fix time"
		v.Sample = strconv.Itoa(s.Steps.Counted) + " of " + commandsSample.count(s.Steps.Total) + " in " + tasksSample.count(s.Current.Counted)
		v.Need += " and half of the steps"
	case stats.NoEligibleTasks, stats.BlockedByMerges:
		b.slotCheck(v, s)
	}
	if s.State != stats.SignalInsufficient {
		v.Need = ""
		scale := min(1, max(*s.Current.Value, s.Threshold*shareScaleFactor))
		v.Scale = "scale 0–" + shareText(scale)
		v.setBar(*s.Current.Value, s.Threshold, scale)
	}
}

func (b statisticsBuilder) slotCheck(v *checkView, s stats.Signal) {
	v.Key += "-" + s.Repository
	v.Name = "No eligible tasks · " + s.Repository
	v.Rule += " of slot time"
	if s.Kind == stats.BlockedByMerges {
		v.Name = "Blocked by merges · " + s.Repository
		if b.quiet {
			v.Rule += " " + outsideLabel
		}
	}
	if s.Current.Value != nil && s.Slots.Total != nil {
		total := s.Slots.Total.Hours()
		v.Detail = signalHours(*s.Current.Value*total) + " of " + signalHours(total) + " slot hours"
		if s.Slots.Estimated {
			v.Detail += ", estimated"
		}
		v.Sample = v.Detail
	}
	v.Need = runningNeed(s.Slots.Running)
}

func runningNeed(running *time.Duration) string {
	var known time.Duration
	if running != nil {
		known = *running
	}
	return fmt.Sprintf("needs %dh running, has %s", int(stats.MinRunning.Hours()), secondsText(known.Seconds()))
}

func (b statisticsBuilder) weeklyCheck(v *checkView, f *stats.LimitForecast) {
	name := shorten(f.Provider, maxLabelLength)
	if f.Group != "" {
		name += " · " + shorten(f.Group, maxLabelLength)
	}
	v.Key += "-" + f.Provider + "-" + f.Group
	v.Name, v.Value, v.Rule = "Weekly limit · "+name, shareText(f.UsedPercent/100), "reaches 100% before reset"
	v.Forecast = &forecastView{Observed: panel.NewClock(f.ObservedAt, b.at), UsedUp: f.UsedUp()}
	switch v.State {
	case stats.SignalInsufficient:
		v.Need = "needs a reading of the current week from the last 30 minutes"
		return
	case stats.SignalFired:
		v.Forecast.Reset = panel.NewClock(f.ResetsAt, b.at)
		if f.UsedUp() {
			v.Sample = "limit already reached"
			break
		}
		v.Forecast.Limit = panel.NewClock(f.LimitAt, b.at)
		v.Forecast.Early = earlyText(f.ResetsAt.Sub(f.LimitAt))
	}
	v.setBar(f.UsedPercent, f.ElapsedPercent, 100)
}

func (c *checkView) setBar(value, mark, scale float64) {
	c.Fill, c.Mark = "0%", "0%"
	if scale > 0 {
		c.Fill, c.Mark = svgPercent(min(value/scale, 1)), svgPercent(min(mark/scale, 1))
	}
}

func earlyText(early time.Duration) string {
	if early >= time.Hour {
		return strconv.Itoa(int(early.Hours())) + "h"
	}
	return secondsText(early.Seconds())
}

func figureText(format unit, figure stats.Figure) string {
	switch {
	case figure.Value != nil:
		return format(*figure.Value)
	case figure.Counted == figure.Total:
		return "no data"
	default:
		return "unknown"
	}
}

func signalHours(hours float64) string {
	if hours > 0 && hours < 0.01 {
		return "<0.01"
	}
	return strconv.FormatFloat(math.Round(hours*100)/100, 'f', -1, 64)
}
