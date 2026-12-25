package dashboard

import (
	"math"

	"dumb-factory/internal/store"
)

const (
	usageProvider = "provider"
	usageModel    = "model"
	usageRole     = "role"
	unknownKey    = "(unknown)"
	barShares     = 20
)

type usageTab struct {
	Key      string
	Label    string
	Selected bool
	Rows     []usageView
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

func keyRows(in []store.KeyUsage) []usageView {
	rows := make([]usageView, 0, len(in))
	for _, k := range in {
		rows = append(rows, newUsage(k.Key, k.Usage))
	}
	return rows
}

func newUsageTabs(agg store.Aggregates) []usageTab {
	models := make([]usageView, 0, len(agg.ByModel))
	for _, m := range agg.ByModel {
		models = append(models, newUsage(modelKey(m), m.Usage))
	}
	tabs := []usageTab{
		{Key: usageProvider, Label: "Provider", Selected: true, Rows: keyRows(agg.ByProvider)},
		{Key: usageModel, Label: "Provider / model", Rows: models},
		{Key: usageRole, Label: "Role", Rows: keyRows(agg.ByRole)},
	}
	for i := range tabs {
		shareBars(tabs[i].Rows)
	}
	return tabs
}

func shareBars(rows []usageView) {
	maxSteps, maxCost := 0, 0.0
	for _, r := range rows {
		maxSteps = max(maxSteps, r.Steps)
		if r.cost != nil {
			maxCost = max(maxCost, *r.cost)
		}
	}
	for i := range rows {
		rows[i].StepsShare = share(float64(rows[i].Steps), float64(maxSteps))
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
