package stats

import (
	"math"
	"reflect"
	"testing"
	"time"

	"dumb-factory/internal/fleet"
	"dumb-factory/internal/store"
)

func sessionUsage(day time.Time, model string, input, output int64, cost *float64) store.SessionUsage {
	return store.SessionUsage{Day: store.SessionDay(day), Model: model, CostUSD: cost,
		SessionTokens: store.SessionTokens{InputTokens: &input, OutputTokens: &output}}
}

func session(provider, id, category, repository string, usage ...store.SessionUsage) store.SessionRecord {
	return store.SessionRecord{Version: store.SessionRecordVersion, Provider: provider, SessionID: id, Category: category,
		Tasks: []string{}, Repository: repository, RecordedAt: now, Usage: usage}
}

func sessions(records ...store.SessionRecord) fleet.SessionRecords {
	return fleet.SessionRecords{Records: records}
}

func sessionRow(t *testing.T, row SessionRow, count int, input, output int64, cost *float64, known int) {
	t.Helper()
	if row.Sessions != count || row.InputTokens.Total == nil || *row.InputTokens.Total != input ||
		row.OutputTokens.Total == nil || *row.OutputTokens.Total != output {
		t.Fatalf("row %+v, want %d sessions with %d and %d tokens", row, count, input, output)
	}
	if row.CostUSD.Measured != known || row.CostUSD.Eligible != count {
		t.Fatalf("cost known for %d of %d sessions, want %d of %d", row.CostUSD.Measured, row.CostUSD.Eligible, known, count)
	}
	if cost == nil {
		if row.CostUSD.Known() {
			t.Fatalf("cost %v, want unknown", *row.CostUSD.Total)
		}
		return
	}
	check(t, row.CostUSD.Total, *cost)
}

func TestSessionPeriods(t *testing.T) {
	for _, days := range []int{7, 30} {
		end := now.Truncate(24*time.Hour).AddDate(0, 0, 1)
		start := end.AddDate(0, 0, -days)
		record := session(store.SessionProviderClaude, "a", "coding", "owner/a",
			sessionUsage(start.AddDate(0, 0, -1), "m", 1000, 1000, ptr(100.0)),
			sessionUsage(start, "m", 10, 1, ptr(1.0)),
			sessionUsage(now, "m", 20, 2, ptr(2.0)),
			sessionUsage(end, "m", 1000, 1000, ptr(100.0)))
		before := session(store.SessionProviderCodex, "b", "review", "owner/a", sessionUsage(start.Add(-time.Second), "m", 5, 5, nil))
		report := CalculateSessions(sessions(record, before), Query{Days: days, Now: now})
		if report.Start != start || report.End != end || len(report.Categories) != 1 || report.Categories[0].Category != "coding" {
			t.Fatalf("%d days: %+v", days, report)
		}
		sessionRow(t, report.Total, 1, 30, 3, ptr(3.0), 1)
	}
}

func TestSessionRepositories(t *testing.T) {
	records := sessions(
		session(store.SessionProviderClaude, "a", "coding", "owner/a", sessionUsage(now, "m", 1, 1, ptr(1.0))),
		session(store.SessionProviderClaude, "b", "coding", "Owner/A", sessionUsage(now, "m", 2, 2, ptr(2.0))),
		session(store.SessionProviderClaude, "c", "coding", "owner/b", sessionUsage(now, "m", 4, 4, ptr(4.0))),
		session(store.SessionProviderClaude, "d", "coding", "", sessionUsage(now, "m", 8, 8, ptr(8.0))),
	)
	records.Omitted = 2
	for _, tc := range []struct {
		repository string
		count      int
		tokens     int64
	}{{"", 4, 15}, {"owner/a", 2, 3}, {"owner/b", 1, 4}} {
		report := CalculateSessions(records, Query{Now: now, Repository: tc.repository})
		sessionRow(t, report.Total, tc.count, tc.tokens, tc.tokens, ptr(float64(tc.tokens)), tc.count)
		if report.Omitted != 2 {
			t.Fatalf("%q: omitted %d, want 2", tc.repository, report.Omitted)
		}
	}
	empty := CalculateSessions(records, Query{Now: now, Repository: "owner/none"})
	if empty.Total.Sessions != 0 || empty.Total.CostUSD.Known() || len(empty.Categories) != 0 || len(empty.Models) != 0 {
		t.Fatalf("missing repository: %+v", empty)
	}
}

func TestSessionModelsOverTwoDays(t *testing.T) {
	first, second := now.AddDate(0, 0, -7), now
	record := session(store.SessionProviderCodex, "a", "planning", "owner/a",
		sessionUsage(first, "x", 100, 100, ptr(10.0)),
		sessionUsage(first, "y", 100, 100, ptr(10.0)),
		sessionUsage(second, "x", 3, 1, ptr(0.5)),
		sessionUsage(second, "z", 5, 2, ptr(0.25)))
	other := session(store.SessionProviderClaude, "b", "planning", "owner/a", sessionUsage(second, "x", 7, 3, ptr(1.0)))
	report := CalculateSessions(sessions(record, other), Query{Now: now})
	if len(report.Categories) != 1 {
		t.Fatalf("categories = %+v", report.Categories)
	}
	sessionRow(t, report.Categories[0], 2, 15, 6, ptr(1.75), 2)
	want := []struct {
		provider, model string
		input, output   int64
		cost            float64
	}{{store.SessionProviderClaude, "x", 7, 3, 1}, {store.SessionProviderCodex, "x", 3, 1, 0.5}, {store.SessionProviderCodex, "z", 5, 2, 0.25}}
	if len(report.Models) != len(want) {
		t.Fatalf("models = %+v", report.Models)
	}
	for i, w := range want {
		row := report.Models[i]
		if row.Provider != w.provider || row.Model != w.model || row.Category != "" {
			t.Fatalf("model %d = %+v, want %s %s", i, row, w.provider, w.model)
		}
		sessionRow(t, row, 1, w.input, w.output, &w.cost, 1)
	}
}

func TestSessionCostCoverage(t *testing.T) {
	zero := session(store.SessionProviderClaude, "zero", "review", "", sessionUsage(now, "m", 0, 0, ptr(0.0)))
	report := CalculateSessions(sessions(zero), Query{Now: now})
	sessionRow(t, report.Total, 1, 0, 0, ptr(0.0), 1)

	known := session(store.SessionProviderClaude, "a", "coding", "", sessionUsage(now, "m", 10, 5, ptr(4.0)))
	unknown := session(store.SessionProviderCodex, "b", "coding", "", sessionUsage(now, "m", 20, 5, nil))
	mixed := session(store.SessionProviderClaude, "c", "operations", "",
		sessionUsage(now.AddDate(0, 0, -1), "m", 1, 1, ptr(3.0)), sessionUsage(now, "m", 1, 1, nil),
		sessionUsage(now, "p", 1, 1, ptr(0.5)))
	costOnly := store.SessionUsage{Day: store.SessionDay(now), Model: "n", CostUSD: ptr(2.0)}
	tokensUnknown := session(store.SessionProviderClaude, "d", "other", "", costOnly)
	report = CalculateSessions(sessions(known, unknown, mixed, tokensUnknown), Query{Now: now})
	coding, operations, other := report.Categories[0], report.Categories[1], report.Categories[2]
	sessionRow(t, coding, 2, 30, 10, ptr(4.0), 1)
	sessionRow(t, operations, 1, 3, 3, ptr(3.5), 0)
	if coding.Category != "coding" || operations.Category != "operations" || other.Category != "other" {
		t.Fatalf("categories = %+v", report.Categories)
	}
	if other.InputTokens.Known() || other.InputTokens.Eligible != 1 || other.CostUSD.Measured != 1 {
		t.Fatalf("cost-only session = %+v", other)
	}
	check(t, other.CostUSD.Total, 2)
	sessionRow(t, report.Total, 4, 33, 13, ptr(9.5), 2)
	if report.Total.InputTokens.Measured != 3 || report.Total.InputTokens.Eligible != 4 {
		t.Fatalf("total = %+v", report.Total)
	}

	if len(report.Models) != 4 {
		t.Fatalf("models = %+v", report.Models)
	}
	claudeM, claudeN, claudeP, codexM := report.Models[0], report.Models[1], report.Models[2], report.Models[3]
	if claudeM.Model != "m" || claudeN.Model != "n" || claudeP.Model != "p" ||
		codexM.Provider != store.SessionProviderCodex {
		t.Fatalf("models = %+v", report.Models)
	}
	sessionRow(t, claudeM, 2, 12, 7, ptr(7.0), 1)
	sessionRow(t, claudeP, 1, 1, 1, ptr(0.5), 1)
	sessionRow(t, codexM, 1, 20, 5, nil, 0)
	check(t, claudeN.CostUSD.Total, 2)

	nothing := CalculateSessions(fleet.SessionRecords{}, Query{Now: now})
	if nothing.Total.Sessions != 0 || nothing.Total.CostUSD.Known() || nothing.Categories == nil || len(nothing.Categories) != 0 {
		t.Fatalf("nothing recorded = %+v", nothing)
	}
}

func TestSessionCostOverflow(t *testing.T) {
	huge := math.MaxFloat64
	first := session(store.SessionProviderClaude, "a", "coding", "", sessionUsage(now, "m", 1, 1, &huge))
	second := session(store.SessionProviderClaude, "b", "coding", "", sessionUsage(now, "m", 1, 1, &huge))
	rows := CalculateSessions(sessions(first, second), Query{Now: now})
	sessionRow(t, rows.Total, 2, 2, 2, nil, 2)

	overflowing := session(store.SessionProviderClaude, "c", "coding", "",
		sessionUsage(now, "m", 1, 1, &huge), sessionUsage(now, "n", 1, 1, &huge))
	small := session(store.SessionProviderClaude, "d", "coding", "", sessionUsage(now, "m", 1, 1, ptr(1.0)))
	rows = CalculateSessions(sessions(overflowing, small), Query{Now: now})
	sessionRow(t, rows.Total, 2, 3, 3, nil, 1)
}

func TestSessionCoverageMarks(t *testing.T) {
	partial := session(store.SessionProviderClaude, "a", "coding", "", sessionUsage(now, "x", 1, 1, ptr(1.0)))
	partial.Partial = true
	approximate := session(store.SessionProviderCodex, "b", "coding", "", sessionUsage(now, "y", 1, 1, nil))
	approximate.ApproximateDays = true
	exact := session(store.SessionProviderCodex, "c", "review", "", sessionUsage(now, "y", 1, 1, nil))
	outside := session(store.SessionProviderClaude, "d", "review", "", sessionUsage(now.AddDate(0, 0, -10), "y", 1, 1, nil))
	outside.Partial, outside.ApproximateDays = true, true
	report := CalculateSessions(sessions(partial, approximate, exact, outside), Query{Now: now})
	coding, review := report.Categories[0], report.Categories[1]
	if !coding.Partial || !coding.ApproximateDays || review.Partial || review.ApproximateDays || review.Sessions != 1 {
		t.Fatalf("categories = %+v", report.Categories)
	}
	if !report.Total.Partial || !report.Total.ApproximateDays {
		t.Fatalf("total = %+v", report.Total)
	}
	claudeX, codexY := report.Models[0], report.Models[1]
	if !claudeX.Partial || claudeX.ApproximateDays || codexY.Partial || !codexY.ApproximateDays || codexY.Sessions != 2 {
		t.Fatalf("models = %+v", report.Models)
	}
}

func TestSessionsLeaveFactoryFiguresUnchanged(t *testing.T) {
	r := repo("owner/a", merged(now, 10))
	r.Limits = []store.ProviderLimits{reading("g", 0, 75)}
	r.Daily.Days = []store.DailyRecord{{Day: store.SessionDay(now), AgentUsage: []store.DailyAgentUsage{work("claude", "m", "code", 10)}}}
	repositories := []fleet.RepositoryStatistics{r}
	query := Query{Now: now}
	before := Calculate(repositories, query)
	records := sessions(
		session(store.SessionProviderClaude, "a", "coding", "owner/a", sessionUsage(now, "m", 11, 4, ptr(4.0))),
		session(store.SessionProviderCodex, "b", "coding", "owner/none", sessionUsage(now, "m", 1, 1, nil)),
	)
	got := CalculateSessions(records, query)
	check(t, got.Total.CostUSD.Total, 4)
	after := Calculate(repositories, query)
	if !reflect.DeepEqual(before, after) {
		t.Fatal("factory report changed")
	}
	check(t, after.Current.Work[0].CostUSD.Total, 10)
	if len(after.Repositories) != 1 || after.Total != 1 {
		t.Fatalf("repositories = %+v", after.Repositories)
	}
	signalKinds(t, after, WeeklyPace)

	alone := CalculateSessions(records, Query{Now: now, Repository: "owner/none"})
	empty := Calculate(nil, query)
	if alone.Total.Sessions != 1 || len(empty.Repositories) != 0 || empty.Total != 0 {
		t.Fatalf("no factory: sessions %+v, report %+v", alone.Total, empty.Coverage)
	}
}
