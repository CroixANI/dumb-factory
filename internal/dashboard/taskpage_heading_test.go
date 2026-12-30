package dashboard

import (
	"os"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/store"
)

func TestTaskPageTitleDropsTheTemplatePrefix(t *testing.T) {
	run := reviewedRun()
	run.IssueTitle = "[Task]: Build projections"
	snap := groupedSnapshot(slotAt(24), []store.RunSummary{run})
	for mode, page := range liveAndOffline(t, snap) {
		requireAll(t, mode+" task page", taskPage(t, page, "cycle-7"),
			`<a class="mono" href="https://github.com/o/r/issues/7" target="_blank" rel="noopener">#7</a> <span class="text-2">Build projections</span></h2>`)
		requireAll(t, mode+" now", dashboardSection(t, page, "active"), `<span class="text-2">[Task]: Build projections</span>`)
	}
	server := NewServer(ServerOptions{Repository: "o/r", Slots: 1})
	server.Publish(snap)
	requireAll(t, "status", liveResponse(t, server, StatusPath), `"title":"[Task]: Build projections"`)
}

func TestTaskPageLinksEveryKnownIssue(t *testing.T) {
	const own, other = "https://github.com/o/r/issues/9", "https://github.com/o/other/issues/9"
	for name, tc := range map[string]struct {
		cycle      store.CycleOutcome
		repository string
		want       string
	}{
		"recorded link":            {store.CycleOutcome{IssueNumber: 9, Repository: "o/other", IssueURL: other}, "o/r", `<a class="mono" href="` + other + `" target="_blank" rel="noopener">#9</a>`},
		"record without a repo":    {store.CycleOutcome{IssueNumber: 9}, "o/r", `<a class="mono" href="` + own + `" target="_blank" rel="noopener">#9</a>`},
		"unusable recorded repo":   {store.CycleOutcome{IssueNumber: 9, Repository: "?"}, "o/r", `<span class="mono">#9</span>`},
		"unknown repository":       {store.CycleOutcome{IssueNumber: 9}, "", `<span class="mono">#9</span>`},
		"archive without an issue": {store.CycleOutcome{Kind: store.KindArchive, Milestone: "release/0.0.11"}, "o/r", `<span class="mono">archive release/0.0.11</span>`},
	} {
		tc.cycle.CycleID, tc.cycle.StartedAt = "c", t0
		page := render(t, Input{Repository: tc.repository, Snapshot: &store.Snapshot{GeneratedAt: t0, Tasks: store.TaskSummary{History: []store.CycleOutcome{tc.cycle}}}})
		requireAll(t, name, taskPage(t, page, "c"), `<h2 class="task-page-title" tabindex="-1">`+tc.want)
	}
}

func TestTaskPageLeavesOutTheTimeNote(t *testing.T) {
	for mode, page := range reviewedPages(t, reviewedRun()) {
		totals := taskBlock(t, taskPage(t, page, "cycle-7"), "totals")
		if requireAll(t, mode, totals, "<h4>Where the time went</h4>"); strings.Contains(totals, "wall-clock") {
			t.Errorf("%s: the note below the time bar is back: %s", mode, totals)
		}
	}
}

func TestLogPathsAreShortAndCopiedInFull(t *testing.T) {
	for path, tc := range map[string]struct{ home, shown string }{
		"/home/user/state/review.log":  {"/home/user", "~/state/review.log"},
		"/home/user2/state/review.log": {"/home/user", "/home/user2/state/review.log"},
		`C:\Users\me\state\review.log`: {`C:\Users\me`, `~\state\review.log`},
		"/logs/review.log":             {"", "/logs/review.log"},
	} {
		run := reviewedRun()
		run.Steps[1].LogFile = path
		snap := groupedSnapshot(slotAt(24), []store.RunSummary{run})
		server := NewServer(ServerOptions{Repository: "o/r", Slots: 1, Home: tc.home})
		server.Publish(snap)
		for mode, page := range map[string]string{
			"offline": render(t, Input{Repository: "o/r", Slots: 1, Snapshot: snap, Home: tc.home}),
			"live":    liveResponse(t, server, "/"),
		} {
			requireAll(t, mode+" "+path, taskPage(t, page, "cycle-7"),
				`<code class="task-log-path" title="`+path+`" data-copy-source="`+tc.shown+`">`+tc.shown+`</code><button class="btn" type="button" data-copy>Copy path</button>`)
		}
	}
}

func TestStaticReportShortensLogPaths(t *testing.T) {
	path := Path(t.TempDir())
	run := reviewedRun()
	run.Steps[1].LogFile = "/home/user/state/review.log"
	if err := NewStatic(path, StaticOptions{Repository: "o/r", Slots: 1, Home: "/home/user"}).Write(groupedSnapshot(slotAt(24), []store.RunSummary{run})); err != nil {
		t.Fatal(err)
	}
	report, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	requireAll(t, "saved report", string(report), `data-copy-source="~/state/review.log">~/state/review.log</code>`)
}

func TestNamedWaitingCardKeepsItsStatusOnTheFirstLine(t *testing.T) {
	archive := store.RunSummary{RunID: "run-a", CycleID: "cycle-a", Kind: store.KindArchive, Milestone: "release/0.0.11", Status: store.StatusRunning,
		Stage: store.StageWaitingMerge, PRURL: "https://github.com/o/r/pull/7", StartedAt: t0.Add(-2 * time.Hour), UpdatedAt: t0,
		SlotTransitions: []store.SlotTransition{{Slot: 0, Time: t0.Add(-time.Hour)}}}
	issue := archive
	issue.RunID, issue.CycleID, issue.Kind, issue.Milestone, issue.IssueNumber = "run-i", "cycle-i", store.KindIssue, "", 5
	issue.PRURL, issue.StartedAt = "https://github.com/o/r/pull/8", t0.Add(-time.Hour)
	snap := groupedSnapshot(t0, []store.RunSummary{archive, issue})
	for mode, page := range liveAndOffline(t, snap) {
		cards := dashboardSection(t, page, "waiting")
		if strings.Count(cards, `<div class="slot-head" data-named>`) != 1 || strings.Count(cards, `<div class="slot-head">`) != 1 {
			t.Errorf("%s: want one named card and one with a number: %s", mode, cards)
		}
	}
	views := newWaitingPRs(snap)
	if len(views) != 2 || !views[0].Named || views[0].Target != "archive release/0.0.11" || views[1].Named || views[1].Target != "#5" {
		t.Fatalf("waiting cards = %+v", views)
	}
	css := pageAsset(t, "dashboard.css")
	rule := ".waiting-pr>.slot-head[data-named]{display:grid;grid-template-columns:minmax(0,1fr) auto;"
	requireAll(t, "phone rules", between(t, css, "@media (max-width:700px){\n[data-page=\"now\"]", "\n}\n"),
		rule, ".waiting-pr>.slot-head[data-named]>.row-pr{grid-row:2;grid-column:1/-1}")
	if strings.Count(css, rule) != 1 {
		t.Error("the named card must change only on phones")
	}
}
