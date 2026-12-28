package dashboard

import (
	"math"
	"time"

	"dumb-factory/internal/panel"
	"dumb-factory/internal/store"
)

const (
	usageProvider = "provider"
	usageModel    = "model"
	usageRole     = "role"
	unknownKey    = "(unknown)"
	mergeWaitName = "merge wait"
	barShares     = 20
)

type periodView struct {
	From string
	To   string
}

func newPeriod(w *store.UsageWindow) *periodView {
	if w == nil {
		return nil
	}
	return &periodView{From: shortDay(w.From), To: shortDay(w.To)}
}

func shortDay(day string) string {
	t, err := time.Parse(store.DayLayout, day)
	if err != nil {
		return day
	}
	return t.Format(trendDateLayout)
}

type usageTab struct {
	Key      string
	Label    string
	Selected bool
	Rows     []breakdownRow
}

type breakdownRow struct {
	usageView
	Name       string
	HostOnly   bool
	AvgUnknown bool
	Price      string
}

func (r breakdownRow) TokensUnknown() bool { return r.Input.Measured == 0 && r.Output.Measured == 0 }

func (r breakdownRow) SameTokenCoverage() bool { return r.Input.Measured == r.Output.Measured }

func (r breakdownRow) SameCoverage() bool {
	return r.SameTokenCoverage() && r.Cost.Measured == r.Input.Measured
}

func newBreakdownRow(key string, u store.Usage) breakdownRow {
	v := newUsage(key, u)
	v.AvgTime = spacedDuration(u.AvgDurationMS)
	r := breakdownRow{usageView: v, Name: v.Key, HostOnly: hostOnly(u)}
	if r.HostOnly && key == string(store.StageWaitingMerge) {
		r.Name = mergeWaitName
	}
	if total := u.CostUSD.Total; total != nil {
		r.Price = panel.CompactCost(*total)
	}
	return r
}

func hostOnly(u store.Usage) bool { return u.Steps > 0 && u.CostUSD.Eligible == 0 }

func hostUsage(byRole []store.KeyUsage) store.Usage {
	var host store.Usage
	for _, role := range byRole {
		if hostOnly(role.Usage) {
			host.Steps += role.Usage.Steps
			host.DurationMS += role.Usage.DurationMS
		}
	}
	return host
}

func agentRow(key string, u, host store.Usage) (breakdownRow, bool) {
	if hostOnly(u) {
		return breakdownRow{}, false
	}
	hidden := u.Steps - u.CostUSD.Eligible
	if hidden <= 0 {
		return newBreakdownRow(key, u), true
	}
	u.Steps = u.CostUSD.Eligible
	separable := hidden == host.Steps && host.DurationMS <= u.DurationMS
	if separable {
		u.DurationMS -= host.DurationMS
		u.AvgDurationMS = u.DurationMS / int64(u.Steps)
	}
	r := newBreakdownRow(key, u)
	r.AvgUnknown = !separable
	return r, true
}

func usageKey(key string) (string, bool) {
	if key == "" {
		return unknownKey, true
	}
	return key, false
}

func modelKey(m store.ModelUsage) string {
	if m.Provider == "" && m.Model == "" {
		return ""
	}
	provider, _ := usageKey(m.Provider)
	model, _ := usageKey(m.Model)
	return provider + " / " + model
}

func newUsageTabs(agg store.Aggregates) []usageTab {
	byProvider, byModel, byRole := agg.ByProvider, agg.ByModel, agg.ByRole
	if w := agg.Last7Days; w != nil {
		byProvider, byModel, byRole = w.ByProvider, w.ByModel, w.ByRole
	}
	host := hostUsage(byRole)
	var providers, models, roles []breakdownRow
	for _, p := range byProvider {
		if row, ok := agentRow(p.Key, p.Usage, host); ok {
			providers = append(providers, row)
		}
	}
	for _, m := range byModel {
		if row, ok := agentRow(modelKey(m), m.Usage, host); ok {
			models = append(models, row)
		}
	}
	for _, r := range byRole {
		roles = append(roles, newBreakdownRow(r.Key, r.Usage))
	}
	tabs := []usageTab{
		{Key: usageProvider, Label: "Provider", Selected: true, Rows: providers},
		{Key: usageModel, Label: "Model", Rows: models},
		{Key: usageRole, Label: "Role", Rows: roles},
	}
	for i := range tabs {
		shareBars(tabs[i].Rows)
	}
	return tabs
}

func shareBars(rows []breakdownRow) {
	maxCost := 0.0
	for _, r := range rows {
		if r.cost != nil {
			maxCost = max(maxCost, *r.cost)
		}
	}
	for i := range rows {
		if rows[i].cost != nil {
			rows[i].CostShare = share(*rows[i].cost, maxCost)
		}
	}
}

func share(value, largest float64) int {
	if value <= 0 || largest <= 0 {
		return 0
	}
	return min(barShares, max(1, int(math.Ceil(value*barShares/largest))))
}
