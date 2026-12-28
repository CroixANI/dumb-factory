package dashboard

import (
	"math"
	"strconv"
	"time"

	"dumb-factory/internal/panel"
	"dumb-factory/internal/store"
)

const (
	trendDays       = 7
	trendCost       = "cost"
	trendTokens     = "tokens"
	trendDateLayout = "Jan 2"
)

const (
	dayNoWork   = "nowork"
	dayNoData   = "nodata"
	dayUnknown  = "unknown"
	dayPartial  = "partial"
	dayComplete = "complete"
)

type trendView struct {
	Known  bool
	From   string
	To     string
	Charts []trendChart
}

type trendChart struct {
	Key      string
	Label    string
	Selected bool
	From     string
	To       string
	Days     []trendDay
	Total    trendAmount
}

type trendDay struct {
	Date   string
	Month  string
	Number int
	Amount trendAmount
	Height string
	Bar    bool
}

type trendAmount struct {
	Text           string
	Short          string
	Exact          string
	State          string
	Steps          int
	Eligible       int
	Measured       int
	InputMeasured  int
	OutputMeasured int
	Tokens         bool
	value          float64
}

type trendMetric struct {
	cost   store.Metric[float64]
	input  store.Metric[int64]
	output store.Metric[int64]
}

func (t *trendMetric) add(u store.Usage) {
	addMetric(&t.cost, u.CostUSD)
	addMetric(&t.input, u.InputTokens)
	addMetric(&t.output, u.OutputTokens)
}

func addMetric[T int64 | float64](sum *store.Metric[T], m store.Metric[T]) {
	sum.Eligible += m.Eligible
	sum.Measured += m.Measured
	if m.Total == nil {
		return
	}
	total := *m.Total
	if sum.Total != nil {
		total += *sum.Total
	}
	sum.Total = &total
}

func costAmount(u store.Usage) trendAmount {
	m := u.CostUSD
	a := trendAmount{Steps: u.Steps, Eligible: m.Eligible, Measured: m.Measured}
	if m.Total != nil {
		a.value = *m.Total
	}
	a.State = amountState(u.Steps, m.Eligible, m.Measured, m.Measured < m.Eligible)
	a.Text, a.Short, a.Exact = panel.CompactCost(a.value), wholeCost(a.value), exactCost(a.value)
	return a
}

func wholeCost(usd float64) string {
	switch {
	case usd <= 0:
		return "$0"
	case usd < 1:
		return "<$1"
	case math.Round(usd) < 10000:
		return "$" + strconv.FormatFloat(usd, 'f', 0, 64)
	default:
		return panel.CompactCost(usd)
	}
}

func tokenAmount(u store.Usage) trendAmount {
	in, out := u.InputTokens, u.OutputTokens
	a := trendAmount{Steps: u.Steps, Eligible: max(in.Eligible, out.Eligible), InputMeasured: in.Measured, OutputMeasured: out.Measured, Tokens: true}
	var total int64
	for _, m := range []store.Metric[int64]{in, out} {
		if m.Total != nil {
			total += *m.Total
		}
	}
	a.value = float64(total)
	a.Measured = max(in.Measured, out.Measured)
	a.State = amountState(u.Steps, a.Eligible, a.Measured, in.Measured < in.Eligible || out.Measured < out.Eligible)
	a.Text, a.Exact = panel.CompactCount(total), exactCount(total)
	return a
}

func amountState(steps, eligible, measured int, partial bool) string {
	switch {
	case steps == 0:
		return dayNoWork
	case eligible == 0:
		return dayNoData
	case measured == 0:
		return dayUnknown
	case partial:
		return dayPartial
	default:
		return dayComplete
	}
}

func (a trendAmount) Measurable() bool { return a.State == dayPartial || a.State == dayComplete }

func (a trendAmount) SameCoverage() bool { return a.InputMeasured == a.OutputMeasured }

func newTrend(snap *store.Snapshot) trendView {
	if snap.GeneratedAt.IsZero() {
		return trendView{}
	}
	byDay := make(map[string]store.Usage, len(snap.Aggregates.ByDay))
	for _, d := range snap.Aggregates.ByDay {
		byDay[d.Day] = d.Usage
	}
	end := snap.GeneratedAt.UTC()
	start := end.AddDate(0, 0, 1-trendDays)
	v := trendView{Known: true, From: start.Format(trendDateLayout), To: end.Format(trendDateLayout)}
	dates := make([]time.Time, trendDays)
	var usage []store.Usage
	var sum trendMetric
	for i := range dates {
		dates[i] = start.AddDate(0, 0, i)
		u := byDay[dates[i].Format(store.DayLayout)]
		usage = append(usage, u)
		sum.add(u)
	}
	total := store.Usage{CostUSD: sum.cost, InputTokens: sum.input, OutputTokens: sum.output}
	for _, u := range usage {
		total.Steps += u.Steps
	}
	v.Charts = []trendChart{
		newTrendChart(trendCost, "Cost", dates, usage, total, costAmount),
		newTrendChart(trendTokens, "Tokens", dates, usage, total, tokenAmount),
	}
	for i := range v.Charts {
		v.Charts[i].From, v.Charts[i].To = v.From, v.To
	}
	v.Charts[0].Selected = true
	return v
}

func newTrendChart(key, label string, dates []time.Time, usage []store.Usage, total store.Usage, amount func(store.Usage) trendAmount) trendChart {
	c := trendChart{Key: key, Label: label, Total: amount(total)}
	largest := 0.0
	for i, date := range dates {
		d := trendDay{Date: date.Format(store.DayLayout), Month: date.Format("Jan"), Number: date.Day(), Amount: amount(usage[i])}
		largest = max(largest, d.Amount.value)
		c.Days = append(c.Days, d)
	}
	for i := range c.Days {
		d := &c.Days[i]
		height := 0.0
		if d.Amount.Measurable() && d.Amount.value > 0 && largest > 0 {
			height, d.Bar = d.Amount.value*100/largest, true
		}
		d.Height = percent(height)
	}
	return c
}

func percent(value float64) string {
	return strconv.FormatFloat(value, 'f', 3, 64)
}
