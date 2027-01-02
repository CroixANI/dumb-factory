package hub

import (
	"strings"
	"testing"

	"dumb-factory/internal/fleet"
	"dumb-factory/internal/store"
)

const (
	firstPullRequest  = "https://github.com/o/r/pull/7"
	secondPullRequest = "https://github.com/o/r/pull/9"
)

func labeledSession(provider, id, category string, tasks []string, usage ...store.SessionUsage) store.SessionRecord {
	record := sessionOf(provider, id, category, "o/r", usage...)
	record.Tasks = tasks
	return record
}

func twoPullRequestSessions() fleet.SessionRecords {
	return fleet.SessionRecords{Records: []store.SessionRecord{
		labeledSession(store.SessionProviderClaude, "orchestrator", "orchestration", []string{firstPullRequest, secondPullRequest}, sessionSpend(now, "claude-opus", 400, 40, ptr(4.0))),
		labeledSession(store.SessionProviderCodex, "author-7", "coding", []string{firstPullRequest}, sessionSpend(now, "gpt-codex", 500, 50, ptr(5.0))),
		labeledSession(store.SessionProviderClaude, "author-9", "coding", []string{secondPullRequest}, sessionSpend(now, "claude-opus", 300, 30, ptr(3.0))),
		labeledSession(store.SessionProviderClaude, "planning", "planning", []string{}, sessionSpend(now, "claude-opus", 100, 10, ptr(1.0))),
	}}
}

func TestSessionTaskRowsKeepSharedUsageApart(t *testing.T) {
	s := newStatisticsServer(t, Schedule{}, fullStatistics()...)
	s.PublishSessions(twoPullRequestSessions())
	page := statisticsPageOf(t, s, "")
	for key, want := range map[string]string{
		"task-1":  "> " + firstPullRequest + " Sessions 1 Input 500 Output 50 Reported cost $5.00",
		"task-2":  "> " + secondPullRequest + " Sessions 1 Input 300 Output 30 Reported cost $3.00",
		"task-3":  "> Shared by 2 tasks " + firstPullRequest + " " + secondPullRequest + " Sessions 1 Input 400 Output 40 Reported cost $4.00",
		"no-task": "> No task Sessions 1 Input 100 Output 10 Reported cost $1.00",
	} {
		if got := sessionRowOf(t, page, "session-tasks", key); got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
	tasks := block(t, sessionSection(t, page), `data-table="session-tasks">`, "</table>")
	if rows := strings.Count(tasks, `<tr role="row" data-row=`); rows != 4 {
		t.Errorf("task rows = %d, want 4", rows)
	}
	if order := []int{strings.Index(tasks, `data-row="task-1"`), strings.Index(tasks, `data-row="task-3"`), strings.Index(tasks, `data-row="no-task"`)}; order[0] > order[1] || order[1] > order[2] {
		t.Errorf("task rows stand in order %v", order)
	}
	requireAll(t, "total", sessionRowOf(t, page, "session-categories", "total"), "Sessions 4 ", "Reported cost $13.00")
	requireAll(t, "note", plainText(sessionSection(t, page)), "By task", sharedSessionsNote)
	requireNone(t, "labels", tasks, "<a ", `href="`)
}

func TestSessionTaskRowsShowMarksAndCoverage(t *testing.T) {
	partial := labeledSession(store.SessionProviderClaude, "p", "review", []string{firstPullRequest}, sessionSpend(now, "claude-opus", 100, 10, ptr(2.349)))
	partial.Partial = true
	unknown := labeledSession(store.SessionProviderCodex, "u", "coding", []string{firstPullRequest}, sessionSpend(now, "gpt-codex", 100, 10, nil))
	approximate := labeledSession(store.SessionProviderClaude, "a", "orchestration", []string{firstPullRequest, secondPullRequest}, sessionSpend(now, "claude-opus", 100, 10, ptr(1.0)))
	approximate.ApproximateDays = true
	gap := labeledSession(store.SessionProviderClaude, "g", "orchestration", []string{secondPullRequest, firstPullRequest}, sessionSpend(now, "claude-opus", 100, 10, ptr(2.0)))
	gap.Partial = true
	s := newStatisticsServer(t, Schedule{}, fullStatistics()...)
	s.PublishSessions(fleet.SessionRecords{Records: []store.SessionRecord{partial, unknown, approximate, gap}})
	page := statisticsPageOf(t, s, "")
	for key, want := range map[string]string{
		"task-1": "> " + firstPullRequest + " lower bound · usage is missing from a record Sessions 2 Input ≥ 200 Output ≥ 20 Reported cost ≥ $2.34 · known for 1 of 2 sessions",
		"task-2": "> Shared by 2 tasks " + firstPullRequest + " " + secondPullRequest + " approximate · usage can belong to an earlier day and can be missing Sessions 2 Input about 200 Output about 20 Reported cost about $3.00",
	} {
		if got := sessionRowOf(t, page, "session-tasks", key); got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
	requireNone(t, "shared", sessionRowOf(t, page, "session-tasks", "task-2"), "≥", "lower bound")
	requireNone(t, "no unlabeled session", sessionSection(t, page), `data-row="no-task"`)
}

func TestSessionTaskLabelsRenderAsPlainText(t *testing.T) {
	markup := `<a href="https://example.com" onclick="alert(1)">PR</a><script>alert(2)</script>`
	script := "javascript:alert(3)"
	s := newStatisticsServer(t, Schedule{}, fullStatistics()...)
	s.PublishSessions(fleet.SessionRecords{Records: []store.SessionRecord{
		labeledSession(store.SessionProviderClaude, "m", "coding", []string{markup}, sessionSpend(now, "claude-opus", 1, 1, ptr(1.0))),
		labeledSession(store.SessionProviderClaude, "j", "coding", []string{script}, sessionSpend(now, "claude-opus", 1, 1, ptr(1.0))),
		labeledSession(store.SessionProviderClaude, "s", "orchestration", []string{markup, script}, sessionSpend(now, "claude-opus", 1, 1, ptr(1.0))),
	}})
	page := statisticsPageOf(t, s, "")
	tasks := block(t, sessionSection(t, page), `data-table="session-tasks">`, "</table>")
	requireNone(t, "task labels", tasks, "<a", "<script", `href="`, `onclick="`, `="javascript:`)
	if got := strings.Count(plainText(tasks), markup); got != 2 {
		t.Errorf("markup label appears %d times as text, want 2", got)
	}
	if got := strings.Count(plainText(tasks), script); got != 2 {
		t.Errorf("script label appears %d times as text, want 2", got)
	}
	if strings.Count(page, "<script") != 2 {
		t.Errorf("script elements = %d, want 2", strings.Count(page, "<script"))
	}
}

func TestSessionTaskLabelsFitANarrowScreen(t *testing.T) {
	long := "https://github.com/o/r/pull/" + strings.Repeat("7", 180)
	spaced := strings.Repeat("release notes ", 20)
	s := newStatisticsServer(t, Schedule{})
	s.PublishStatistics(nil)
	s.PublishSessions(fleet.SessionRecords{Records: []store.SessionRecord{
		labeledSession(store.SessionProviderClaude, "l", "coding", []string{long}, sessionSpend(now, "claude-opus", 1, 1, nil)),
		labeledSession(store.SessionProviderClaude, "s", "orchestration", []string{long, spaced}, sessionSpend(now, "claude-opus", 1, 1, ptr(1.0))),
	}})
	page := statisticsPageOf(t, s, "")
	requireAll(t, "long label", plainText(sessionSection(t, page)), long, strings.TrimSpace(spaced))
	for _, viewport := range []float64{360, 1200} {
		if need, available := sessionsOverflow(t, page, viewport, ""); need > available {
			t.Errorf("the task table needs %.0f pixels at %.0f pixels, but %.0f fit", need, viewport, available)
		}
	}
	if need, available := sessionsOverflow(t, page, 360, ".row-labels>span{white-space:nowrap}"); need <= available {
		t.Errorf("the layout check accepts unbroken labels: %.0f of %.0f pixels", need, available)
	}
	if strings.Count(page, ` id="session-tasks-title"`) != 1 {
		t.Error("the task table title does not name one element")
	}
}
