package hub

import (
	"regexp"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/fleet"
	"dumb-factory/internal/store"
)

func sessionSpend(day time.Time, model string, input, output int64, cost *float64) store.SessionUsage {
	return store.SessionUsage{Day: store.SessionDay(day), Model: model, CostUSD: cost,
		SessionTokens: store.SessionTokens{InputTokens: &input, OutputTokens: &output}}
}

func sessionOf(provider, id, category, repository string, usage ...store.SessionUsage) store.SessionRecord {
	return store.SessionRecord{Version: store.SessionRecordVersion, Provider: provider, SessionID: id, Category: category,
		Tasks: []string{}, Repository: repository, RecordedAt: now, Usage: usage}
}

func sessionSection(t *testing.T, page string) string {
	t.Helper()
	return block(t, page, `<section id="sessions"`, "</section>")
}

func sessionRowOf(t *testing.T, page, table, key string) string {
	t.Helper()
	return tableRow(t, sessionSection(t, page), table, key)
}

func mixedSessions() fleet.SessionRecords {
	return fleet.SessionRecords{Records: []store.SessionRecord{
		sessionOf(store.SessionProviderClaude, "a", "coding", "o/r", sessionSpend(now, "claude-opus", 1000, 100, ptr(4.0))),
		sessionOf(store.SessionProviderCodex, "b", "coding", "o/r", sessionSpend(now, "gpt-codex", 2000, 200, nil)),
		sessionOf(store.SessionProviderClaude, "c", "planning", "", sessionSpend(now, "claude-opus", 500, 50, ptr(1.5))),
	}}
}

func TestSessionsWithoutListedFactories(t *testing.T) {
	s := newStatisticsServer(t, Schedule{})
	s.PublishSessions(mixedSessions())
	s.PublishStatistics(nil)
	page := statisticsPageOf(t, s, "")
	requireAll(t, "page", plainText(page), "No factory of this user has stored its state on this machine yet.", "All (0)")
	requireNone(t, "page", page, "data-counted", `data-table="repositories"`)
	requireAll(t, "summary", plainText(sessionSection(t, page)), "Sessions outside factories 3 sessions recorded")
	if got, want := sessionRowOf(t, page, "session-categories", "total"), "> All sessions Sessions 3 Input 3.5K Output 350 Reported cost $5.50 · known for 2 of 3 sessions"; got != want {
		t.Errorf("total = %q, want %q", got, want)
	}
}

func TestSessionsWithoutUsableFactoriesKeepRepositoryCounts(t *testing.T) {
	old := fleet.RepositoryStatistics{Name: "o/old", Excluded: fleet.StatisticsOutdated, RecordedUntil: now.Add(-48 * time.Hour)}
	plain := newStatisticsServer(t, Schedule{}, old)
	with := newStatisticsServer(t, Schedule{}, old)
	records := mixedSessions()
	records.Records = append(records.Records, sessionOf(store.SessionProviderClaude, "d", "review", "o/unlisted", sessionSpend(now, "claude-opus", 1, 1, ptr(1.0))))
	with.PublishSessions(records)
	before, after := statisticsPageOf(t, plain, ""), statisticsPageOf(t, with, "")
	for _, part := range []struct{ start, end string }{{`<select class="btn" id="repository"`, "</select>"}, {`<section id="repositories"`, "</section>"}} {
		if block(t, before, part.start, part.end) != block(t, after, part.start, part.end) {
			t.Errorf("sessions change %s", part.start)
		}
	}
	requireAll(t, "page", plainText(after), "No selected repository has usable statistics", "Repositories · 0 of 1 contribute", "All (1)")
	requireAll(t, "summary", plainText(sessionSection(t, after)), "4 sessions recorded")
	requireAll(t, "unlisted", plainText(statisticsPageOf(t, with, "?repository=o/unlisted")), "The address names a repository that this hub does not list.")
	requireNone(t, "unlisted", statisticsPageOf(t, with, "?repository=o/unlisted"), `<section id="sessions"`)
}

func TestSessionsLeaveFactoryFiguresAlone(t *testing.T) {
	plain, with := newStatisticsServer(t, Schedule{}, fullStatistics()...), newStatisticsServer(t, Schedule{}, fullStatistics()...)
	with.PublishSessions(mixedSessions())
	for _, query := range []string{"", "?days=30&repository=o/r"} {
		before, after := statisticsPageOf(t, plain, query), statisticsPageOf(t, with, query)
		for _, part := range []struct{ start, end string }{{`<section id="signals"`, "</section>"}, {`<section id="delivered"`, "</section>"}, {`<section id="repositories"`, "</section>"}, {`<section id="details"`, "</section>"}} {
			if block(t, before, part.start, part.end) != block(t, after, part.start, part.end) {
				t.Errorf("%s: sessions change %s", query, part.start)
			}
		}
		if strings.Index(after, `<section id="details"`) > strings.Index(after, `<section id="sessions"`) {
			t.Errorf("%s: sessions stand before the details", query)
		}
	}
	page := statisticsPageOf(t, with, "?repository=o/r")
	requireAll(t, "one repository", sessionRowOf(t, page, "session-categories", "total"), "Sessions 2 ")
	requireNone(t, "one repository", sessionSection(t, page), `data-row="planning"`)
	requireAll(t, "all", sessionRowOf(t, statisticsPageOf(t, with, ""), "session-categories", "planning"), "Planning Sessions 1 Input 500 Output 50 Reported cost $1.50")
}

func TestSessionsBeforeAndWithoutRecords(t *testing.T) {
	s := newStatisticsServer(t, Schedule{}, fullStatistics()...)
	requireAll(t, "unread", plainText(sessionSection(t, statisticsPageOf(t, s, ""))), "not read yet", "The hub has not read the session records yet.")
	s.PublishSessions(fleet.SessionRecords{})
	section := sessionSection(t, statisticsPageOf(t, s, ""))
	requireAll(t, "empty", plainText(section), "0 sessions recorded", "No session is recorded in this period.", "Only recorded sessions count.")
	requireNone(t, "empty", section, "$", "data-table=", "left out")
	old := fleet.SessionRecords{Records: []store.SessionRecord{sessionOf(store.SessionProviderClaude, "a", "coding", "o/r", sessionSpend(now.AddDate(0, 0, -20), "m", 1, 1, ptr(0.0)))}}
	s.PublishSessions(old)
	requireAll(t, "outside the period", plainText(sessionSection(t, statisticsPageOf(t, s, ""))), "No session is recorded in this period.")
	requireAll(t, "30 days", sessionRowOf(t, statisticsPageOf(t, s, "?days=30"), "session-categories", "coding"), "Reported cost $0.00")
}

func TestSessionsCountOmittedRecords(t *testing.T) {
	s := newStatisticsServer(t, Schedule{}, fullStatistics()...)
	records := mixedSessions()
	records.Records = append(records.Records, sessionOf(store.SessionProviderCodex, "d", "review", "o/r", sessionSpend(now, "gpt-codex", 1, 1, nil)))
	records.Omitted = 1
	s.PublishSessions(records)
	requireAll(t, "one", plainText(sessionSection(t, statisticsPageOf(t, s, ""))), "4 sessions recorded", "1 session record cannot be read and is left out.")
	records.Records, records.Omitted = nil, 2
	s.PublishSessions(records)
	requireAll(t, "two", plainText(sessionSection(t, statisticsPageOf(t, s, ""))), "2 session records cannot be read and are left out.", "No session is recorded in this period.")
}

func TestSessionCostCoverageAndMarks(t *testing.T) {
	partial := sessionOf(store.SessionProviderClaude, "p", "review", "o/r", sessionSpend(now, "claude-opus", 100, 10, ptr(2.349)))
	partial.Partial = true
	approximate := sessionOf(store.SessionProviderClaude, "q", "operations", "o/r", sessionSpend(now, "claude-sonnet", 100, 10, ptr(1.0)))
	approximate.ApproximateDays = true
	gap := partial
	gap.SessionID, gap.Category, gap.ApproximateDays = "s", "operations", false
	records := mixedSessions()
	records.Records = append(records.Records, partial, approximate, gap)
	s := newStatisticsServer(t, Schedule{}, fullStatistics()...)
	s.PublishSessions(records)
	page := statisticsPageOf(t, s, "")
	for key, want := range map[string]string{
		"coding":     "> Coding Sessions 2 Input 3K Output 300 Reported cost $4.00 · known for 1 of 2 sessions",
		"review":     "> Review lower bound · usage is missing from a record Sessions 1 Input ≥ 100 Output ≥ 10 Reported cost ≥ $2.34",
		"operations": "> Operations approximate · usage can belong to an earlier day and can be missing Sessions 2 Input about 200 Output about 20 Reported cost about $3.35",
	} {
		if got := sessionRowOf(t, page, "session-categories", key); got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
	if got, want := sessionRowOf(t, page, "session-models", "claude/claude-sonnet"), "> Claude Code · claude-sonnet approximate · usage can belong to an earlier day Sessions 1 Input about 100 Output about 10 Reported cost about $1.00"; got != want {
		t.Errorf("sonnet = %q, want %q", got, want)
	}
	if got, want := sessionRowOf(t, page, "session-models", "codex/gpt-codex"), "> Codex · gpt-codex Sessions 1 Input 2K Output 200 Reported cost unknown · known for 0 of 1 session"; got != want {
		t.Errorf("codex = %q, want %q", got, want)
	}
	requireNone(t, "operations", sessionRowOf(t, page, "session-categories", "operations"), "≥", "lower bound")
	requireAll(t, "total", sessionRowOf(t, page, "session-categories", "total"), "about", "and can be missing", "known for 5 of 6 sessions")
}

func TestSessionsRefreshTheStatisticsVersion(t *testing.T) {
	s := newStatisticsServer(t, Schedule{}, fullStatistics()...)
	unread := statisticsVersion(t, s, "")
	s.PublishSessions(mixedSessions())
	first := statisticsVersion(t, s, "")
	if first.Version == unread.Version {
		t.Error("read sessions keep the version")
	}
	s.PublishStatistics(fullStatistics())
	if again := statisticsVersion(t, s, ""); again != first {
		t.Errorf("new factory statistics drop the sessions: %+v, want %+v", again, first)
	}
	records := mixedSessions()
	records.Records = append(records.Records, sessionOf(store.SessionProviderCodex, "z", "other", "", sessionSpend(now, "gpt-codex", 1, 1, nil)))
	s.PublishSessions(records)
	if later := statisticsVersion(t, s, ""); later.Version == first.Version {
		t.Error("a new session keeps the version")
	}
	requireAll(t, "page", plainText(sessionSection(t, statisticsPageOf(t, s, ""))), "4 sessions recorded")
}

func TestSessionsEscapeStoredText(t *testing.T) {
	evil := `"><script>alert(1)</script><img src=x onerror=alert(2)>`
	records := fleet.SessionRecords{Records: []store.SessionRecord{sessionOf(evil, "a", evil, "", sessionSpend(now, evil, 1, 1, ptr(1.0)))}}
	s := newStatisticsServer(t, Schedule{}, fullStatistics()...)
	s.PublishSessions(records)
	page := statisticsPageOf(t, s, "")
	section := sessionSection(t, page)
	requireNone(t, "sessions", section, "<script", "<img")
	if strings.Count(section, "&lt;script&gt;") < 2 || strings.Count(page, "<script") != 2 {
		t.Errorf("escaped texts = %d, script elements = %d", strings.Count(section, "&lt;script&gt;"), strings.Count(page, "<script"))
	}
}

func TestSessionsFitANarrowScreen(t *testing.T) {
	long := strings.Repeat("m", 128)
	records := mixedSessions()
	records.Records = append(records.Records, sessionOf(store.SessionProviderCodex, "l", "other", "", sessionSpend(now, long, 1, 1, nil)))
	s := newStatisticsServer(t, Schedule{})
	s.PublishStatistics(nil)
	s.PublishSessions(records)
	page := statisticsPageOf(t, s, "")
	section := sessionSection(t, page)
	requireAll(t, "tables", section, `<table class="facts facts-4" role="table" aria-labelledby="session-categories-title"`, `aria-labelledby="session-models-title"`, strings.Repeat("m", maxLabelLength)+"…")
	requireNone(t, "long model", plainText(section), strings.Repeat("m", maxLabelLength+1))
	for _, id := range []string{"sessions-title", "session-categories-title", "session-models-title"} {
		if strings.Count(page, ` id="`+id+`"`) != 1 {
			t.Errorf("label %s does not name one element", id)
		}
	}
	cells := regexp.MustCompile(`<td role="cell"(?: class="is-absent")?>(<span class="fact-name">[^<]+</span>)?`).FindAllStringSubmatch(section, -1)
	if len(cells) != 4*7 {
		t.Fatalf("cells = %d, want %d", len(cells), 4*7)
	}
	for _, cell := range cells {
		if cell[1] == "" {
			t.Errorf("a cell has no label on a narrow screen: %s", cell[0])
		}
	}
	css, err := pageFiles.ReadFile("statistics.css")
	if err != nil {
		t.Fatal(err)
	}
	narrow := block(t, string(css), "@media (max-width:900px){", "\n}")
	requireAll(t, "narrow", narrow, ":is(#repositories,#sessions) .facts td{text-align:left}", ":is(#repositories,#sessions) .figure{justify-content:flex-start}", "grid-template-columns:repeat(2,minmax(0,1fr))")
	requireAll(t, "phone", block(t, string(css), "@media (max-width:700px){", "\n}"), ".band{padding:var(--s-4) 14px}")
}
