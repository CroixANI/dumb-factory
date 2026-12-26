package dashboard

import (
	"math"
	"time"

	"dumb-factory/internal/store"
)

const (
	usageProvider = "provider"
	usageModel    = "model"
	usageRole     = "role"
	unknownKey    = "(unknown)"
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
	byProvider, byModel, byRole := agg.ByProvider, agg.ByModel, agg.ByRole
	if w := agg.Last7Days; w != nil {
		byProvider, byModel, byRole = w.ByProvider, w.ByModel, w.ByRole
	}
	models := make([]usageView, 0, len(byModel))
	for _, m := range byModel {
		models = append(models, newUsage(modelKey(m), m.Usage))
	}
	tabs := []usageTab{
		{Key: usageProvider, Label: "Provider", Selected: true, Rows: keyRows(byProvider)},
		{Key: usageModel, Label: "Provider / model", Rows: models},
		{Key: usageRole, Label: "Role", Rows: keyRows(byRole)},
	}
	for i := range tabs {
		shareBars(tabs[i].Rows)
	}
	return tabs
}

func shareBars(rows []usageView) {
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
