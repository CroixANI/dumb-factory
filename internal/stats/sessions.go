package stats

import (
	"cmp"
	"slices"
	"strconv"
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
	Tasks      []SessionRow
}

type SessionRow struct {
	Category, Provider, Model string
	Tasks                     []string
	Sessions                  int
	InputTokens, OutputTokens store.Metric[int64]
	CostUSD                   store.Metric[float64]
	Partial, ApproximateDays  bool
}

type sessionKey struct {
	category, provider, model, tasks string
}

type knownSum[T int64 | float64] struct {
	total    *T
	overflow bool
}

type sessionAmount[T int64 | float64] struct {
	sum      knownSum[T]
	complete bool
}

type rowAmount[T int64 | float64] struct {
	sum                knownSum[T]
	measured, eligible int
}

type sessionShare struct {
	input, output sessionAmount[int64]
	cost          sessionAmount[float64]
}

type sessionTotals struct {
	row           SessionRow
	input, output rowAmount[int64]
	cost          rowAmount[float64]
}

func CalculateSessions(records fleet.SessionRecords, q Query) SessionReport {
	start, end := periodBounds(q)
	report := SessionReport{Start: start, End: end, Omitted: records.Omitted}
	var total sessionTotals
	categories := make(map[sessionKey]*sessionTotals)
	models := make(map[sessionKey]*sessionTotals)
	tasks := make(map[sessionKey]*sessionTotals)
	for _, record := range records.Records {
		if q.Repository != "" && !strings.EqualFold(record.Repository, q.Repository) {
			continue
		}
		share, byModel := sessionShares(record, start, end)
		if share == nil {
			continue
		}
		total.add(record, *share)
		categoryKey := sessionKey{category: record.Category}
		sessionTotalsFor(categories, categoryKey).add(record, *share)
		for key, modelShare := range byModel {
			sessionTotalsFor(models, key).add(record, *modelShare)
		}
		labels := sessionTaskSet(record.Tasks)
		taskTotals := sessionTotalsFor(tasks, sessionKey{tasks: sessionTaskKey(labels)})
		taskTotals.row.Tasks = labels
		taskTotals.add(record, *share)
	}
	report.Total = total.result()
	report.Categories = sortedSessionRows(categories, func(a, b SessionRow) int {
		return cmp.Compare(slices.Index(store.SessionCategories(), a.Category), slices.Index(store.SessionCategories(), b.Category))
	})
	report.Models = sortedSessionRows(models, func(a, b SessionRow) int {
		if a.Provider != b.Provider {
			return cmp.Compare(a.Provider, b.Provider)
		}
		return cmp.Compare(a.Model, b.Model)
	})
	report.Tasks = sortedSessionRows(tasks, compareTaskRows)
	return report
}

func sessionTaskSet(tasks []string) []string {
	labels := append([]string{}, tasks...)
	slices.Sort(labels)
	return slices.Compact(labels)
}

func sessionTaskKey(labels []string) string {
	quoted := make([]string, len(labels))
	for i, label := range labels {
		quoted[i] = strconv.Quote(label)
	}
	return strings.Join(quoted, ",")
}

func compareTaskRows(a, b SessionRow) int {
	if order := cmp.Compare(taskRowGroup(a.Tasks), taskRowGroup(b.Tasks)); order != 0 {
		return order
	}
	return slices.Compare(a.Tasks, b.Tasks)
}

func taskRowGroup(labels []string) int {
	switch len(labels) {
	case 0:
		return 2
	case 1:
		return 0
	default:
		return 1
	}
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
	return &sessionShare{input: sessionAmount[int64]{complete: true}, output: sessionAmount[int64]{complete: true},
		cost: sessionAmount[float64]{complete: true}}
}

func (s *sessionShare) add(usage store.SessionUsage) {
	s.input.add(usage.InputTokens)
	s.output.add(usage.OutputTokens)
	s.cost.add(usage.CostUSD)
}

func (s *knownSum[T]) add(value T) {
	if s.overflow {
		return
	}
	sum := value
	if s.total != nil {
		sum += *s.total
	}
	if !valid(float64(sum)) {
		s.total, s.overflow = nil, true
		return
	}
	s.total = &sum
}

func (a *sessionAmount[T]) add(value *T) {
	if value == nil || !valid(float64(*value)) {
		a.complete = false
		return
	}
	a.sum.add(*value)
}

func (r *rowAmount[T]) add(a sessionAmount[T]) {
	r.eligible++
	if a.complete && !a.sum.overflow {
		r.measured++
	}
	switch {
	case a.sum.overflow:
		r.sum.total, r.sum.overflow = nil, true
	case a.sum.total != nil:
		r.sum.add(*a.sum.total)
	}
}

func (r rowAmount[T]) metric() store.Metric[T] {
	return store.Metric[T]{Total: r.sum.total, Measured: r.measured, Eligible: r.eligible}
}

func sessionTotalsFor(rows map[sessionKey]*sessionTotals, key sessionKey) *sessionTotals {
	totals := rows[key]
	if totals == nil {
		totals = &sessionTotals{row: SessionRow{Category: key.category, Provider: key.provider, Model: key.model}}
		rows[key] = totals
	}
	return totals
}

func (t *sessionTotals) add(record store.SessionRecord, share sessionShare) {
	t.row.Sessions++
	t.row.Partial = t.row.Partial || record.Partial
	t.row.ApproximateDays = t.row.ApproximateDays || record.ApproximateDays
	t.input.add(share.input)
	t.output.add(share.output)
	t.cost.add(share.cost)
}

func (t sessionTotals) result() SessionRow {
	row := t.row
	row.InputTokens, row.OutputTokens, row.CostUSD = t.input.metric(), t.output.metric(), t.cost.metric()
	return row
}

func sortedSessionRows(rows map[sessionKey]*sessionTotals, compare func(a, b SessionRow) int) []SessionRow {
	sorted := make([]SessionRow, 0, len(rows))
	for _, totals := range rows {
		sorted = append(sorted, totals.result())
	}
	slices.SortFunc(sorted, compare)
	return sorted
}
