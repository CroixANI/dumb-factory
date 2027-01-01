package store

import (
	"math"
	"sort"
	"time"
)

const DayLayout = "2006-01-02"

const usageWindowDays = 7

type Metric[T int64 | float64] struct {
	Total    *T  `json:"total"`
	Measured int `json:"measured"`
	Eligible int `json:"eligible"`
}

func (m *Metric[T]) Clone() *Metric[T] {
	if m == nil {
		return nil
	}
	out := *m
	out.Total = clonePtr(m.Total)
	return &out
}

func (m Metric[T]) Known() bool { return m.Total != nil }

func (m Metric[T]) Partial() bool { return m.Measured > 0 && m.Measured < m.Eligible }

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

func (m *Metric[T]) merge(o Metric[T]) {
	m.Eligible += o.Eligible
	m.Measured += o.Measured
	if o.Total == nil {
		return
	}
	sum := *o.Total
	if m.Total != nil {
		sum += *m.Total
	}
	m.Total = &sum
}

type Usage struct {
	Steps            int             `json:"steps"`
	DurationMS       int64           `json:"duration_ms"`
	AvgDurationMS    int64           `json:"avg_duration_ms"`
	InputTokens      Metric[int64]   `json:"input_tokens"`
	OutputTokens     Metric[int64]   `json:"output_tokens"`
	CacheReadTokens  Metric[int64]   `json:"cache_read_tokens"`
	CacheWriteTokens Metric[int64]   `json:"cache_write_tokens"`
	ReasoningTokens  Metric[int64]   `json:"reasoning_tokens"`
	CostUSD          Metric[float64] `json:"cost_usd"`
}

func (u *Usage) add(st *Step) {
	u.Steps++
	if st.DurationMS > 0 {
		u.DurationMS += st.DurationMS
	}
	u.AvgDurationMS = u.DurationMS / int64(u.Steps)
	if st.WorkerID == WorkerHost {
		return
	}
	cacheRead, cacheWrite, reasoning := st.detailCounts()
	u.InputTokens.add(validCount(st.InputTokens))
	u.OutputTokens.add(validCount(st.OutputTokens))
	u.CacheReadTokens.add(validCount(cacheRead))
	u.CacheWriteTokens.add(validCount(cacheWrite))
	u.ReasoningTokens.add(validCount(reasoning))
	u.CostUSD.add(validCost(st.CostUSD))
}

func (u *Usage) merge(o Usage) {
	u.Steps += o.Steps
	u.DurationMS += o.DurationMS
	if u.Steps > 0 {
		u.AvgDurationMS = u.DurationMS / int64(u.Steps)
	}
	u.InputTokens.merge(o.InputTokens)
	u.OutputTokens.merge(o.OutputTokens)
	u.CacheReadTokens.merge(o.CacheReadTokens)
	u.CacheWriteTokens.merge(o.CacheWriteTokens)
	u.ReasoningTokens.merge(o.ReasoningTokens)
	u.CostUSD.merge(o.CostUSD)
}

func (st *Step) detailCounts() (cacheRead, cacheWrite, reasoning *int64) {
	cacheRead, cacheWrite, reasoning = st.CacheReadTokens, st.CacheWriteTokens, st.ReasoningTokens
	legacy := st.ACP
	if legacy == nil || legacy.Continuation == "reused" {
		return cacheRead, cacheWrite, reasoning
	}
	if cacheRead == nil {
		cacheRead = legacy.CachedReadTokens
	}
	if cacheWrite == nil {
		cacheWrite = legacy.CachedWriteTokens
	}
	if reasoning == nil {
		reasoning = legacy.ThoughtTokens
	}
	return cacheRead, cacheWrite, reasoning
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

type RunCounts struct {
	Total       int `json:"total"`
	Running     int `json:"running"`
	Succeeded   int `json:"succeeded"`
	Failed      int `json:"failed"`
	Escalated   int `json:"escalated"`
	Interrupted int `json:"interrupted"`
	Other       int `json:"other"`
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

type DayUsage struct {
	Day   string    `json:"day"`
	Runs  RunCounts `json:"runs"`
	Usage Usage     `json:"usage"`
}

type KeyUsage struct {
	Key   string `json:"key"`
	Usage Usage  `json:"usage"`
}

type ModelUsage struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
	Usage    Usage  `json:"usage"`
}

type UsageWindow struct {
	From       string       `json:"from"`
	To         string       `json:"to"`
	ByProvider []KeyUsage   `json:"by_provider"`
	ByModel    []ModelUsage `json:"by_model"`
	ByRole     []KeyUsage   `json:"by_role"`
}

type Aggregates struct {
	Runs       RunCounts    `json:"runs"`
	Usage      Usage        `json:"usage"`
	ByDay      []DayUsage   `json:"by_day"`
	ByProvider []KeyUsage   `json:"by_provider"`
	ByModel    []ModelUsage `json:"by_model"`
	ByRole     []KeyUsage   `json:"by_role"`
	Last7Days  *UsageWindow `json:"last_7_days"`
}

type modelKey struct{ provider, model string }

type breakdown struct {
	providers map[string]*Usage
	models    map[modelKey]*Usage
	roles     map[string]*Usage
}

func newBreakdown() breakdown {
	return breakdown{providers: map[string]*Usage{}, models: map[modelKey]*Usage{}, roles: map[string]*Usage{}}
}

func (b breakdown) add(st *Step) {
	getUsage(b.providers, st.Provider).add(st)
	getUsage(b.models, modelKey{st.Provider, st.Model}).add(st)
	getUsage(b.roles, st.Role).add(st)
}

func Aggregate(runs []RunSummary, now time.Time) Aggregates {
	last := make(map[string]int, len(runs))
	for i := range runs {
		if j, seen := last[runs[i].RunID]; seen && runs[j].Revision > runs[i].Revision {
			continue
		}
		last[runs[i].RunID] = i
	}
	days := map[string]*DayUsage{}
	all, recent := newBreakdown(), newBreakdown()
	to := now.UTC().Format(DayLayout)
	from := now.UTC().AddDate(0, 0, 1-usageWindowDays).Format(DayLayout)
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
		executions := make(map[string]bool, len(r.Steps))
		for j := range r.Steps {
			st := &r.Steps[j]
			key := executionKey(r.RunID, j, st)
			if executions[key] {
				continue
			}
			executions[key] = true
			agg.Usage.add(st)
			d := day(stepTime(r, st))
			d.Usage.add(st)
			all.add(st)
			if d.Day >= from && d.Day <= to {
				recent.add(st)
			}
		}
	}

	agg.ByDay = make([]DayUsage, 0, len(days))
	for _, d := range days {
		agg.ByDay = append(agg.ByDay, *d)
	}
	sort.Slice(agg.ByDay, func(i, j int) bool { return agg.ByDay[i].Day < agg.ByDay[j].Day })
	agg.ByProvider = keyUsages(all.providers)
	agg.ByModel = modelUsages(all.models)
	agg.ByRole = keyUsages(all.roles)
	if now.IsZero() {
		return agg
	}
	agg.Last7Days = &UsageWindow{
		From:       from,
		To:         to,
		ByProvider: keyUsages(recent.providers),
		ByModel:    modelUsages(recent.models),
		ByRole:     keyUsages(recent.roles),
	}
	return agg
}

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

func modelUsages(m map[modelKey]*Usage) []ModelUsage {
	out := make([]ModelUsage, 0, len(m))
	for k, u := range m {
		out = append(out, ModelUsage{Provider: k.provider, Model: k.model, Usage: *u})
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Provider != b.Provider {
			return a.Provider < b.Provider
		}
		return a.Model < b.Model
	})
	return out
}
