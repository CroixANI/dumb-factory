package stats

import (
	"cmp"
	"math"
	"slices"
	"time"

	"dumb-factory/internal/store"
)

type Agent struct {
	Provider, Model, Role string
}

type AgentWork struct {
	Agent
	Steps                     *int
	CostUSD                   store.Metric[float64]
	InputTokens, OutputTokens store.Metric[int64]
}

type WeeklyLimit struct {
	Provider, Group string
	Days            Coverage
	Points          *float64
}

type dailySamples struct {
	slots  slotTotals
	work   map[Agent]*AgentWork
	limits map[store.LimitKey]map[string]float64
}

func (d *dailySamples) add(p *Period, file store.DailyFile, q Query) {
	if d.work == nil {
		d.slots.incomplete = make(map[string]bool)
		d.work = make(map[Agent]*AgentWork)
		d.limits = make(map[store.LimitKey]map[string]float64)
	}
	through := q.Now.UTC().Truncate(time.Hour).Add(time.Hour)
	d.slots.hours.Total += int(min(p.End.Sub(p.Start), through.Sub(p.Start)) / time.Hour)
	for _, day := range file.Days {
		at, err := time.Parse(store.DayLayout, day.Day)
		if err != nil || !within(at, p.Start, p.End) {
			continue
		}
		if day.Incomplete {
			d.slots.incomplete[day.Day] = true
		}
		for _, hour := range day.Hours {
			d.slots.add(hour, at, q)
		}
		for _, usage := range day.AgentUsage {
			d.addWork(usage)
		}
		for _, limit := range day.LimitUse {
			if limit.Window != store.LimitWindowWeekly {
				continue
			}
			days := d.limits[limit.LimitKey]
			if days == nil {
				days = make(map[string]float64)
				d.limits[limit.LimitKey] = days
			}
			if limit.Readings >= 2 && limit.Points != nil && valid(*limit.Points) {
				days[day.Day] = max(days[day.Day], *limit.Points)
			}
		}
	}
}

func (d *dailySamples) addWork(row store.DailyAgentUsage) {
	key := Agent{row.Provider, row.Model, row.Role}
	a := d.work[key]
	if a == nil {
		a = &AgentWork{Agent: key, Steps: ptr(0)}
		d.work[key] = a
	}
	u := row.Usage
	if a.Steps == nil || u.Steps < 0 || *a.Steps > math.MaxInt-u.Steps {
		*a = AgentWork{Agent: key}
		return
	}
	*a.Steps += u.Steps
	addMetric(&a.CostUSD, u.CostUSD.Total, u.CostUSD.Measured, u.Steps)
	addMetric(&a.InputTokens, u.InputTokens.Total, u.InputTokens.Measured, u.Steps)
	addMetric(&a.OutputTokens, u.OutputTokens.Total, u.OutputTokens.Measured, u.Steps)
}

func (d *dailySamples) finish(p *Period, days int) {
	p.Slots = d.slots.result()
	for _, a := range d.work {
		p.Work = append(p.Work, *a)
	}
	slices.SortFunc(p.Work, func(a, b AgentWork) int {
		if a.Provider != b.Provider {
			return cmp.Compare(a.Provider, b.Provider)
		}
		if a.Model != b.Model {
			return cmp.Compare(a.Model, b.Model)
		}
		return cmp.Compare(a.Role, b.Role)
	})
	for key, values := range d.limits {
		limit := WeeklyLimit{Provider: key.Provider, Group: key.Group, Days: Coverage{len(values), days}}
		var sum float64
		for at := p.Start; at.Before(p.End); at = at.AddDate(0, 0, 1) {
			sum += values[at.Format(store.DayLayout)]
		}
		if len(values) > 0 && valid(sum) {
			limit.Points = &sum
		}
		p.Limits = append(p.Limits, limit)
	}
	slices.SortFunc(p.Limits, func(a, b WeeklyLimit) int {
		if a.Provider != b.Provider {
			return cmp.Compare(a.Provider, b.Provider)
		}
		return cmp.Compare(a.Group, b.Group)
	})
}
