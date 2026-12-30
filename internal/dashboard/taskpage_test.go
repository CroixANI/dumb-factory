package dashboard

import (
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/store"
)

func taskSection(t *testing.T, page string) string {
	t.Helper()
	return between(t, page, `<section id="task-view" aria-label="Task page" hidden>`, "</section>")
}

func taskPage(t *testing.T, page, cycle string) string {
	t.Helper()
	return between(t, taskSection(t, page), `<article class="task-page" data-task-page="`+cycle+`"`, "\n</article>")
}

func issueCycle(t *testing.T, snap *store.Snapshot, issue int) string {
	t.Helper()
	for _, group := range [][]store.CycleOutcome{snap.Tasks.Active, snap.Tasks.Waiting, snap.Tasks.History} {
		for _, c := range group {
			if c.IssueNumber == issue && c.CycleID != "" {
				return c.CycleID
			}
		}
	}
	t.Fatalf("no cycle for issue %d", issue)
	return ""
}

func taskLinks(page string) []string {
	var out []string
	for _, m := range regexp.MustCompile(`<a class="(?:mono row-task|history-name)" href="#task=([^"]*)" data-task-link="([^"]*)">`).FindAllStringSubmatch(page, -1) {
		out = append(out, m[2])
	}
	return out
}

func handoffRuns() (store.RunSummary, store.RunSummary) {
	first := store.RunSummary{
		RunID: "run-w", Kind: store.KindIssue, IssueNumber: 41, Slot: 1, Status: store.StatusRunning,
		Stage: store.StageCoding, Branch: "work/issue-41", StartedAt: t0.Add(-time.Hour), UpdatedAt: t0.Add(-time.Hour),
	}
	second := store.RunSummary{
		RunID: "run-a", Kind: store.KindIssue, IssueNumber: 42, Slot: 1, Status: store.StatusRunning,
		Stage: store.StageCoding, StartedAt: t0, UpdatedAt: t0, Steps: []store.Step{{Role: "coder", Provider: "claude"}},
	}
	return first, second
}

func TestTaskPageFollowsCycleThroughSlotReuse(t *testing.T) {
	server := NewServer(ServerOptions{Repository: "o/r", Slots: 1})
	first, second := handoffRuns()

	coding := groupedSnapshot(t0.Add(-time.Hour), []store.RunSummary{first})
	original := issueCycle(t, coding, 41)
	server.Publish(coding)
	page := liveResponse(t, server, "/")
	card := slotArticle(t, dashboardSection(t, page, "active"), 1)
	if !strings.Contains(card, `<a class="mono row-task" href="#task=`+original+`" data-task-link="row:slot:1:`+original+`">#41</a>`) {
		t.Fatalf("slot card does not link to its cycle: %s", card)
	}
	if !strings.Contains(taskPage(t, page, original), `data-status="running"`) {
		t.Error("active cycle page lacks its status")
	}

	first.Stage, first.PRURL = store.StageWaitingMerge, "https://github.com/o/r/pull/7"
	first.SlotTransitions = []store.SlotTransition{{Slot: 0, Time: t0.Add(-time.Minute)}}
	handoff := groupedSnapshot(t0, []store.RunSummary{first, second})
	reused := issueCycle(t, handoff, 42)
	if reused == original || issueCycle(t, handoff, 41) != original {
		t.Fatalf("cycles %q and %q must stay distinct and stable", original, reused)
	}
	server.Publish(handoff)
	page = liveResponse(t, server, "/")
	card = slotArticle(t, dashboardSection(t, page, "active"), 1)
	if !strings.Contains(card, `href="#task=`+reused+`"`) || strings.Contains(card, `href="#task=`+original+`"`) {
		t.Errorf("reused slot must link to the new cycle only: %s", card)
	}
	waiting := dashboardSection(t, page, "waiting")
	if !strings.Contains(waiting, `<a class="mono row-task" href="#task=`+original+`" data-task-link="row:waiting:`+original+`">#41</a>`) {
		t.Errorf("waiting PR does not link to the original cycle: %s", waiting)
	}
	kept := taskPage(t, page, original)
	for _, want := range []string{`data-status="waiting"`, `<h2 class="task-page-title" tabindex="-1"><a class="mono" href="https://github.com/o/r/issues/41" target="_blank" rel="noopener">#41</a></h2>`, `<code>work/issue-41</code>`, `href="https://github.com/o/r/pull/7"`} {
		if !strings.Contains(kept, want) {
			t.Errorf("original cycle page lacks %q after handoff: %s", want, kept)
		}
	}
	if !strings.Contains(taskPage(t, page, reused), `<a class="mono" href="https://github.com/o/r/issues/42" target="_blank" rel="noopener">#42</a>`) {
		t.Error("new cycle page does not show the new issue")
	}

	merged := t0.Add(time.Minute)
	first.Status, first.Stage, first.FinishedAt, first.UpdatedAt = store.StatusSucceeded, store.StageCompleted, &merged, merged
	done := groupedSnapshot(merged, []store.RunSummary{first, second})
	server.Publish(done)
	page = liveResponse(t, server, "/")
	if !strings.Contains(taskPage(t, page, original), `data-status="unknown"`) {
		t.Error("original cycle page is lost after merge")
	}
	if !strings.Contains(dashboardSection(t, page, "history"), `data-task-link="history:`+original+`"`) {
		t.Error("history row does not link to the finished cycle")
	}
	if !strings.Contains(slotArticle(t, dashboardSection(t, page, "active"), 1), `href="#task=`+reused+`"`) {
		t.Error("slot card lost its current cycle link")
	}
}

func TestTaskLinksAreUniqueAndResolveToPages(t *testing.T) {
	for mode, page := range shellPages(t, "o/r", shellSnapshot(), nil) {
		links := taskLinks(page)
		if len(links) == 0 {
			t.Fatalf("%s: no task links", mode)
		}
		seen := map[string]bool{}
		for _, link := range links {
			if seen[link] {
				t.Errorf("%s: task link origin %q repeats", mode, link)
			}
			seen[link] = true
		}
		for _, m := range regexp.MustCompile(`href="#task=([^"]*)"`).FindAllStringSubmatch(page, -1) {
			if !strings.Contains(taskSection(t, page), `data-task-page="`+m[1]+`"`) {
				t.Errorf("%s: link to %q has no task page", mode, m[1])
			}
		}
		for _, origin := range []string{"row:slot:1:", "row:waiting:", "task:", "history:"} {
			found := false
			for _, link := range links {
				found = found || strings.HasPrefix(link, origin)
			}
			if !found {
				t.Errorf("%s: no task link from %s", mode, origin)
			}
		}
	}
}

func TestTaskPagesMatchBetweenLiveAndOffline(t *testing.T) {
	pages := shellPages(t, "o/r", shellSnapshot(), nil)
	if taskSection(t, pages["offline"]) != taskSection(t, pages["live"]) {
		t.Error("task pages differ between live and offline views")
	}
	offline := pages["offline"]
	script := between(t, offline, "</head>", "</body>")
	if !strings.Contains(script, pageAsset(t, "task.js")) {
		t.Error("offline report lacks the task navigation script")
	}
	for _, bad := range []string{"fetch(", "XMLHttpRequest", "replaceWith"} {
		if strings.Contains(offline, bad) {
			t.Errorf("offline report contains %q", bad)
		}
	}
}

func TestTaskPageUnavailableCycle(t *testing.T) {
	runs := []store.RunSummary{finishedRun(1), finishedRun(2)}
	snap := groupedSnapshot(t0, runs)
	kept, dropped := issueCycle(t, snap, 1001), issueCycle(t, snap, 1002)
	page := render(t, Input{Repository: "o/r", Snapshot: snap, HistoryLimit: 1})
	section := taskSection(t, page)
	if !strings.Contains(section, `data-task-page="`+kept+`"`) {
		t.Error("retained history entry lost its task page")
	}
	if strings.Contains(page, dropped) {
		t.Error("a cycle outside the retained history must not render a page or link")
	}
	if !strings.Contains(section, `<div class="banner task-missing" id="task-missing" tabindex="-1" role="status" hidden>`+backLink+`<strong>⚠ Task unavailable</strong>`) || !strings.Contains(section, `<code data-task-missing-id></code>`) {
		t.Errorf("missing cycle notice absent: %s", section)
	}
	empty := render(t, Input{Repository: "o/r"})
	if strings.Contains(taskSection(t, empty), "data-task-page=") || !strings.Contains(empty, `id="task-missing"`) {
		t.Error("an empty snapshot must render only the unavailable notice")
	}
	script := pageAsset(t, "task.js")
	for _, want := range []string{
		`missing.hidden=cycle===""||shown!==null;`, `id.textContent=shown||cycle===""?"":cycle;`,
		`pages[i].getAttribute("data-task-page")===cycle`,
	} {
		if !strings.Contains(script, want) {
			t.Errorf("task script lacks %q", want)
		}
	}
	for _, fallback := range []string{"data-slot", "data-cycle", "location.replace", "location.href"} {
		if strings.Contains(script, fallback) {
			t.Errorf("task script must not redirect to another occupant via %q", fallback)
		}
	}
}

const backLink = `<a class="task-back" href="#view=now" data-back data-to-now="← Now" data-to-history="← History" data-to-usage="← Usage">← Now</a>`

func TestTaskPageBackNavigation(t *testing.T) {
	page := render(t, Input{Repository: "o/r", Snapshot: shellSnapshot()})
	if !strings.Contains(taskSection(t, page), backLink) {
		t.Error("task view lacks the back link")
	}
	articles := strings.Count(taskSection(t, page), `<article class="task-page"`)
	if n := strings.Count(page, backLink); n != articles+1 {
		t.Errorf("back links = %d, want one per task page and one for a missing task", n)
	}
	script := pageAsset(t, "pages.js")
	for _, want := range []string{
		`window.addEventListener("hashchange",showPage);`,
		"if(openedFrom()!==\"\"){\n        event.preventDefault();\n        window.history.back();\n      }",
		`pagePositions[currentPage.name]={origin:linkOrigin(control),left:window.scrollX,top:window.scrollY};`,
		`window.scrollTo(saved?saved.left:0,saved?saved.top:0);`,
		`focusFirst([opened||!saved?null:pageLink(saved.origin),target]);`,
		`opener=openedFrom()||"now"`, `backs[j].textContent=backs[j].getAttribute("data-to-"+opener);`, `backs[j].setAttribute("href","#view="+opener);`,
		`currentPage.name==="task"?openedFrom():currentPage.name`,
		`event.button!==0||event.metaKey||event.ctrlKey||event.shiftKey||event.altKey`,
	} {
		if !strings.Contains(script, want) {
			t.Errorf("page script lacks %q", want)
		}
	}
	requireAll(t, "pages.js", script, `pages[i].getAttribute("data-page")===currentPage.name`, "pages[i].hidden=!shown;")
	requireAll(t, "dashboard.css", pageAsset(t, "dashboard.css"), "\n.row-task{", "a.row-task{padding:14px 12px 14px 0;margin:-14px 0}", ".task-page{", ".fp .task-back{display:inline-flex;align-items:center;min-height:var(--target);")
}

func TestTaskPageSurvivesRefresh(t *testing.T) {
	script := pageAsset(t, "pages.js")
	if !strings.Contains(script, "currentPage=readPage();") || !strings.Contains(script, "var openedPage=applyPage(document);") || !strings.Contains(script, "applyTask(view,currentPage.cycle)") {
		t.Error("task script must restore the selected cycle from the fragment on load")
	}
	live := pageAsset(t, "live.js")
	apply, replace := strings.Index(live, "applyPage(next);"), strings.Index(live, `document.getElementById("view").replaceWith(next);`)
	if apply < 0 || replace < 0 || apply > replace {
		t.Error("live updates must reapply the selected task before swapping the view")
	}
	page := render(t, Input{Repository: "o/r", Snapshot: shellSnapshot()})
	cycle := issueCycle(t, shellSnapshot(), 41)
	article := between(t, taskSection(t, page), `<article class="task-page" data-task-page="`+cycle+`"`, ">")
	if !strings.Contains(article, `data-key="page:`+cycle+`"`) || !strings.Contains(article, " hidden") {
		t.Errorf("task page must be keyed for focus restoration and hidden by default: %s", article)
	}
	if !strings.Contains(taskPage(t, page, cycle), `<h2 class="task-page-title" tabindex="-1">`) {
		t.Error("task page title is not focusable")
	}
}

func TestTaskLinkEscapesCycleID(t *testing.T) {
	cycle := `cyc"<&é x`
	snap := &store.Snapshot{GeneratedAt: t0, Tasks: store.TaskSummary{
		Active: []store.CycleOutcome{{CycleID: cycle, Kind: store.KindIssue, IssueNumber: 5, Status: store.TaskRunning, StartedAt: t0}},
	}}
	page := render(t, Input{Repository: "o/r", Snapshot: snap})
	m := regexp.MustCompile(`href="#task=([^"]*)" data-task-link="task:([^"]*)"`).FindStringSubmatch(page)
	if m == nil {
		t.Fatalf("no task link in %s", dashboardSection(t, page, "tasks"))
	}
	decoded, err := url.PathUnescape(m[1])
	if err != nil || decoded != cycle {
		t.Errorf("fragment %q decodes to %q, %v", m[1], decoded, err)
	}
	if strings.Contains(page, cycle) || !strings.Contains(taskSection(t, page), `data-task-page="cyc&#34;&lt;&amp;é x"`) {
		t.Error("cycle ID is not escaped in task page attributes")
	}
}

func TestNewTaskPages(t *testing.T) {
	summary := store.TaskSummary{
		Active:  []store.CycleOutcome{{CycleID: "c1", IssueNumber: 1, Attempts: []store.RunAttempt{{Branch: "old"}, {Branch: "new"}, {}}}, {IssueNumber: 9}},
		Waiting: []store.CycleOutcome{{CycleID: "c2", Status: store.TaskWaiting, Branch: "b2"}, {CycleID: "c1"}},
		History: []store.CycleOutcome{{CycleID: "c3", Status: store.TaskSucceeded}, {CycleID: "c4", Status: store.TaskFailed}},
	}
	pages := newTaskPages(summary, "o/r", 1)
	var got []string
	for _, p := range pages {
		got = append(got, p.CycleID+"="+p.Status+"/"+p.Glyph+"/"+p.Branch)
	}
	want := "c1=unknown/?/new,c2=waiting/‖/b2,c3=succeeded/✓/"
	if strings.Join(got, ",") != want {
		t.Errorf("task pages = %s, want %s", strings.Join(got, ","), want)
	}
	if len(newTaskPages(store.TaskSummary{}, "o/r", 10)) != 0 {
		t.Error("an empty summary must not produce task pages")
	}
}
