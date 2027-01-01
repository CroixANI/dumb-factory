package hub

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"dumb-factory/internal/panel"
	"dumb-factory/internal/stats"
	"dumb-factory/internal/store"
)

type figureView struct {
	Label    string
	Value    string
	State    string
	Notes    []string
	Coverage string
	Short    string
	Before   string
	Change   *changeView
	Compact  bool
}

type changeView struct {
	Kind  string
	Text  string
	Short string
	Tone  string
}

func (c *changeView) toned(lowerIsBetter bool) *changeView {
	if c != nil && (c.Kind == "up" || c.Kind == "down") {
		c.Tone = "bad"
		if (c.Kind == "down") == lowerIsBetter {
			c.Tone = "good"
		}
	}
	return c
}

func (v figureView) toned(lowerIsBetter bool) figureView {
	v.Change.toned(lowerIsBetter)
	return v
}

func (v figureView) noted(notes ...string) figureView {
	v.Notes = append(v.Notes, notes...)
	return v
}

type sample struct {
	verb, one, many string
}

var (
	tasksSample    = sample{"known for", "task", "tasks"}
	reviewedSample = sample{"known for", "reviewed task", "reviewed tasks"}
	commandsSample = sample{"known for", "coding or fix step", "coding and fix steps"}
	stepsSample    = sample{"known for", "step", "steps"}
	daysSample     = sample{"known for", "day", "days"}
	hoursSample    = sample{"recorded in", "repository hour", "repository hours"}
)

func (s sample) count(n int) string { return count(n, s.one, s.many) }

func (s sample) coverage(c stats.Coverage) string {
	if c.Counted == c.Total {
		return s.count(c.Total)
	}
	return fmt.Sprintf("%s %d of %s", s.verb, c.Counted, s.count(c.Total))
}

func shortCoverage(c stats.Coverage) string {
	if c.Counted == c.Total {
		return ""
	}
	return strconv.Itoa(c.Counted) + "/" + strconv.Itoa(c.Total)
}

const maxShownPoints = 9999

type unit func(float64) string

func costText(usd float64) string { return panel.CompactCost(usd) }

func costBoundText(usd float64) string {
	const roundingError = 1e-9
	step := 0.01
	switch {
	case usd >= 10_000:
		step = math.Pow(10, math.Floor(math.Log10(usd))-2)
	case usd >= 1000:
		step = 1
	}
	return "≥ " + costText(math.Floor(usd/step+roundingError)*step)
}

func partialCostFigure(usd float64, c stats.Coverage) figureView {
	return figureView{
		Value: costBoundText(usd), State: "partial",
		Short:    "partial " + strconv.Itoa(c.Counted) + "/" + strconv.Itoa(c.Total),
		Coverage: fmt.Sprintf("partial cost for %d of %s", c.Counted, tasksSample.count(c.Total)),
	}
}

func tokensText(tokens float64) string {
	if tokens >= math.MaxInt64 {
		return panel.CompactCount(math.MaxInt64)
	}
	return panel.CompactCount(int64(math.Round(tokens)))
}

func tokensBoundText(tokens float64) string {
	const threeSignificantDigits = 1000
	floor := int64(math.MaxInt64)
	if tokens < math.MaxInt64 {
		floor = int64(math.Floor(tokens))
	}
	step := int64(1)
	for floor/step >= threeSignificantDigits {
		step *= 10
	}
	return "≥ " + panel.CompactCount(floor/step*step)
}

func roundsText(rounds float64) string { return strconv.FormatFloat(rounds, 'f', 1, 64) }

func secondsText(seconds float64) string {
	switch {
	case seconds == 0:
		return "0m"
	case seconds < 1:
		return "<1s"
	case math.Round(seconds) < 60:
		return strconv.FormatFloat(math.Round(seconds), 'f', 0, 64) + "s"
	default:
		return elapsed(time.Duration(math.Round(seconds/60)) * time.Minute)
	}
}

func shareText(share float64) string {
	percent := math.Round(share * 100)
	switch {
	case share > 0 && percent == 0:
		return "<1%"
	case share < 1 && percent == 100:
		return ">99%"
	default:
		return strconv.FormatFloat(percent, 'f', 0, 64) + "%"
	}
}

func (u unit) figure(current, previous stats.Figure, of sample) figureView {
	v := figureView{Coverage: of.coverage(current.Coverage), Short: shortCoverage(current.Coverage)}
	switch {
	case current.Value != nil:
		v.Value, v.State = u(*current.Value), "complete"
		v.Change = u.change(current, previous)
		if v.Change.Kind != "none" {
			v.Before = strconv.Itoa(previous.Counted) + " before"
		}
	case current.Counted == current.Total:
		v.Value, v.State = "no data", "nodata"
	default:
		v.Value, v.State = "unknown", "unknown"
	}
	return v
}

func (u unit) distribution(current, previous stats.Distribution, of sample) figureView {
	v := u.figure(current.Median, previous.Median, of)
	if current.P90 != nil {
		v.Notes = append(v.Notes, "p90 "+u(*current.P90))
	}
	return v
}

func (u unit) change(current, previous stats.Figure) *changeView {
	if current.Change == nil || previous.Value == nil {
		return &changeView{Kind: "none", Text: "no comparison"}
	}
	before := u(*previous.Value)
	switch change := current.Change; {
	case change.Percent != nil:
		return newChange(*change.Percent, "%", before)
	case change.Points != nil:
		return newChange(*change.Points, " points", before)
	default:
		return &changeView{Kind: "was", Text: "was " + before}
	}
}

func newChange(delta float64, unitName, before string) *changeView {
	if delta == 0 {
		return &changeView{Kind: "same", Text: "no change from " + before}
	}
	v := &changeView{Kind: "up", Text: "+"}
	if delta < 0 {
		v.Kind, v.Text = "down", "−"
	}
	v.Short = deltaText(math.Abs(delta)) + unitName
	v.Text += v.Short + " from " + before
	return v
}

func deltaText(delta float64) string {
	switch {
	case delta < 0.05:
		return "<0.1"
	case delta < 9.95:
		return strings.TrimSuffix(strconv.FormatFloat(delta, 'f', 1, 64), ".0")
	case delta <= 9999:
		return strconv.FormatFloat(math.Round(delta), 'f', 0, 64)
	default:
		return ">9999"
	}
}

func observedPointsText(points float64) string {
	const roundingError = 1e-9
	tenths := math.Floor(min(points, maxShownPoints)*10 + roundingError)
	if points > 0 && tenths == 0 {
		return "more than 0 points"
	}
	return "≥ " + strconv.FormatFloat(tenths/10, 'f', -1, 64) + " points"
}

func metricFigure[T int64 | float64](u unit, m store.Metric[T], of sample) figureView {
	f := stats.Figure{Coverage: stats.Coverage{Counted: m.Measured, Total: m.Eligible}}
	v := figureView{Coverage: of.coverage(f.Coverage), Short: shortCoverage(f.Coverage)}
	switch {
	case m.Total != nil:
		v.Value, v.State = u(float64(*m.Total)), "complete"
	case m.Eligible == 0:
		v.Value, v.State = "no data", "nodata"
	default:
		v.Value, v.State = "unknown", "unknown"
	}
	return v
}

func countFigure(n int) figureView { return figureView{Value: strconv.Itoa(n), State: "complete"} }

func coverageFigure(text string) figureView { return figureView{Value: text, State: "coverage"} }

func absentFigure() figureView { return figureView{Value: "—", State: "absent"} }
