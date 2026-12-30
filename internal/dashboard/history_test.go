package dashboard

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/panel"
	"dumb-factory/internal/store"
)

func historyCycle(id string, status store.TaskStatus, start time.Time, effective time.Time) store.CycleOutcome {
	return store.CycleOutcome{
		CycleID: id, Kind: store.KindIssue, IssueNumber: 7, Status: status,
		StartedAt: start, EffectiveAt: effective, RunIDs: []string{id + "-r1"},
		Attempts: []store.RunAttempt{{RunID: id + "-r1", Sequence: 1, StartedAt: start}},
	}
}

func countTask(c *store.TaskCounts, s store.TaskStatus) {
	c.Total++
	switch s {
	case store.TaskSucceeded:
		c.Succeeded++
	case store.TaskFailed:
		c.Failed++
	case store.TaskEscalated:
		c.Escalated++
	case store.TaskInterrupted:
		c.Interrupted++
	default:
		c.Unknown++
	}
}

func historySnapshot(cycles ...store.CycleOutcome) *store.Snapshot {
	snap := &store.Snapshot{GeneratedAt: t0.Add(24 * time.Hour)}
	for _, c := range cycles {
		countTask(&snap.Tasks.Counts, c.Status)
	}
	snap.Tasks.History = cycles
	return snap
}

func historyPages(t *testing.T, snap *store.Snapshot) map[string]string {
	t.Helper()
	s := NewServer(ServerOptions{Repository: "o/r"})
	s.Publish(snap)
	return map[string]string{
		"offline": render(t, Input{Repository: "o/r", Snapshot: snap}),
		"live":    liveResponse(t, s, "/"),
	}
}

func historyOpening(t *testing.T, block string) string {
	t.Helper()
	opening, _, ok := strings.Cut(block, ">")
	if !ok {
		t.Fatalf("history row without an opening tag: %s", block)
	}
	return opening
}

func indexOrFail(t *testing.T, haystack, needle string) int {
	t.Helper()
	i := strings.Index(haystack, needle)
	if i < 0 {
		t.Fatalf("missing %q", needle)
	}
	return i
}

func mixedHistory() *store.Snapshot {
	return historySnapshot(
		historyCycle("c-succeeded", store.TaskSucceeded, t0.Add(2*time.Hour), t0.Add(10*time.Hour)),
		historyCycle("c-failed", store.TaskFailed, time.Time{}, t0.Add(9*time.Hour)),
		historyCycle("c-escalated", store.TaskEscalated, t0, t0.Add(8*time.Hour)),
		historyCycle("c-interrupted", store.TaskInterrupted, t0.Add(time.Hour), t0.Add(7*time.Hour)),
		historyCycle("c-unknown", "", t0, t0.Add(6*time.Hour)),
	)
}

func TestHistoryStatusFilterGroupsTaskOutcomes(t *testing.T) {
	snap := mixedHistory()
	pages := historyPages(t, snap)
	controls := `<div class="seg" role="group" aria-label="Filter by status">` +
		`<button class="btn" type="button" id="history-filter-all" data-filter="all" aria-pressed="true">All</button>` +
		`<button class="btn" type="button" id="history-filter-succeeded" data-filter="succeeded" aria-pressed="false">Succeeded</button>` +
		`<button class="btn" type="button" id="history-filter-failed" data-filter="failed" aria-pressed="false">Failed</button>` +
		`<button class="btn" type="button" id="history-filter-other" data-filter="other" aria-pressed="false">Other</button></div>`
	groups := map[string]string{
		"c-succeeded": "succeeded", "c-failed": "failed", "c-escalated": "other", "c-interrupted": "other", "c-unknown": "other",
	}
	for mode, page := range pages {
		history := dashboardSection(t, page, "history")
		if !strings.Contains(history, controls) {
			t.Errorf("%s: history lacks the status filter: %s", mode, history)
		}
		blocks := taskBlocks(t, history)
		if len(blocks) != len(groups) {
			t.Fatalf("%s: history rows = %d, want %d", mode, len(blocks), len(groups))
		}
		for id, group := range groups {
			if !strings.Contains(historyOpening(t, blocks[id]), `data-group="`+group+`"`) {
				t.Errorf("%s: %s is not in filter group %s: %s", mode, id, group, historyOpening(t, blocks[id]))
			}
		}
		if !strings.Contains(history, `<p class="empty" id="history-empty" hidden>No tasks match this filter. The totals above still count every task.</p>`) {
			t.Errorf("%s: filtered empty state missing", mode)
		}
		if got := taskOutcomes(t, page); got != "succeeded=1 failed=1 escalated=1 interrupted=1 waiting=0 running=0 unknown=1" {
			t.Errorf("%s: summary outcomes = %q", mode, got)
		}
	}
	if dashboardSection(t, pages["offline"], "history") != dashboardSection(t, pages["live"], "history") {
		t.Error("history differs between offline and live views")
	}

	script := pageAsset(t, "history.js")
	for _, hook := range []string{
		`var historyView={tab:"tasks",filter:"all",dir:"",page:1};`,
		`return historyView.filter==="all"||entry.getAttribute("data-group")===historyView.filter;`,
		"entries[i].hidden=visible.indexOf(entries[i])<0;",
		"if(empty){empty.hidden=matching.length>0;}",
		`filters[j].setAttribute("aria-pressed",String(filters[j].getAttribute("data-filter")===historyView.filter));`,
		`historyView.filter=control.getAttribute("data-filter");`,
		`list.querySelectorAll("[data-group]")`,
	} {
		if !strings.Contains(script, hook) {
			t.Errorf("history script missing %q", hook)
		}
	}
	for _, untouched := range []string{"summary", "task-counts", "task-total", "run-counts", "innerHTML"} {
		if strings.Contains(script, untouched) {
			t.Errorf("history script must leave %q alone so summary totals do not change", untouched)
		}
	}
}

func TestHistoryGroupDecisions(t *testing.T) {
	for status, want := range map[string]string{
		"succeeded": "succeeded", "failed": "failed", "escalated": "other", "interrupted": "other",
		"unknown": "other", "running": "other", "": "other", "<b>": "other",
	} {
		if got := historyGroup(status); got != want {
			t.Errorf("historyGroup(%q) = %q, want %q", status, got, want)
		}
	}
	filters := historyFilters()
	if len(filters) != 4 || filters[0].Key != historyAll || !filters[0].Pressed || filters[1].Pressed || filters[2].Pressed || filters[3].Pressed || filters[3].Key != historyOther {
		t.Errorf("filters = %+v, want All selected by default", filters)
	}
	for _, f := range filters[1:] {
		if f.Key != historyGroup(f.Key) {
			t.Errorf("filter %q does not match a history group", f.Key)
		}
	}
}

func TestHistorySortsByStartTime(t *testing.T) {
	snap := mixedHistory()
	want := map[string]string{
		"c-succeeded":   `data-order="1" data-start-rank="4"`,
		"c-failed":      `data-order="2" data-start-rank="0"`,
		"c-escalated":   `data-order="3" data-start-rank="1"`,
		"c-interrupted": `data-order="4" data-start-rank="3"`,
		"c-unknown":     `data-order="5" data-start-rank="2"`,
	}
	for mode, page := range historyPages(t, snap) {
		history := dashboardSection(t, page, "history")
		blocks := taskBlocks(t, history)
		for id, attrs := range want {
			if !strings.Contains(historyOpening(t, blocks[id]), attrs) {
				t.Errorf("%s: %s lacks %s: %s", mode, id, attrs, historyOpening(t, blocks[id]))
			}
		}
		last := -1
		for _, id := range []string{"c-succeeded", "c-failed", "c-escalated", "c-interrupted", "c-unknown"} {
			i := indexOrFail(t, history, `data-cycle="`+id+`"`)
			if i < last {
				t.Errorf("%s: server order must stay latest update first, %s is out of order", mode, id)
			}
			last = i
		}
		for _, markup := range []string{
			`<span class="label history-sort-cell"><button class="btn-link history-sort" type="button" id="history-sort" data-sort="started" data-dir="" aria-describedby="history-order">Started<span class="sort-arrow" aria-hidden="true"></span></button></span>`,
			`<span class="sr-only" id="history-order" role="status" data-order-none="Latest update first" data-order-desc="Start time, newest first" data-order-asc="Start time, oldest first">Latest update first</span>`,
		} {
			if !strings.Contains(history, markup) {
				t.Errorf("%s: history lacks %q", mode, markup)
			}
		}
		if strings.Index(history, `id="history-sort"`) > strings.Index(history, `class="task"`) {
			t.Errorf("%s: the Started header must precede the rows", mode)
		}
	}

	script := pageAsset(t, "history.js")
	for _, hook := range []string{
		`historyView.dir=historyView.dir==="desc"?"asc":"desc";`,
		`var x=historyNumber(a,"data-start-rank"),y=historyNumber(b,"data-start-rank");`,
		"if(!x){return 1;}", "if(!y){return -1;}",
		`return historyView.dir==="asc"?x-y:y-x;`,
		`return historyNumber(a,"data-order")-historyNumber(b,"data-order");`,
		"entries.sort(compareHistory);", "list.appendChild(entries[i]);",
		`sort.setAttribute("data-dir",historyView.dir);`,
		`order.textContent=order.getAttribute("data-order-"+(historyView.dir||"none"));`,
		`event.target.closest("[data-filter],[data-sort],[data-history-step]")`,
		`if(!control||!control.closest("#history")||control.getAttribute("aria-disabled")==="true"){return;}`,
		"applyHistory(document);",
	} {
		if !strings.Contains(script, hook) {
			t.Errorf("history script missing %q", hook)
		}
	}
	css := pageAsset(t, "factory-panel.css")
	for _, rule := range []string{
		`.sort-arrow::after{content:"↕"}`,
		`.history-sort[data-dir="desc"]>.sort-arrow::after{content:"↓"}`,
		`.history-sort[data-dir="asc"]>.sort-arrow::after{content:"↑"}`,
	} {
		if !strings.Contains(css, rule) {
			t.Errorf("factory-panel.css missing %q", rule)
		}
	}
}

func TestHistoryStartRanksFromRecordedRuns(t *testing.T) {
	runs := []store.RunSummary{
		cycleRun("late-start", "cycle-late", 1, t0.Add(2*time.Hour), store.StatusFailed),
		cycleRun("early-start", "cycle-early", 1, t0, store.StatusFailed),
	}
	runs[1].UpdatedAt = t0.Add(5 * time.Hour)
	finished := t0.Add(5 * time.Hour)
	runs[1].FinishedAt = &finished
	page := buildPage(Input{Snapshot: groupedSnapshot(t0.Add(6*time.Hour), runs)})
	var got []string
	for _, h := range page.Tasks.History {
		got = append(got, fmt.Sprintf("%s:%d:%d", h.CycleID, h.Order, h.StartRank))
	}
	if strings.Join(got, ",") != "cycle-early:1:1,cycle-late:2:2" {
		t.Errorf("history order and start ranks = %v", got)
	}
}

func TestHistoryLimitKeepsRanksWithinShownRows(t *testing.T) {
	snap := historySnapshot(
		historyCycle("a", store.TaskFailed, t0.Add(3*time.Hour), t0.Add(3*time.Hour)),
		historyCycle("b", store.TaskFailed, t0.Add(time.Hour), t0.Add(2*time.Hour)),
		historyCycle("c", store.TaskFailed, t0, t0.Add(time.Hour)),
	)
	p := buildPage(Input{Snapshot: snap, HistoryLimit: 2})
	if len(p.Tasks.History) != 2 || p.Tasks.History[0].StartRank != 2 || p.Tasks.History[1].StartRank != 1 {
		t.Errorf("limited history = %+v", p.Tasks.History)
	}
}

func TestHistoryViewStateSurvivesLiveUpdates(t *testing.T) {
	s := NewServer(ServerOptions{Repository: "o/r"})
	s.Publish(mixedHistory())
	before := liveResponse(t, s, "/")
	next := mixedHistory()
	next.Tasks.History = append([]store.CycleOutcome{historyCycle("c-new", store.TaskSucceeded, t0.Add(3*time.Hour), t0.Add(11*time.Hour))}, next.Tasks.History...)
	countTask(&next.Tasks.Counts, store.TaskSucceeded)
	s.Publish(next)
	after := liveResponse(t, s, "/")
	for _, stable := range []string{`id="history-filter-all"`, `id="history-filter-succeeded"`, `id="history-filter-failed"`, `id="history-sort"`, `id="history-list"`, `data-key="task:c-escalated"`, `data-key="page-run:c-escalated:c-escalated-r1"`} {
		if !strings.Contains(before, stable) || !strings.Contains(after, stable) {
			t.Errorf("view state anchor %s changed across updates", stable)
		}
	}
	if !strings.Contains(dashboardSection(t, after, "history"), `data-cycle="c-new" data-group="succeeded" data-order="1" data-start-rank="5"`) {
		t.Errorf("new entry lacks its filter and sort data")
	}

	_, swap, ok := strings.Cut(after, "function swap(html){")
	if !ok {
		t.Fatal("live script lacks swap")
	}
	swap, _, _ = strings.Cut(swap, "function schedule(){")
	replace := indexOrFail(t, swap, `document.getElementById("view").replaceWith(next);`)
	for _, saved := range []string{
		"keepExpanded(next);", "applyHistory(next);",
		`var focus=focusPath(document.getElementById("view")),left=window.scrollX,top=window.scrollY;`,
	} {
		if indexOrFail(t, swap, saved) > replace {
			t.Errorf("%q must run before the view is replaced", saved)
		}
	}
	for _, restored := range []string{"keepFocus(focus,next);", "window.scrollTo(left,top);"} {
		if indexOrFail(t, swap, restored) < replace {
			t.Errorf("%q must run after the view is replaced", restored)
		}
	}
	if strings.Contains(swap, "historyView=") {
		t.Error("a live update must not reset the history filter or sorting")
	}
	for _, hook := range []string{
		`var owner=el.closest("[data-key],[id]");`,
		`if(el.id){return {id:el.id};}`,
		"target.focus({preventScroll:true});",
		`document.addEventListener("click",function(event){`,
	} {
		if !strings.Contains(after, hook) {
			t.Errorf("live page missing %q", hook)
		}
	}
	if strings.Index(after, "var historyView=") > strings.Index(after, "function swap(html){") {
		t.Error("history state must be defined before the live script uses it")
	}
}

func TestHistoryEntriesThatDisappear(t *testing.T) {
	s := NewServer(ServerOptions{Repository: "o/r"})
	s.Publish(mixedHistory())
	if !strings.Contains(liveResponse(t, s, "/"), `data-key="task:c-failed"`) {
		t.Fatal("initial history lacks the entry")
	}
	without := mixedHistory()
	without.Tasks.History = append(without.Tasks.History[:1:1], without.Tasks.History[2:]...)
	s.Publish(without)
	page := liveResponse(t, s, "/")
	history := dashboardSection(t, page, "history")
	if strings.Contains(history, "c-failed") {
		t.Error("removed entry still rendered")
	}
	blocks := taskBlocks(t, history)
	if len(blocks) != 4 || !strings.Contains(history, `id="history-filter-failed" data-filter="failed"`) {
		t.Errorf("remaining history = %d rows, filter controls must stay", len(blocks))
	}
	for _, guard := range []string{
		"if(!path){return;}",
		"if(owner&&path.index>=0){target=owner.querySelectorAll(path.tag)[path.index]||null;}",
		`if(target&&root.contains(target)&&typeof target.focus==="function")`,
		"if(!el||el===view||!view.contains(el)){return null;}",
		`if(keys[ds[i].getAttribute("data-key")]===true){ds[i].open=true;}`,
	} {
		if !strings.Contains(page, guard) {
			t.Errorf("live script missing guard %q", guard)
		}
	}

	s.Publish(historySnapshot())
	empty := liveResponse(t, s, "/")
	section := dashboardSection(t, empty, "history")
	if !strings.Contains(section, `<p class="empty">No finished tasks.</p>`) || strings.Contains(section, "data-filter") || strings.Contains(section, "history-list") {
		t.Errorf("emptied history = %s", section)
	}
	if !strings.Contains(pageAsset(t, "history.js"), "if(!list){return;}") {
		t.Error("history script must tolerate a page without history rows")
	}
}

func TestHistoryOfflineReportOffersControls(t *testing.T) {
	page := render(t, Input{Repository: "o/r", Snapshot: mixedHistory()})
	script := between(t, page, "</head>", "</body>")
	if !strings.Contains(script, pageAsset(t, "history.js")) {
		t.Error("offline report lacks the history script")
	}
	for _, live := range []string{"focusPath", "keepFocus", "replaceWith", "fetch(", "setTimeout", "setInterval", "XMLHttpRequest"} {
		if strings.Contains(page, live) {
			t.Errorf("offline report contains %q", live)
		}
	}
	history := dashboardSection(t, page, "history")
	for _, want := range []string{`data-filter="failed"`, `id="history-sort"`, `data-start-rank="4"`, "Latest 5 of 5 finished tasks"} {
		if !strings.Contains(history, want) {
			t.Errorf("offline history lacks %q", want)
		}
	}
	if strings.Contains(history, " open>") || strings.Contains(history, `aria-pressed="true">Succeeded`) {
		t.Error("offline history must start collapsed with All selected")
	}
}

func TestHistoryRowsUseFactoryPanelCells(t *testing.T) {
	evil := `<script>alert("h")</script>`
	merged := historyCycle("c-pr", store.TaskSucceeded, t0, t0.Add(time.Hour))
	merged.PRURL, merged.Reason, merged.Title = taskPR, store.DeliveryMerged, "Fix "+evil
	merged.PRs = []store.PRUsage{{Number: 42, URL: taskPR, Status: store.PRMerged}}
	merged.RunIDs = []string{"r1", "r2"}
	merged.Usage.CostUSD = store.Metric[float64]{Total: ptr(0.25), Measured: 1, Eligible: 1}
	unnumbered := historyCycle("c-url", store.TaskFailed, t0, t0.Add(30*time.Minute))
	unnumbered.PRURL = "https://github.com/o/r/pull/9"
	bare := historyCycle("c-bare", store.TaskEscalated, t0, t0.Add(10*time.Minute))
	page := render(t, Input{Snapshot: historySnapshot(merged, unnumbered, bare)})
	if strings.Contains(page, evil) {
		t.Fatal("untrusted title rendered unescaped")
	}
	blocks := taskBlocks(t, dashboardSection(t, page, "history"))
	wants := map[string][]string{
		"c-pr": {
			`<span class="history-cell"><a class="history-name" href="#task=c-pr" data-task-link="history:c-pr"><span class="history-number">#7</span> <span class="history-title">Fix &lt;script&gt;`,
			`<span class="sr-only"> task page</span></a></span><span class="history-status"><span class="chip is-succeeded"><span aria-hidden="true">✓</span>succeeded</span></span>`,
			`<span class="history-pr mono"><a href="` + taskPR + `" target="_blank" rel="noopener"><span class="history-pr-word">PR </span>#42</a></span>`,
			`<span class="history-started mono"><time datetime="2026-12-18T10:30:00Z" title="2026-12-18 10:30:00 UTC" data-short>Dec 18, 2026, 10:30 UTC</time></span>`,
			`<span class="history-cost mono num"><span class="complete" title="$0.2500, 1/1 measured">$0.25</span></span>`,
		},
		"c-url": {
			`<span class="chip is-failed"><span aria-hidden="true">✕</span>failed</span>`,
			`<a href="https://github.com/o/r/pull/9" target="_blank" rel="noopener"><span class="history-pr-word">PR </span>#9</a>`,
		},
		"c-bare": {
			`<span class="chip is-escalated"><span aria-hidden="true">↑</span>escalated</span>`,
			`<span class="history-pr mono history-absent"><span aria-hidden="true">—</span><span class="sr-only">no PR</span></span>`,
		},
	}
	for id, list := range wants {
		summary := taskRow(t, blocks[id])
		for _, want := range list {
			if !strings.Contains(summary, want) {
				t.Errorf("%s summary lacks %q: %s", id, want, summary)
			}
		}
		for _, gone := range []string{"<details", "<summary", `class="detail"`, "history-toggle", "▸", "(merged)", "runs"} {
			if strings.Contains(summary, gone) {
				t.Errorf("%s row still has %q: %s", id, gone, summary)
			}
		}
		if n := strings.Count(summary, `href="#task=`); n != 1 {
			t.Errorf("%s: task page links = %d, want one stop for the number and the title", id, n)
		}
	}
	css := pageAsset(t, "factory-panel.css")
	for _, rule := range []string{
		".history-head,.history>.task{display:grid;",
		".fp .history-name{text-decoration:none}",
		"a.history-name>.history-title{text-decoration:underline;text-decoration-thickness:1px;",
		"@media (min-width:701px){.history-head,.history>.task{min-width:940px}.history-pr-word{position:absolute;",
		"@media (max-width:700px){.history-head{display:none}",
		".history-head>*,.history>.task>*,.history-facts>*{min-width:0;overflow-wrap:anywhere}",
	} {
		if !strings.Contains(css, rule) {
			t.Errorf("factory-panel.css missing %q", rule)
		}
	}
	if prLabel(store.CycleOutcome{}) != "" {
		t.Error("a task without a PR must not get a PR label")
	}
}

func TestOpenTasksShareHistoryRowsOutsideTheFilter(t *testing.T) {
	running := cycleRun("r1", "cycle-open", 1, t0, store.StatusRunning)
	running.Stage, running.Slot = store.StageCoding, 1
	for mode, page := range historyPages(t, groupedSnapshot(t0.Add(time.Minute), []store.RunSummary{running})) {
		tasks := dashboardSection(t, page, "tasks")
		for _, unwanted := range []string{"data-group=", "data-order=", `id="history-list"`, `id="history-sort"`, "data-filter"} {
			if strings.Contains(tasks, unwanted) {
				t.Errorf("%s: open tasks must stay outside the filter and sorting, found %q: %s", mode, unwanted, tasks)
			}
		}
		requireAll(t, mode+" open tasks", tasks,
			`<div class="history">`, `<div class="history-head"><span class="label">Task</span>`, `<span class="label">Started</span>`,
			`<a class="history-name" href="#task=cycle-open" data-task-link="task:cycle-open"><span class="history-number">#7</span>`,
			`<span class="chip is-running"><span aria-hidden="true">●</span>running</span>`,
			`<span class="history-provider mono">claude</span>`,
		)
	}
}

func TestPRLabelsIgnoreTheCaseOfTheRepositoryName(t *testing.T) {
	const url = "https://github.com/Octo-Org/Widget-App/pull/480"
	run := cycleRun("r-1", "cycle-1", 1, slotAt(0), store.StatusSucceeded)
	run.Repository, run.PRURL = "octo-org/widget-app", url
	snap := groupedSnapshot(slotAt(60), []store.RunSummary{run})
	cycle := snap.Tasks.History[0]
	if len(cycle.PRs) != 1 || cycle.PRs[0].URL != url || cycle.PRs[0].Repository != "octo-org/widget-app" {
		t.Fatalf("PRs = %+v, want the recorded address %q", cycle.PRs, url)
	}
	link := `<a href="` + url + `" target="_blank" rel="noopener"><span class="history-pr-word">PR </span>#480</a>`
	for mode, page := range historyPages(t, snap) {
		requireAll(t, mode+" history row", taskRow(t, taskBlocks(t, dashboardSection(t, page, "history"))["cycle-1"]), link)
		requireAll(t, mode+" task page", taskPage(t, page, "cycle-1"), `<a class="mono" href="`+url+`" target="_blank" rel="noopener">PR #480 <span aria-hidden="true">↗</span></a>`)
		if strings.Contains(page, "octo-org/widget-app/pull/") {
			t.Errorf("%s: the page changes the case of a pull request address", mode)
		}
	}
	if got := prLabel(store.CycleOutcome{PRURL: "https://example.com/change/7"}); got != "https://example.com/change/7" {
		t.Errorf("label of an address without a number = %q", got)
	}
}

func TestHistoryRowsStateCoverageOnlyWhenIncomplete(t *testing.T) {
	cost := func(id string, metric store.Metric[float64]) store.CycleOutcome {
		c := historyCycle(id, store.TaskSucceeded, t0, t0.Add(time.Minute))
		c.Usage.CostUSD = metric
		return c
	}
	page := render(t, Input{Snapshot: historySnapshot(
		cost("c-complete", store.Metric[float64]{Total: ptr(0.5), Measured: 4, Eligible: 4}),
		cost("c-partial", store.Metric[float64]{Total: ptr(0.5), Measured: 2, Eligible: 4}),
		cost("c-unknown", store.Metric[float64]{Eligible: 4}),
	)})
	blocks := taskBlocks(t, dashboardSection(t, page, "history"))
	for id, want := range map[string]string{
		"c-complete": `<span class="complete" title="$0.5000, 4/4 measured">$0.50</span>`,
		"c-partial":  `<span class="partial" title="$0.5000">$0.50</span> <span class="cov">partial, 2/4 measured</span>`,
		"c-unknown":  `<span class="unknown">unknown</span> <span class="cov">0/4 measured</span>`,
	} {
		requireAll(t, id+" row", taskRow(t, blocks[id]), `<span class="history-cost mono num">`+want+`</span>`)
		if id == "c-complete" {
			requireAll(t, id+" task page", taskPage(t, page, id), `<span class="complete">$0.5000</span> <span class="cov">4/4 measured</span>`)
		}
	}
}

func TestShortTimesKeepTheFullTimeInTheTooltip(t *testing.T) {
	requireAll(t, "localize.js", pageAsset(t, "localize.js"),
		`if(t.hasAttribute("data-short")){`, "t.title=d.toLocaleString();", "t.textContent=shortText(d,new Date());",
		`if(date.getFullYear()!==today.getFullYear()){parts.year="numeric";}`)
}

func TestHistoryTitlesDropIssueTemplatePrefixes(t *testing.T) {
	templates, err := filepath.Glob(filepath.Join("..", "..", ".github", "ISSUE_TEMPLATE", "*.yml"))
	if err != nil {
		t.Fatal(err)
	}
	var prefixes []string
	for _, path := range templates {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if m := regexp.MustCompile(`(?m)^title: "([^"]+)"`).FindStringSubmatch(string(data)); m != nil {
			prefixes = append(prefixes, m[1])
		}
	}
	slices.Sort(prefixes)
	want := slices.Clone(panel.IssueTitlePrefixes)
	slices.Sort(want)
	if !slices.Equal(prefixes, want) {
		t.Errorf("issue template prefixes = %q, list strips %q", prefixes, want)
	}
	for title, shown := range map[string]string{
		"[Task]: Cache labels": "Cache labels", "[Feature]: Fleet hub": "Fleet hub", "[Bug]: Retry on 5xx": "Retry on 5xx",
		"[WIP] Draft": "[WIP] Draft", "[agy] limits": "[agy] limits", "[Task]: ": "[Task]: ", "[Task]:   ": "[Task]:   ",
		"Fix [Task]: prefix": "Fix [Task]: prefix", "": "",
	} {
		if got := panel.TaskTitle(title); got != shown {
			t.Errorf("panel.TaskTitle(%q) = %q, want %q", title, got, shown)
		}
	}
	cycle := historyCycle("c-prefixed", store.TaskSucceeded, t0, t0.Add(time.Minute))
	cycle.Title = "[Task]: Cache labels"
	for mode, page := range historyPages(t, historySnapshot(cycle)) {
		requireAll(t, mode+" row", taskRow(t, taskBlocks(t, dashboardSection(t, page, "history"))["c-prefixed"]), `<span class="history-title">Cache labels</span>`)
		requireAll(t, mode+" task page", taskPage(t, page, "c-prefixed"), `<span class="text-2">Cache labels</span></h2>`)
	}
}

func TestHistoryRowNames(t *testing.T) {
	inferred := historyCycle("c-inferred", store.TaskSucceeded, t0, t0.Add(4*time.Minute+12*time.Second))
	inferred.Inferred, inferred.Timing.ElapsedMS = true, (4*time.Minute + 12*time.Second).Milliseconds()
	page := render(t, Input{Snapshot: historySnapshot(inferred, store.CycleOutcome{IssueNumber: 8, Title: "No cycle", Status: store.TaskUnknown})})
	history := dashboardSection(t, page, "history")
	requireAll(t, "inferred row", history,
		`<span class="sr-only"> task page</span></a> <span class="cov">inferred</span></span>`,
		`<span class="history-elapsed mono num">4m 12s</span>`,
		`<span class="history-name"><span class="history-number">#8</span> <span class="history-title">No cycle</span></span></span>`,
		`<span class="history-elapsed mono num"><span class="fact-label">duration </span><span class="unknown">unknown</span></span>`)
	if strings.Contains(history, `href="#task="`) {
		t.Error("a row without a cycle must not link to a task page")
	}
	if strings.Index(history, `id="history-filter-all"`) > strings.Index(history, "Latest 2 of 2 finished tasks") {
		t.Error("the history caption belongs below the filters")
	}
}
