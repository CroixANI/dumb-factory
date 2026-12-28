package dashboard

import (
	"regexp"
	"strings"
	"testing"

	"dumb-factory/internal/store"
)

func TestHistoryTitleSharesARowWithTheTabs(t *testing.T) {
	_, pages := fullPages(t)
	for mode, page := range pages {
		history := dashboardPage(t, page, "history")
		requireAll(t, mode+" history head", history,
			`aria-labelledby="history-title"`,
			`<div class="section-head"><h2 class="page-title" id="history-title" tabindex="-1">History</h2><div class="seg" role="tablist" aria-label="History view"><button`,
			`tabindex="-1">Release outcomes</button></div></div>`,
		)
		head := indexOrFail(t, history, `<div class="section-head">`)
		if indexOrFail(t, history, `id="release-distribution"`) > head || head > indexOrFail(t, history, `id="history-panel-tasks"`) {
			t.Errorf("%s: the title and tabs must stand between the distributions and the panels", mode)
		}
		headings := regexp.MustCompile(`<h2[^>]*>([^<]*)`).FindAllStringSubmatch(history, -1)
		var names []string
		for _, h := range headings {
			names = append(names, h[1])
		}
		if got, want := strings.Join(names, ","), "Task outcomes,Release outcomes,History"; got != want {
			t.Errorf("%s: history headings = %q, want %q", mode, got, want)
		}
	}
	css := pageAsset(t, "dashboard.css")
	requireAll(t, "dashboard.css", css,
		`[data-page="history"] .section-head{display:flex;flex-wrap:wrap;gap:var(--s-2) var(--s-3);align-items:center;justify-content:space-between}`,
		".fp .distribution-head>h2{margin:0;font:500 var(--fs-label)/1.5 var(--font-mono)}",
	)
	requireAll(t, "focus on opening History", pageAsset(t, "pages.js"),
		`target=pages[i].querySelector(".page-title")`, `targets[i].focus({preventScroll:true});`)
}

func TestHistoryHidesRedundantCaptions(t *testing.T) {
	_, pages := fullPages(t)
	for mode, page := range pages {
		history := dashboardSection(t, page, "history")
		requireAll(t, mode+" finished tasks", history,
			`<h3 class="sr-only">Finished tasks</h3>`,
			`<span class="sr-only" id="history-order" role="status" data-order-none="Latest update first"`,
			`aria-describedby="history-order"`, `<span class="sort-arrow" aria-hidden="true"></span>`,
			`<div class="seg" role="group" aria-label="Filter by status">`, "finished tasks, 10 per page.",
		)
		if strings.Contains(history, "<h3>Finished tasks</h3>") || strings.Count(history, ">Latest update first<") != 1 {
			t.Errorf("%s: a removed caption is still visible: %s", mode, history)
		}
	}
}

func TestDistributionTotalsStayForScreenReadersOnly(t *testing.T) {
	_, pages := fullPages(t)
	for mode, page := range pages {
		requireAll(t, mode+" task total", countCard(t, page, "task-counts"),
			` data-total="5">`, `<p class="distribution-total sr-only" id="task-total" data-finished="`, `" data-open="`, "</strong> tasks · ")
		requireAll(t, mode+" release total", releaseDistributionCard(t, page),
			`<p class="distribution-total sr-only"><strong>4</strong> releases</p>`, `<div class="runbar" aria-hidden="true">`, `<div class="legend">`)
	}
	for name, snap := range map[string]*store.Snapshot{
		"unavailable": releaseSnapshot(nil),
		"stale":       releaseSnapshot(releaseOutcomes(staleObservation())),
		"empty":       versionsSnapshot(t0, store.ReleaseCounts{}),
	} {
		for mode, page := range liveAndOffline(t, snap) {
			card := releaseDistributionCard(t, page)
			visible := regexp.MustCompile(`<p class="(empty|cov partial distribution-stale)">`)
			if !visible.MatchString(card) {
				t.Errorf("%s %s: the card state is not visible: %s", name, mode, card)
			}
		}
	}
}

func TestPhoneHistoryDropsTheSortControlAndUntitledGap(t *testing.T) {
	panel := pageAsset(t, "factory-panel.css")
	_, narrow, ok := strings.Cut(panel, "@media (max-width:700px){.history-head{display:none}")
	narrow, _, closed := strings.Cut(narrow, "\n")
	if !ok || !closed {
		t.Fatal("factory-panel.css must hide the whole history head on phones")
	}
	requireAll(t, "phone history rows", narrow,
		"min-height:var(--target)}.history-name:not(:has(>.history-title)){padding:10px 0;margin:-10px 0}",
		".history-number{min-width:var(--target);min-height:24px;")
	for _, name := range []string{"factory-panel.css", "dashboard.css"} {
		if strings.Contains(pageAsset(t, name), ".history-sort{min-height") || strings.Contains(pageAsset(t, name), ".history-sort-cell{display") {
			t.Errorf("%s: the phone head must not bring the sort button back", name)
		}
	}
	requireAll(t, "sort address", pageAsset(t, "history.js"),
		`dir=params.get("sort")`, `historyView.dir=dir==="asc"||dir==="desc"?dir:"";`, "entries.sort(compareHistory);")
}
