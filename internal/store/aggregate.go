package store

import (
	"math"
	"sort"
	"time"
)

// DayLayout formats the UTC calendar day used to group aggregates.
const DayLayout = "2006-01-02"

// Metric is an aggregate of one optional numeric step metric. Eligible counts
// the steps considered and Measured those that reported a value. Total is nil
// while no step reported a value, so an unknown total is distinguishable from
// a measured zero, and Measured < Eligible marks partial coverage.
type Metric[T int64 | float64] struct {
	Total    *T  `json:"total"`
	Measured int `json:"measured"`
	Eligible int `json:"eligible"`
}

// Known reports whether at least one sample was measured.
func (m Metric[T]) Known() bool { return m.Total != nil }

// Partial reports whether some but not all eligible samples were measured.
func (m Metric[T]) Partial() bool { return m.Measured > 0 && m.Measured < m.Eligible }

// add counts one eligible sample; a nil value stays unknown.
func (m *Metric[T]) add(v *T) {
	m.Eligible++
	if v == nil {
		return
	}
	m.Measured++
	sum := *v
	if m.Total != nil {
		sum += *m.Total
	}
	m.Total = &sum
}

// Usage aggregates step metrics. Each step is counted exactly once.
type Usage struct {
	Steps int `json:"steps"`
	// DurationMS is the summed step duration; AvgDurationMS is its mean
	// over Steps (zero when there are no steps).
	DurationMS    int64           `json:"duration_ms"`
	AvgDurationMS int64           `json:"avg_duration_ms"`
	InputTokens   Metric[int64]   `json:"input_tokens"`
	OutputTokens  Metric[int64]   `json:"output_tokens"`
	CostUSD       Metric[float64] `json:"cost_usd"`
}

// add counts one step. Negative token counts and negative or non-finite
// costs are treated as unknown rather than corrupting the totals.
func (u *Usage) add(st *Step) {
	u.Steps++
	if st.DurationMS > 0 {
		u.DurationMS += st.DurationMS
	}
	u.AvgDurationMS = u.DurationMS / int64(u.Steps)
	// Host steps are not harness invocations, so they report no usage and
	// must not make cost and token coverage look partial.
	if st.WorkerID == WorkerHost {
		return
	}
	u.InputTokens.add(validCount(st.InputTokens))
	u.OutputTokens.add(validCount(st.OutputTokens))
	u.CostUSD.add(validCost(st.CostUSD))
}

func validCount(v *int64) *int64 {
	if v == nil || *v < 0 {
		return nil
	}
	return v
}

func validCost(v *float64) *float64 {
	if v == nil || *v < 0 || math.IsNaN(*v) || math.IsInf(*v, 0) {
		return nil
	}
	return v
}

// RunCounts counts runs by status.
type RunCounts struct {
	Total       int `json:"total"`
	Running     int `json:"running"`
	Succeeded   int `json:"succeeded"`
	Failed      int `json:"failed"`
	Escalated   int `json:"escalated"`
	Interrupted int `json:"interrupted"`
	// Other counts runs with an empty or unrecognized status.
	Other int `json:"other"`
}

func (c *RunCounts) add(s Status) {
	c.Total++
	switch s {
	case StatusRunning:
		c.Running++
	case StatusSucceeded:
		c.Succeeded++
	case StatusFailed:
		c.Failed++
	case StatusEscalated:
		c.Escalated++
	case StatusInterrupted:
		c.Interrupted++
	default:
		c.Other++
	}
}

// DayUsage is the breakdown for one UTC day. Runs are grouped by the day
// they started and steps by the day they finished (or started, falling back
// to the run start).
type DayUsage struct {
	Day   string    `json:"day"`
	Runs  RunCounts `json:"runs"`
	Usage Usage     `json:"usage"`
}

// KeyUsage is the breakdown for one provider or role. An empty key groups
// steps that did not record the value.
type KeyUsage struct {
	Key   string `json:"key"`
	Usage Usage  `json:"usage"`
}

// ModelUsage is the breakdown for one provider and model pair. Empty values
// group steps that did not record them.
type ModelUsage struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
	Usage    Usage  `json:"usage"`
}

// Aggregates are run and step statistics rebuilt from run summaries. Events
// are never replayed into totals. Breakdowns are sorted by key.
type Aggregates struct {
	Runs       RunCounts    `json:"runs"`
	Usage      Usage        `json:"usage"`
	ByDay      []DayUsage   `json:"by_day"`
	ByProvider []KeyUsage   `json:"by_provider"`
	ByModel    []ModelUsage `json:"by_model"`
	ByRole     []KeyUsage   `json:"by_role"`
}

// Aggregate computes statistics over runs. A run ID that appears more than
// once is counted only for its last occurrence, so a recovered summary and a
// later update of the same run are never counted twice.
func Aggregate(runs []RunSummary) Aggregates {
	last := make(map[string]int, len(runs))
	for i := range runs {
		last[runs[i].RunID] = i
	}
	type modelKey struct{ provider, model string }
	days := map[string]*DayUsage{}
	providers := map[string]*Usage{}
	models := map[modelKey]*Usage{}
	roles := map[string]*Usage{}
	day := func(t time.Time) *DayUsage {
		k := t.UTC().Format(DayLayout)
		d := days[k]
		if d == nil {
			d = &DayUsage{Day: k}
			days[k] = d
		}
		return d
	}

	var agg Aggregates
	for i := range runs {
		r := &runs[i]
		if last[r.RunID] != i {
			continue
		}
		agg.Runs.add(r.Status)
		day(r.StartedAt).Runs.add(r.Status)
		for j := range r.Steps {
			st := &r.Steps[j]
			agg.Usage.add(st)
			day(stepTime(r, st)).Usage.add(st)
			getUsage(providers, st.Provider).add(st)
			getUsage(models, modelKey{st.Provider, st.Model}).add(st)
			getUsage(roles, st.Role).add(st)
		}
	}

	agg.ByDay = make([]DayUsage, 0, len(days))
	for _, d := range days {
		agg.ByDay = append(agg.ByDay, *d)
	}
	sort.Slice(agg.ByDay, func(i, j int) bool { return agg.ByDay[i].Day < agg.ByDay[j].Day })
	agg.ByProvider = keyUsages(providers)
	agg.ByRole = keyUsages(roles)
	agg.ByModel = make([]ModelUsage, 0, len(models))
	for k, u := range models {
		agg.ByModel = append(agg.ByModel, ModelUsage{Provider: k.provider, Model: k.model, Usage: *u})
	}
	sort.Slice(agg.ByModel, func(i, j int) bool {
		a, b := agg.ByModel[i], agg.ByModel[j]
		if a.Provider != b.Provider {
			return a.Provider < b.Provider
		}
		return a.Model < b.Model
	})
	return agg
}

// stepTime is the time used to assign a step to a day.
func stepTime(r *RunSummary, st *Step) time.Time {
	switch {
	case st.FinishedAt != nil && !st.FinishedAt.IsZero():
		return *st.FinishedAt
	case st.StartedAt != nil && !st.StartedAt.IsZero():
		return *st.StartedAt
	default:
		return r.StartedAt
	}
}

func getUsage[K comparable](m map[K]*Usage, k K) *Usage {
	u := m[k]
	if u == nil {
		u = &Usage{}
		m[k] = u
	}
	return u
}

func keyUsages(m map[string]*Usage) []KeyUsage {
	out := make([]KeyUsage, 0, len(m))
	for k, u := range m {
		out = append(out, KeyUsage{Key: k, Usage: *u})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out
}
