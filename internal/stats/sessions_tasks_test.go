package stats

import (
	"reflect"
	"testing"

	"dumb-factory/internal/fleet"
	"dumb-factory/internal/store"
)

const (
	firstPR  = "https://github.com/example/project/pull/1"
	secondPR = "https://github.com/example/project/pull/2"
)

func labeled(record store.SessionRecord, tasks ...string) store.SessionRecord {
	record.Tasks = tasks
	return record
}

func taskLabels(rows []SessionRow) [][]string {
	labels := make([][]string, len(rows))
	for i, row := range rows {
		labels[i] = row.Tasks
	}
	return labels
}

func requireTaskRows(t *testing.T, report SessionReport, want ...[]string) {
	t.Helper()
	if len(want) == 0 {
		if report.Tasks == nil || len(report.Tasks) != 0 || report.Total.Sessions != 0 {
			t.Fatalf("task rows = %+v, total %+v, want none", report.Tasks, report.Total)
		}
		return
	}
	if got := taskLabels(report.Tasks); !reflect.DeepEqual(got, want) {
		t.Fatalf("task rows = %q, want %q", got, want)
	}
	requireTaskRowsSumToTotal(t, report)
}

func requireTaskRowsSumToTotal(t *testing.T, report SessionReport) {
	t.Helper()
	var sessionCount, measured, eligible int
	var input, output int64
	var cost float64
	var partial, approximate bool
	for _, row := range report.Tasks {
		if row.Category != "" || row.Provider != "" || row.Model != "" || row.Tasks == nil {
			t.Fatalf("task row %+v", row)
		}
		sessionCount += row.Sessions
		input += *row.InputTokens.Total
		output += *row.OutputTokens.Total
		if row.CostUSD.Known() {
			cost += *row.CostUSD.Total
		}
		measured += row.CostUSD.Measured
		eligible += row.CostUSD.Eligible
		partial = partial || row.Partial
		approximate = approximate || row.ApproximateDays
	}
	total := report.Total
	if sessionCount != total.Sessions || input != *total.InputTokens.Total || output != *total.OutputTokens.Total ||
		measured != total.CostUSD.Measured || eligible != total.CostUSD.Eligible ||
		partial != total.Partial || approximate != total.ApproximateDays {
		t.Fatalf("task rows %+v do not add up to total %+v", report.Tasks, total)
	}
	if total.CostUSD.Known() {
		check(t, total.CostUSD.Total, cost)
	}
}

func TestSessionTasksOnePullRequestAcrossProviders(t *testing.T) {
	records := sessions(
		labeled(session(store.SessionProviderClaude, "orchestrator", "operations", "owner/a", sessionUsage(now, "m", 20, 2, ptr(2.0))), firstPR),
		labeled(session(store.SessionProviderCodex, "author", "coding", "owner/a", sessionUsage(now, "x", 50, 5, ptr(5.0))), firstPR),
		labeled(session(store.SessionProviderClaude, "reviewer", "review", "owner/a", sessionUsage(now, "m", 10, 1, ptr(1.0))), firstPR),
	)
	report := CalculateSessions(records, Query{Now: now})
	requireTaskRows(t, report, []string{firstPR})
	sessionRow(t, report.Tasks[0], 3, 80, 8, ptr(8.0), 3)
}

func TestSessionTasksKeepSharedUsageUndivided(t *testing.T) {
	records := sessions(
		labeled(session(store.SessionProviderClaude, "orchestrator", "operations", "", sessionUsage(now, "m", 40, 4, ptr(4.0))), secondPR, firstPR),
		labeled(session(store.SessionProviderCodex, "first", "coding", "", sessionUsage(now, "x", 50, 5, ptr(5.0))), firstPR),
		labeled(session(store.SessionProviderClaude, "second", "coding", "", sessionUsage(now, "m", 30, 3, ptr(3.0))), secondPR),
	)
	report := CalculateSessions(records, Query{Now: now})
	requireTaskRows(t, report, []string{firstPR}, []string{secondPR}, []string{firstPR, secondPR})
	sessionRow(t, report.Tasks[0], 1, 50, 5, ptr(5.0), 1)
	sessionRow(t, report.Tasks[1], 1, 30, 3, ptr(3.0), 1)
	sessionRow(t, report.Tasks[2], 1, 40, 4, ptr(4.0), 1)
}

func TestSessionTasksGroupExactLabelSets(t *testing.T) {
	first := labeled(session(store.SessionProviderClaude, "a", "operations", "", sessionUsage(now, "m", 1, 1, ptr(1.0))), "b", "a")
	second := labeled(session(store.SessionProviderCodex, "b", "operations", "", sessionUsage(now, "x", 2, 2, ptr(2.0))), "a", "b")
	repeated := labeled(session(store.SessionProviderClaude, "c", "coding", "", sessionUsage(now, "m", 4, 4, ptr(4.0))), "a", "a")
	comma := labeled(session(store.SessionProviderClaude, "d", "coding", "", sessionUsage(now, "m", 8, 8, ptr(8.0))), "a,b")
	quoted := labeled(session(store.SessionProviderClaude, "e", "coding", "", sessionUsage(now, "m", 16, 16, ptr(16.0))), `"a","b"`)
	report := CalculateSessions(sessions(first, second, repeated, comma, quoted), Query{Now: now})
	requireTaskRows(t, report, []string{`"a","b"`}, []string{"a"}, []string{"a,b"}, []string{"a", "b"})
	sessionRow(t, report.Tasks[1], 1, 4, 4, ptr(4.0), 1)
	sessionRow(t, report.Tasks[3], 2, 3, 3, ptr(3.0), 2)
	if !reflect.DeepEqual(first.Tasks, []string{"b", "a"}) || !reflect.DeepEqual(repeated.Tasks, []string{"a", "a"}) {
		t.Fatalf("records changed: %q %q", first.Tasks, repeated.Tasks)
	}
}

func TestSessionTasksWithoutLabels(t *testing.T) {
	empty := session(store.SessionProviderClaude, "a", "coding", "", sessionUsage(now, "m", 1, 1, ptr(1.0)))
	missing := labeled(session(store.SessionProviderCodex, "b", "review", "", sessionUsage(now, "x", 2, 2, nil)))
	missing.Tasks = nil
	task := labeled(session(store.SessionProviderClaude, "c", "coding", "", sessionUsage(now, "m", 4, 4, ptr(4.0))), firstPR)
	report := CalculateSessions(sessions(empty, missing, task), Query{Now: now})
	requireTaskRows(t, report, []string{firstPR}, []string{})
	sessionRow(t, report.Tasks[1], 2, 3, 3, ptr(1.0), 1)

	nothing := CalculateSessions(fleet.SessionRecords{}, Query{Now: now})
	if nothing.Tasks == nil || len(nothing.Tasks) != 0 {
		t.Fatalf("nothing recorded = %+v", nothing.Tasks)
	}
}

func TestSessionTasksFollowPeriodAndRepository(t *testing.T) {
	old := now.AddDate(0, 0, -10)
	spanning := labeled(session(store.SessionProviderCodex, "a", "coding", "owner/a",
		sessionUsage(old, "x", 100, 100, ptr(100.0)), sessionUsage(now, "x", 3, 3, ptr(3.0))), firstPR)
	outside := labeled(session(store.SessionProviderClaude, "b", "coding", "owner/a", sessionUsage(old, "m", 7, 7, ptr(7.0))), secondPR)
	elsewhere := labeled(session(store.SessionProviderClaude, "c", "review", "owner/b", sessionUsage(now, "m", 5, 5, ptr(5.0))), firstPR)
	unknown := labeled(session(store.SessionProviderClaude, "d", "review", "", sessionUsage(now, "m", 9, 9, ptr(9.0))), firstPR, secondPR)
	records := sessions(spanning, outside, elsewhere, unknown)

	week := CalculateSessions(records, Query{Now: now})
	requireTaskRows(t, week, []string{firstPR}, []string{firstPR, secondPR})
	sessionRow(t, week.Tasks[0], 2, 8, 8, ptr(8.0), 2)

	month := CalculateSessions(records, Query{Days: 30, Now: now})
	requireTaskRows(t, month, []string{firstPR}, []string{secondPR}, []string{firstPR, secondPR})
	sessionRow(t, month.Tasks[0], 2, 108, 108, ptr(108.0), 2)

	repository := CalculateSessions(records, Query{Now: now, Repository: "Owner/A"})
	requireTaskRows(t, repository, []string{firstPR})
	sessionRow(t, repository.Tasks[0], 1, 3, 3, ptr(3.0), 1)

	none := CalculateSessions(records, Query{Now: now, Repository: "owner/none"})
	requireTaskRows(t, none)
}

func TestSessionTasksWithIncompleteCosts(t *testing.T) {
	known := labeled(session(store.SessionProviderClaude, "a", "coding", "", sessionUsage(now, "m", 10, 5, ptr(4.0))), firstPR)
	unknown := labeled(session(store.SessionProviderCodex, "b", "review", "", sessionUsage(now, "x", 20, 5, nil)), firstPR)
	mixed := labeled(session(store.SessionProviderClaude, "c", "operations", "",
		sessionUsage(now, "m", 1, 1, ptr(3.0)), sessionUsage(now, "n", 1, 1, nil)), firstPR, secondPR)
	mixed.Partial = true
	approximate := labeled(session(store.SessionProviderCodex, "d", "coding", "", sessionUsage(now, "x", 2, 2, nil)))
	approximate.ApproximateDays = true
	report := CalculateSessions(sessions(known, unknown, mixed, approximate), Query{Now: now})
	requireTaskRows(t, report, []string{firstPR}, []string{firstPR, secondPR}, []string{})
	single, shared, none := report.Tasks[0], report.Tasks[1], report.Tasks[2]
	sessionRow(t, single, 2, 30, 10, ptr(4.0), 1)
	sessionRow(t, shared, 1, 2, 2, ptr(3.0), 0)
	sessionRow(t, none, 1, 2, 2, nil, 0)
	if single.Partial || single.ApproximateDays || !shared.Partial || shared.ApproximateDays || none.Partial || !none.ApproximateDays {
		t.Fatalf("task rows = %+v", report.Tasks)
	}
}
