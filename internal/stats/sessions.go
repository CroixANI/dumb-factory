package stats

import (
	"cmp"
	"slices"
	"strings"
	"time"

	"dumb-factory/internal/fleet"
	"dumb-factory/internal/store"
)

type SessionReport struct {
	Start, End time.Time
	Omitted    int
	Total      SessionRow
	Categories []SessionRow
	Models     []SessionRow
}

type SessionRow struct {
	Category, Provider, Model string
	Sessions                  int
	InputTokens, OutputTokens store.Metric[int64]
	CostUSD                   store.Metric[float64]
	Partial, ApproximateDays  bool
}

type sessionKey struct {
	category, provider, model string
}

type sessionShare struct {
	input, output *int64
	cost          *float64
}

func CalculateSessions(records fleet.SessionRecords, q Query) SessionReport {
	start, end := periodBounds(q)
	report := SessionReport{Start: start, End: end, Omitted: records.Omitted}
	categories := make(map[sessionKey]*SessionRow)
	models := make(map[sessionKey]*SessionRow)
	for _, record := range records.Records {
		if q.Repository != "" && !strings.EqualFold(record.Repository, q.Repository) {
			continue
		}
		total, byModel := sessionShares(record, start, end)
		if total == nil {
			continue
		}
		report.Total.add(record, *total)
		categoryKey := sessionKey{category: record.Category}
		sessionRowFor(categories, categoryKey).add(record, *total)
		for key, share := range byModel {
			sessionRowFor(models, key).add(record, *share)
		}
	}
	report.Categories = sortedSessionRows(categories, func(a, b SessionRow) int {
		return cmp.Compare(slices.Index(store.SessionCategories(), a.Category), slices.Index(store.SessionCategories(), b.Category))
	})
	report.Models = sortedSessionRows(models, func(a, b SessionRow) int {
		if a.Provider != b.Provider {
			return cmp.Compare(a.Provider, b.Provider)
		}
		return cmp.Compare(a.Model, b.Model)
	})
	return report
}

func periodBounds(q Query) (time.Time, time.Time) {
	days := q.Days
	if days != 30 {
		days = 7
	}
	end := q.Now.UTC().Truncate(24*time.Hour).AddDate(0, 0, 1)
	return end.AddDate(0, 0, -days), end
}

func sessionShares(record store.SessionRecord, start, end time.Time) (*sessionShare, map[sessionKey]*sessionShare) {
	var total *sessionShare
	byModel := make(map[sessionKey]*sessionShare)
	for _, usage := range record.Usage {
		day, err := time.Parse(store.DayLayout, usage.Day)
		if err != nil || !within(day, start, end) {
			continue
		}
		if total == nil {
			total = newSessionShare()
		}
		total.add(usage)
		key := sessionKey{provider: record.Provider, model: usage.Model}
		if byModel[key] == nil {
			byModel[key] = newSessionShare()
		}
		byModel[key].add(usage)
	}
	return total, byModel
}

func newSessionShare() *sessionShare {
	return &sessionShare{input: ptr(int64(0)), output: ptr(int64(0)), cost: ptr(0.0)}
}

func (s *sessionShare) add(usage store.SessionUsage) {
	s.input = addKnown(s.input, usage.InputTokens)
	s.output = addKnown(s.output, usage.OutputTokens)
	s.cost = addKnown(s.cost, usage.CostUSD)
}

func addKnown[T int64 | float64](sum, value *T) *T {
	if sum == nil || value == nil || !valid(float64(*sum+*value)) {
		return nil
	}
	return ptr(*sum + *value)
}

func sessionRowFor(rows map[sessionKey]*SessionRow, key sessionKey) *SessionRow {
	row := rows[key]
	if row == nil {
		row = &SessionRow{Category: key.category, Provider: key.provider, Model: key.model}
		rows[key] = row
	}
	return row
}

func (r *SessionRow) add(record store.SessionRecord, share sessionShare) {
	r.Sessions++
	r.Partial = r.Partial || record.Partial
	r.ApproximateDays = r.ApproximateDays || record.ApproximateDays
	addMetric(&r.InputTokens, share.input, 1, 1)
	addMetric(&r.OutputTokens, share.output, 1, 1)
	addMetric(&r.CostUSD, share.cost, 1, 1)
}

func sortedSessionRows(rows map[sessionKey]*SessionRow, compare func(a, b SessionRow) int) []SessionRow {
	sorted := make([]SessionRow, 0, len(rows))
	for _, row := range rows {
		sorted = append(sorted, *row)
	}
	slices.SortFunc(sorted, compare)
	return sorted
}
