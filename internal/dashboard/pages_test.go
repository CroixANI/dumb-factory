package dashboard

import (
	"fmt"
	"regexp"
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

func TestSectionsShareOneDocument(t *testing.T) {
	_, pages := fullPages(t)
	contents := map[string][]string{
		"now":     {"attention", "active", "waiting", "limits", "today"},
		"history": {"tasks", "history", "releases"},
		"usage":   {"trend", "summary", "task-usage", "usage"},
	}
	for mode, page := range pages {
		if n := strings.Count(between(t, page, "</head>", "<script>"), "data-page="); n != len(contents) {
			t.Errorf("%s: %d sections, want %d", mode, n, len(contents))
		}
		for name, ids := range contents {
			body := dashboardPage(t, page, name)
			opening, _, _ := strings.Cut(body, ">")
			if hidden := strings.HasSuffix(opening, " hidden"); hidden != (name != "now") {
				t.Errorf("%s: without scripts only Now may be visible: %s", mode, opening)
			}
			if !strings.Contains(opening, `aria-labelledby="`+name+`-title"`) || !strings.Contains(body, `id="`+name+`-title" tabindex="-1">`) {
				t.Errorf("%s: section %s lacks a focusable heading that names it", mode, name)
			}
			for _, id := range ids {
				if strings.Count(page, `<section id="`+id+`"`) != 1 || !strings.Contains(body, `<section id="`+id+`"`) {
					t.Errorf("%s: block %s must appear once, in section %s", mode, id, name)
				}
			}
		}
		history := dashboardPage(t, page, "history")
		if indexOrFail(t, history, `id="task-counts"`) > indexOrFail(t, history, `role="tablist"`) {
			t.Errorf("%s: the distribution must stand above the history tabs", mode)
		}
		for _, removed := range []string{"page-links", "history-back", "releases-back", "Back to dashboard", `data-page="releases"`, `id="release-counts"`} {
			if strings.Contains(between(t, page, "</head>", "<script>"), removed) {
				t.Errorf("%s: replaced navigation %q is still rendered", mode, removed)
			}
		}
	}
}

func TestSectionNavigationStaysOutsideLiveUpdates(t *testing.T) {
	_, pages := fullPages(t)
	nav := `<nav class="seg sections" id="sections" aria-label="Sections">` +
		`<a class="btn" href="#view=now" data-section="now" data-page-link="now" aria-current="page"><span class="section-glyph" aria-hidden="true">◉</span>Now</a>` +
		`<a class="btn" href="#view=history" data-section="history" data-page-link="history"><span class="section-glyph" aria-hidden="true">≡</span>History</a>` +
		`<a class="btn" href="#view=usage" data-section="usage" data-page-link="usage"><span class="section-glyph" aria-hidden="true">▤</span>Usage</a></nav>`
	for mode, page := range pages {
		if strings.Count(page, `aria-label="Sections"`) != 1 || !strings.Contains(between(t, page, `<header class="fp-header">`, "</header>"), nav) {
			t.Errorf("%s: the header lacks the one section navigation", mode)
		}
	}
	requireAll(t, "pages.js", pageAsset(t, "pages.js"), `document.querySelectorAll("#sections [data-section]")`,
		`links[i].setAttribute("aria-current","page");`, `links[i].removeAttribute("aria-current");`)
	if strings.Contains(pageAsset(t, "live.js"), "sections") {
		t.Error("a live update must leave the section navigation alone")
	}
}

func TestHistoryTabs(t *testing.T) {
	_, pages := fullPages(t)
	for mode, page := range pages {
		history := dashboardPage(t, page, "history")
		requireAll(t, mode+" history tabs", history,
			`<div class="seg" role="tablist" aria-label="History view">`+
				`<button class="btn" type="button" role="tab" id="history-tab-tasks" data-history-tab="tasks" aria-controls="history-panel-tasks" aria-selected="true" tabindex="0">Tasks</button>`+
				`<button class="btn" type="button" role="tab" id="history-tab-releases" data-history-tab="releases" aria-controls="history-panel-releases" aria-selected="false" tabindex="-1">Release outcomes</button></div>`,
			`role="tabpanel" id="history-panel-tasks" data-history-panel="tasks" aria-labelledby="history-tab-tasks">`,
			`role="tabpanel" id="history-panel-releases" data-history-panel="releases" aria-labelledby="history-tab-releases" hidden>`,
		)
		last := -1
		for _, marker := range []string{`id="history-panel-tasks"`, `<section id="tasks">`, `<section id="history">`, `id="history-panel-releases"`, `<section id="releases"`} {
			at := indexOrFail(t, history, marker)
			if at < last {
				t.Errorf("%s: %s is in the wrong history panel", mode, marker)
			}
			last = at
		}
	}
	requireAll(t, "history.js", pageAsset(t, "history.js"), `applyTabs(root,"history",historyView.tab);`, `listenTabs("history",function(tab){`)
	requireAll(t, "tabs.js", pageAsset(t, "tabs.js"),
		`tabs[j].setAttribute("aria-selected",String(current));`, "tabs[j].tabIndex=current?0:-1;", "if(!known){return;}",
		`panels[k].hidden=panels[k].getAttribute("data-"+group+"-panel")!==selected;`,
		`if(key==="ArrowRight"){return (at+1)%count;}`, `if(key==="ArrowLeft"){return (at+count-1)%count;}`,
		`if(key==="Home"){return 0;}`, `if(key==="End"){return count-1;}`, "tabs[next].focus();",
		"if(tab){select(tab.getAttribute(attribute));}",
	)
}

func TestSectionsWithoutData(t *testing.T) {
	page := render(t, Input{Repository: "o/r"})
	history := dashboardSection(t, page, "history")
	if !strings.Contains(history, `<p class="empty">No finished tasks.</p>`) || strings.Contains(history, "history-pager") {
		t.Errorf("an empty history must show its empty state without a pager: %s", history)
	}
	if strings.Contains(page, `<section id="waiting"`) {
		t.Error("the waiting PR block must appear only when a PR waits")
	}
}

func TestPageScriptKeepsAddressAndOpener(t *testing.T) {
	script := pageAsset(t, "pages.js")
	requireAll(t, "pages.js", script,
		`var sectionNames=["now","history","usage"];`,
		`return new URLSearchParams(window.location.hash.slice(1));`,
		`if(name==="releases"){name="history";}`,
		"openedLink=null;\n    currentPage=readPage();", `window.addEventListener("hashchange",showPage);`,
		`return {name:sectionNames.indexOf(name)<0?"now":name,cycle:""};`,
		`try{window.history.replaceState({from:name},"");}catch(err){return;}`,
		`if(opened&&currentPage.name==="task"){rememberOpener(before.name);}`,
		`return state&&sectionNames.indexOf(state.from)>=0?state.from:"";`,
		`if(currentPage.name==="history"){readHistory();}`,
		`if(!opened||window.location.hash!=="#view=history"){readHistory();}`,
	)
	requireAll(t, "history.js", pageAsset(t, "history.js"),
		`historyView.tab=params.get("view")==="releases"||params.get("tab")==="releases"?"releases":"tasks";`,
		`if(readPage().name!=="history"){return;}`,
		`if(historyView.tab!=="tasks"){hash+="&tab="+historyView.tab;}`,
	)
	page := render(t, Input{Repository: "o/r", Snapshot: longHistory(3)})
	last := -1
	for _, name := range []string{"rail.js", "tabs.js", "history.js", "usage.js", "task.js", "pages.js"} {
		at := indexOrFail(t, page, pageAsset(t, name))
		if at < last {
			t.Errorf("%s must load after the scripts it uses", name)
		}
		last = at
	}
	live := pageAsset(t, "live.js")
	requireAll(t, "live.js", live, `if(keys[ds[i].getAttribute("data-key")]===true){ds[i].open=true;}`)
	if !strings.HasSuffix(live, "  setInterval(tick,1000);\n  schedule();\n") {
		t.Error("the live view must start its first poll")
	}
	replace := indexOrFail(t, live, `document.getElementById("view").replaceWith(next);`)
	for _, step := range []string{"keepExpanded(next);", "applyHistory(next);", "applyUsage(next);", "applyPage(next);"} {
		if indexOrFail(t, live, step) > replace {
			t.Errorf("a live update must run %q before the swap", step)
		}
	}
	requireAll(t, "rail reveal on return", script, `revealResetRails(document.querySelector('[data-page="'+currentPage.name+'"]'));`,
		"if(rails[i].scrollLeft===0){revealRail(rails[i]);}")
	requireAll(t, "scroll position per section", script, `window.addEventListener("popstate",function(){`,
		`pagePositions[currentPage.name]={origin:"",left:lastScroll.left,top:lastScroll.top};`)
}

func TestSectionBarOnNarrowScreens(t *testing.T) {
	_, narrow, ok := strings.Cut(pageAsset(t, "dashboard.css"), "@media (max-width:700px){\n")
	narrow, _, closed := strings.Cut(narrow, "\n}\n")
	if !ok || !closed {
		t.Fatal("dashboard.css lacks the narrow shell rules")
	}
	rules := map[string]string{}
	for _, m := range cssRule.FindAllStringSubmatch(narrow, -1) {
		rules[strings.TrimSpace(m[1])] = m[2]
	}
	for selector, declarations := range map[string][]string{
		".sections":                     {"position:fixed", "right:0", "bottom:0", "left:0", "env(safe-area-inset-bottom)", "background:var(--bg)"},
		".fp .sections a":               {"min-height:56px", "flex:1 1 0"},
		".fp .sections a[aria-current]": {"border-top-color:var(--text)", "font-weight:600"},
		".fp .sections a:focus-visible": {"outline-offset:-4px"},
		".container":                    {"padding-bottom:calc(56px + var(--s-6) + env(safe-area-inset-bottom))"},
		":root":                         {"scroll-padding-bottom:calc(56px + var(--s-4) + env(safe-area-inset-bottom))"},
		".section-glyph":                {"display:block"},
		".fp-header h1":                 {"overflow:hidden", "text-overflow:ellipsis", "white-space:nowrap"},
		".header-meta>.meta":            {"display:none"},
	} {
		for _, declaration := range declarations {
			if !strings.Contains(rules[selector], declaration) {
				t.Errorf("narrow rule %s{%s} lacks %q", selector, rules[selector], declaration)
			}
		}
	}
	if !strings.Contains(pageAsset(t, "dashboard.css"), ".section-glyph{display:none}") {
		t.Error("the glyphs belong to the bottom bar only")
	}
	for mode, page := range shellPages(t, "o/r", shellSnapshot(), nil) {
		if !strings.Contains(page, "viewport-fit=cover") {
			t.Errorf("%s: safe-area insets need viewport-fit=cover", mode)
		}
		footer := between(t, page, `<footer class="fp-footer" id="footer">`, "</footer>")
		if !strings.Contains(footer, `Last data change <time datetime="2026-12-18T10:29:00Z">`) || strings.Contains(footer, "Last check <span data-last-check>") != (mode == "live") {
			t.Errorf("%s: the footer must repeat the facts the narrow header hides: %s", mode, footer)
		}
	}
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
		`textContent=(first===last?first:first+"–"+last)+" of "+total;`,
		`hash+="&page="+historyView.page;`, `hash+="&status="+encodeURIComponent(historyView.filter);`, `hash+="&sort="+historyView.dir;`,
		`window.history.replaceState(window.history.state,"",hash)`,
	)
	requireAll(t, "factory-panel.css", pageAsset(t, "factory-panel.css"), ".pager{display:flex;flex-wrap:wrap;", `.btn[aria-disabled="true"]{`,
		"@media (max-width:700px){.pager>.cov{position:absolute;width:1px;height:1px;overflow:hidden;clip:rect(0 0 0 0)}}")
}

func TestHistoryLinksTakeTheirOwnSpaceOnNarrowScreens(t *testing.T) {
	narrow := between(t, pageAsset(t, "dashboard.css"), "@media (max-width:700px){\n.release-link>a", "\n}\n")
	requireAll(t, "narrow history rules", narrow,
		"{display:inline-flex;align-items:center;min-width:var(--target);min-height:var(--target)}",
		".history-sort{min-height:var(--target);")
	requireAll(t, "phone history links", pageAsset(t, "factory-panel.css"),
		".history-name{display:inline-flex;flex-direction:column;align-items:flex-start;max-width:100%;min-height:var(--target)}",
		".history-pr>a{white-space:nowrap;padding:8px 4px 22px;margin:0 -4px}")
	if regexp.MustCompile(`margin[a-z-]*:[^;}]*-\d`).MatchString(narrow) {
		t.Errorf("a negative margin lets one link cover another: %s", narrow)
	}
}

func TestHistoryRowsSpanTheScrolledWidth(t *testing.T) {
	requireAll(t, "factory-panel.css", pageAsset(t, "factory-panel.css"),
		".history{position:relative;", ".history-head,.history>.task{min-width:940px}")
}

func TestTinyScreensDropOnlySecondaryFacts(t *testing.T) {
	hidden := between(t, pageAsset(t, "dashboard.css"), "@media (max-width:340px){\n", "{display:none}\n}\n")
	requireAll(t, "tiny screen rules", hidden, "#history-list .history-provider", "#history-list .history-started", `.today-outcomes>[data-count="0"]`, ".limit:not(.limit-paused) .limit-status>.cov")
	for _, kept := range []string{".chip", ".no-data-yet", ".partial", "#attention", ".slot-wait", ".limit-next", ".limit-note", "[data-mode]", ".history-status", ".history-cost", "#history>", ".trend"} {
		if strings.Contains(hidden, kept) {
			t.Errorf("tiny screens hide %s", kept)
		}
	}
	_, pages := fullPages(t)
	for mode, page := range pages {
		row := between(t, page, `data-key="task:cycle-h"`, "\n</div>")
		attempts := between(t, taskPage(t, page, "cycle-h"), `data-run="h-2">`, "</details>")
		requireAll(t, mode+" row", row, `class="history-provider`, `class="history-started`)
		requireAll(t, mode+" task page run", attempts, "started <time", "<td>codex")
	}
}
