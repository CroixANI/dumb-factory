package dashboard

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/store"
)

func longHistory(n int) *store.Snapshot {
	var cycles []store.CycleOutcome
	for i := n; i > 0; i-- {
		status := store.TaskSucceeded
		if i%2 == 0 {
			status = store.TaskFailed
		}
		at := t0.Add(time.Duration(i) * time.Hour)
		cycles = append(cycles, historyCycle(fmt.Sprintf("c-%d", i), status, at, at))
	}
	return historySnapshot(cycles...)
}

func TestHistoryAndReleasesLiveOnTheirOwnPages(t *testing.T) {
	_, pages := fullPages(t)
	for mode, page := range pages {
		requireAll(t, mode, page,
			`<section id="history" data-page="history" hidden>`,
			`<section id="releases" data-state="current" data-page="releases" hidden>`,
		)
		links := between(t, page, `<nav class="page-links" id="page-links" aria-label="Dashboard pages">`, "</nav>")
		requireAll(t, mode+" page links", links,
			`<a class="btn" href="#view=history" data-page-link="history">Task history <span class="cov">2 finished</span></a>`,
			`<a class="btn" href="#view=releases" data-page-link="releases">Release outcomes <span class="cov">4 versions</span></a>`,
		)
		requireAll(t, mode+" history page", dashboardSection(t, page, "history"),
			`<a class="btn" href="#" id="history-back" data-back>← Back to dashboard</a>`, `<h2 tabindex="-1">Task history</h2>`)
		requireAll(t, mode+" releases page", dashboardSection(t, page, "releases"),
			`<a class="btn" href="#" id="releases-back" data-back>← Back to dashboard</a>`, `<h2 tabindex="-1">Release outcomes</h2>`)
		for _, id := range []string{"providers", "active", "waiting", "summary", "tasks", "usage"} {
			if !strings.Contains(page, `<section id="`+id+`">`) {
				t.Errorf("%s: %s must stay visible on the main page", mode, id)
			}
		}
		if n := strings.Count(page, "data-page="); n != 2 {
			t.Errorf("%s: %d separate pages, want 2", mode, n)
		}
	}
	requireAll(t, "dashboard.css", pageAsset(t, "dashboard.css"),
		`#view[data-view="history"]>:is(section,nav):not(#history)`,
		`#view[data-view="releases"]>:is(section,nav):not(#releases){display:none}`)
}

func TestPageLinksWithoutData(t *testing.T) {
	page := render(t, Input{Repository: "o/r"})
	links := between(t, page, `<nav class="page-links"`, "</nav>")
	requireAll(t, "empty page links", links, `<span class="cov">0 finished</span>`, `<span class="cov">unknown</span>`)
	history := dashboardSection(t, page, "history")
	if !strings.Contains(history, `<p class="empty">No finished tasks.</p>`) || strings.Contains(history, "history-pager") {
		t.Errorf("an empty history must show its empty state without a pager: %s", history)
	}
}

func TestPageScriptKeepsAddressAndOpener(t *testing.T) {
	script := pageAsset(t, "pages.js")
	requireAll(t, "pages.js", script,
		`new URLSearchParams(window.location.hash.slice(1)).get("view")`,
		`name==="history"||name==="releases"?name:"dashboard"`,
		`try{window.history.replaceState({from:name},"");}catch(err){return;}`, "if(opened){rememberOpener(before.name);}",
		`return state&&typeof state.from==="string"?state.from:"";`,
		`window.location.hash=""`,
		`if(currentPage.name==="history"){readHistory();}`,
	)
	page := render(t, Input{Repository: "o/r", Snapshot: longHistory(3)})
	last := -1
	for _, name := range []string{"rail.js", "history.js", "task.js", "pages.js"} {
		at := indexOrFail(t, page, pageAsset(t, name))
		if at < last {
			t.Errorf("%s must load after the scripts it uses", name)
		}
		last = at
	}
	live := pageAsset(t, "live.js")
	if indexOrFail(t, live, "applyPage(next);") > indexOrFail(t, live, `document.getElementById("view").replaceWith(next);`) {
		t.Error("a live update must select the open page before the swap")
	}
	requireAll(t, "rail reveal on return", script, `currentPage.name==="dashboard"&&before.name!=="dashboard"`,
		"if(rails[i].scrollLeft===0){revealRail(rails[i]);}")
}

func TestHistoryPagination(t *testing.T) {
	for mode, page := range historyPages(t, longHistory(23)) {
		history := dashboardSection(t, page, "history")
		requireAll(t, mode+" history", history,
			"Latest 23 of 23 finished tasks, 10 per page.",
			`<div class="history" id="history-list" data-page-size="10">`,
			`<nav class="pager" id="history-pager" aria-label="Task history pages">`,
			`<button class="btn" type="button" id="history-prev" data-history-step="-1" aria-disabled="true">← Previous</button>`,
			`<span class="cov" id="history-position" role="status"></span>`,
			`<button class="btn" type="button" id="history-next" data-history-step="1" aria-disabled="true">Next →</button>`,
		)
		if n := len(taskBlocks(t, history)); n != 23 {
			t.Errorf("%s: rows = %d, the whole history must be available to the filter and sorting", mode, n)
		}
	}
	script := pageAsset(t, "history.js")
	order := -1
	for _, step := range []string{
		"entries.sort(compareHistory);", "var matching=entries.filter(",
		"pages=Math.max(1,Math.ceil(matching.length/size));", "historyView.page=Math.min(historyView.page,pages);",
		"matching.slice((historyView.page-1)*size,historyView.page*size);", "writeHistory();",
	} {
		at := strings.LastIndex(script, step)
		if at < 0 || at < order {
			t.Errorf("%q is missing or out of order: sort and filter the whole history before slicing a page", step)
		}
		order = at
	}
	requireAll(t, "history.js", script,
		`historyView.page=page>0?page:1;`, `if(!known){historyView.filter="all";}`,
		`historyView.page+=historyNumber(control,"data-history-step");`, "historyView.page=1;",
		`pager.hidden=total===0;`, "if(total===0){",
		`hash+="&page="+historyView.page;`, `hash+="&status="+encodeURIComponent(historyView.filter);`, `hash+="&sort="+historyView.dir;`,
		`window.history.replaceState(window.history.state,"",hash)`,
	)
	requireAll(t, "factory-panel.css", pageAsset(t, "factory-panel.css"), ".pager{display:flex;flex-wrap:wrap;", ".page-links{display:flex;flex-wrap:wrap;", `.btn[aria-disabled="true"]{`)
}
