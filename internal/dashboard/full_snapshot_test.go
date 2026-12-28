package dashboard

import (
	"html"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"

	"dumb-factory/internal/store"
)

const (
	fullSlots     = 3
	fullWaitingPR = "https://github.com/o/r/pull/43"
)

func fullWaitingRun() store.RunSummary {
	r := slotArchiveRun()
	r.RunID, r.CycleID, r.PRURL = "archive-w", "cycle-archive-w", fullWaitingPR
	for i := range r.DeliveryMilestones {
		r.DeliveryMilestones[i].PRURL, r.DeliveryMilestones[i].PR = fullWaitingPR, 43
	}
	r.Slot = 2
	r.SlotTransitions = []store.SlotTransition{{Time: slotAt(0), Slot: 2}, {Time: slotAt(7), Slot: 0}}
	return r
}

func fullHistoryRuns() []store.RunSummary {
	retried := cycleRun("h-1", "cycle-h", 1, slotAt(-120), store.StatusFailed)
	merged := cycleRun("h-2", "cycle-h", 2, slotAt(-110), store.StatusSucceeded)
	merged.Stage, merged.PRURL = store.StageCompleted, "https://github.com/o/r/pull/40"
	merged.Steps[0].Status, merged.Steps[0].Provider, merged.Steps[0].Model = "success", "codex", "gpt-5"
	failed := cycleRun("f-1", "cycle-f", 1, slotAt(-90), store.StatusFailed)
	failed.IssueNumber, failed.Steps[0].CostUSD = 8, nil
	escalated := cycleRun("e-1", "cycle-e", 1, slotAt(-80), store.StatusEscalated)
	escalated.IssueNumber, escalated.Stage, escalated.Steps[0].CostUSD = 9, store.StageEscalated, nil
	return []store.RunSummary{retried, merged, failed, escalated}
}

func fullSnapshot() (*store.Snapshot, []ProviderPause) {
	runs := append([]store.RunSummary{reviewedRun(), fullWaitingRun()}, fullHistoryRuns()...)
	snap := groupedSnapshot(slotAt(60), runs)
	snap.UpdatedAt = slotAt(59)
	snap.Releases = releaseOutcomes(releaseObservation())
	for i, v := range snap.Releases.Versions {
		if v.Tag == "release/0.0.4" {
			snap.Releases.Versions[i].Milestone = &store.ReleaseMilestone{Number: 4, Title: v.Tag, URL: "https://github.com/o/r/milestone/4"}
			snap.Releases.Versions[i].PullRequests = []store.ReleasePullRequest{{Number: 40, URL: "https://github.com/o/r/pull/40", MergedAt: *minutes(20)}}
		}
	}
	observed := slotAt(50)
	snap.Availability = []store.ProviderAvailability{
		{Provider: "claude", Status: store.ProviderAvailable, ObservedAt: &observed, Slots: []int{}, Cycles: []string{}},
		{Provider: "codex", Status: store.ProviderPaused, Reason: "usage_limit", ReasonCode: store.PauseReasonQuota, ObservedAt: &observed, Slots: []int{1}, Cycles: []string{"cycle-7"}},
		{Provider: "gemini", Status: store.ProviderUnknown, Slots: []int{}, Cycles: []string{}},
	}
	snap.ProviderLimits = []store.ProviderLimits{
		{Provider: "antigravity", Group: "claude-gpt", Label: "Claude/GPT", ObservedAt: slotAt(55), Windows: limitPair(100, slotAt(64), 50, slotAt(4000))},
		{Provider: "antigravity", Group: "gemini", Label: "Gemini", ObservedAt: slotAt(55), Windows: limitPair(12, slotAt(200), 0, slotAt(4000))},
		{Provider: "claude", ObservedAt: slotAt(60), Windows: limitPair(72, slotAt(237), 40, slotAt(4000))},
	}
	pauses := []ProviderPause{{
		Provider: "codex", Paused: true, Reason: "usage_limit", ObservedAt: slotAt(55), NextAttempt: slotAt(115), Slots: []int{1},
	}}
	return snap, pauses
}

func fullPages(t *testing.T) (*store.Snapshot, map[string]string) {
	t.Helper()
	snap, pauses := fullSnapshot()
	server := NewServer(ServerOptions{Repository: "o/r", Slots: fullSlots})
	server.Publish(snap)
	server.SetProviders(pauses)
	return snap, map[string]string{
		"offline": render(t, Input{Repository: "o/r", Slots: fullSlots, Snapshot: snap, Providers: pauses}),
		"live":    liveResponse(t, server, "/"),
	}
}

func fullCycles(snap *store.Snapshot) []string {
	var ids []string
	for _, group := range [][]store.CycleOutcome{snap.Tasks.Active, snap.Tasks.Waiting, snap.Tasks.History} {
		for _, c := range group {
			ids = append(ids, c.CycleID)
		}
	}
	return ids
}

func sharedFooter(t *testing.T, page string) string {
	t.Helper()
	footer := between(t, page, `<footer class="fp-footer" id="footer">`, "</footer>")
	footer = strings.Replace(footer, `<p class="muted" id="snapshot">`+between(t, footer, `<p class="muted" id="snapshot">`, "</p>")+"</p>", "", 1)
	return strings.Replace(footer, " · Last check <span data-last-check>at page load</span>", "", 1)
}

func withoutTaskView(t *testing.T, page string) string {
	t.Helper()
	start := indexOrFail(t, page, `<section id="task-view"`)
	end := strings.Index(page[start:], "\n</section>")
	if end < 0 {
		t.Fatal("unterminated task view")
	}
	return page[:start] + page[start+end:]
}

func TestFullSnapshotFixtureCoversEveryWorkState(t *testing.T) {
	snap, _ := fullSnapshot()
	if len(snap.Active) != 1 || len(snap.Waiting) != 1 || len(snap.Recent) != 4 {
		t.Fatalf("runs: %d active, %d waiting, %d recent", len(snap.Active), len(snap.Waiting), len(snap.Recent))
	}
	if len(snap.Tasks.Active) != 1 || len(snap.Tasks.Waiting) != 1 || len(snap.Tasks.History) != 3 {
		t.Fatalf("tasks: %d active, %d waiting, %d history", len(snap.Tasks.Active), len(snap.Tasks.Waiting), len(snap.Tasks.History))
	}
	statuses := map[store.TaskStatus]bool{}
	for _, c := range snap.Tasks.History {
		statuses[c.Status] = true
	}
	if !statuses[store.TaskFailed] || !statuses[store.TaskEscalated] || len(statuses) < 3 {
		t.Errorf("history needs a failed and another outcome: %v", statuses)
	}
	if snap.Releases == nil || len(snap.Releases.Versions) == 0 || len(snap.Releases.Unassigned) == 0 {
		t.Fatalf("releases = %+v", snap.Releases)
	}
}

func TestBothViewsRenderEveryBlockFromOneFullSnapshot(t *testing.T) {
	snap, pages := fullPages(t)
	cycles := fullCycles(snap)
	for mode, page := range pages {
		header := between(t, page, `<header class="fp-header">`, "</header>")
		requireAll(t, mode+" header", header, "<h1>o/r</h1>", `data-mode=`, `<div class="meta" id="data-change" data-updated="2026-12-18T09:59:00Z">`)
		requireAll(t, mode+" snapshot", page, `<p class="muted" id="snapshot">`, `<time datetime="2026-12-18T10:00:00Z">2026-12-18 10:00:00 UTC</time>`)

		attention := dashboardSection(t, page, "attention")
		requireAll(t, mode+" attention", attention, `<a class="mono" href="#task=cycle-7" data-task-link="attention:slot:1:cycle-7">#7</a> waiting on codex`,
			`<span class="mono">claude</span> 5h at 72% · <span class="attention-time">limit ~<time datetime="2026-12-18T10:47:50Z"`)
		if n := strings.Count(attention, "<li "); n != 2 {
			t.Errorf("%s: attention entries = %d, want 2", mode, n)
		}

		limits := dashboardSection(t, page, "limits")
		requireAll(t, mode+" limits", limits,
			`data-provider="antigravity" data-group="claude-gpt" data-status="unknown">`, `data-provider="antigravity" data-group="gemini" data-status="unknown">`,
			`data-provider="codex" data-status="paused" data-reason="quota" data-retry-at="2026-12-18T10:55:00Z">`,
			`<span class="mono">affected slots: 1</span> · <span class="mono">affected cycles: cycle-7</span>`,
			`data-provider="claude" data-status="available">`,
			`data-provider="gemini" data-status="unknown">`,
		)
		if rows, paused := strings.Count(limits, "<li "), pausedRows(limits); rows != 5 || paused != 1 {
			t.Errorf("%s: %d limit rows with %d paused, want 5 with 1", mode, rows, paused)
		}
		requireAll(t, mode+" today", dashboardSection(t, page, "today"), `2026-12-18 UTC</span>`, `data-page-link="today-usage"`, `id="today-runs"`, `id="today-tokens"`)

		active := dashboardSection(t, page, "active")
		if n := strings.Count(active, `<article class="slot`); n != fullSlots {
			t.Errorf("%s: slot cards = %d, want %d", mode, n, fullSlots)
		}
		requireAll(t, mode+" active", active,
			`data-slot="1" data-state="waiting" data-cycle="cycle-7"`, `data-rail="slot:1:cycle-7"`,
			`data-slot="2" data-state="free"`, `data-slot="3" data-state="free"`,
			`data-task-link="slot:1:cycle-7"`, `<span class="rail-count">×2</span>`, `<strong class="slots-busy">1 / 3</strong>`,
		)
		for _, slot := range []int{2, 3} {
			requireAll(t, mode+" free slot", slotArticle(t, active, slot), "Free. Picks up the next labeled issue.")
		}

		waiting := dashboardSection(t, page, "waiting")
		requireAll(t, mode+" waiting", waiting,
			`<article class="slot is-waiting waiting-pr" data-cycle="cycle-archive-w" data-run="archive-w">`,
			"1 PR waiting for merge.", `<a href="`+fullWaitingPR+`">`, `data-rail="waiting:cycle-archive-w"`, `data-task-link="waiting:cycle-archive-w"`,
		)

		summary := dashboardSection(t, page, "summary")
		requireAll(t, mode+" summary", summary,
			`<div class="stat" id="run-counts"><span class="label">Physical runs</span><span class="stat-value">6</span>`,
		)
		for _, moved := range []string{"Active slots", "Release versions", `id="task-counts"`} {
			if strings.Contains(summary, moved) {
				t.Errorf("%s: usage totals repeat %q", mode, moved)
			}
		}
		requireAll(t, mode+" task distribution", countCard(t, page, "task-counts"),
			` data-total="5">`, `<strong>5</strong> tasks · 3 finished · 2 open</p>`, `<div class="runbar" aria-hidden="true">`)

		tasks := dashboardSection(t, page, "tasks")
		requireAll(t, mode+" open tasks", tasks, "<h4>In progress</h4>", "<h4>Waiting for merge</h4>",
			`data-key="task:cycle-7"`, `data-key="task:cycle-archive-w"`)
		requireAll(t, mode+" task usage", dashboardSection(t, page, "task-usage"), "<tr><td>All tasks</td>", "<tr><td>Attributed to PRs</td>", "<tr><td>Unattributed</td>")

		history := dashboardSection(t, page, "history")
		requireAll(t, mode+" history", history, `<div class="history" id="history-list" data-page-size="10">`, `id="history-pager"`, `id="history-sort"`,
			`data-filter="all"`, `data-filter="succeeded"`, `data-filter="failed"`, `data-filter="other"`,
			`data-key="task:cycle-e" data-cycle="cycle-e" data-group="other"`,
			`data-key="task:cycle-h" data-cycle="cycle-h"`, `data-key="task:cycle-f" data-cycle="cycle-f"`)
		requireAll(t, mode+" retried task page", taskPage(t, page, "cycle-h"), `data-run="h-1">`, `data-run="h-2">`)

		releases := section(t, page, "releases")
		requireAll(t, mode+" releases", releases, `<section id="releases" data-state="current">`, `<p class="cov" id="release-state">Observed at`,
			`<div class="stats release-stats" id="release-tiles">`, `<div class="release-list" id="release-list">`,
			`data-key="release:release/0.0.2"`, `<span class="chip is-recovered"><span aria-hidden="true">↻</span>recovered</span>`,
			`data-key="release-unassigned"`, `id="release-recent"`, `data-release-count="escalated"`,
			`<a href="https://github.com/o/r/milestone/4" title="release/0.0.4">milestone 4</a>`,
			`1 PR merged: <a href="https://github.com/o/r/pull/40">#40</a>`, "15m from first merge",
			`0 PRs merged · milestone 0 · 0m from first merge `+uncollectedLabel)
		requireAll(t, mode+" release distribution", countCard(t, page, "release-distribution"), ` data-total="4">`, "0 escalated "+uncollectedLabel)

		requireAll(t, mode+" trend", dashboardSection(t, page, "trend"), `data-trend-panel="cost"`, `data-trend-panel="tokens"`, `data-day="2026-12-12"`, `data-day="2026-12-18"`)

		usage := dashboardSection(t, page, "usage")
		for _, key := range []string{"provider", "model", "role"} {
			panel := usagePanel(t, usage, key)
			if strings.Count(panel, "<li data-usage-key=") < 2 {
				t.Errorf("%s: usage tab %s has fewer than two rows", mode, key)
			}
		}
		requireAll(t, mode+" usage", usage, `aria-selected="true"`, `<li data-usage-key="claude">`, `<li data-usage-key="codex">`)

		taskView := taskSection(t, page)
		if n := strings.Count(taskView, `<article class="task-page"`); n != len(cycles) {
			t.Errorf("%s: task pages = %d, want %d", mode, n, len(cycles))
		}
		for _, cycle := range cycles {
			body := taskPage(t, page, cycle)
			for _, block := range []string{"summary", "totals", "reviews", "timeline"} {
				if !strings.Contains(body, `data-task-block="`+block+`"`) {
					t.Errorf("%s: task page %s lacks the %s block", mode, cycle, block)
				}
			}
		}
		reviewed := taskPage(t, page, "cycle-7")
		requireAll(t, mode+" reviewed task page", reviewed, `data-rail="page:cycle-7"`, `<tr class="transition"`, "data-loop",
			`<li class="task-tile" data-review-round="1" data-outcome="changes_requested">`,
			`<li class="task-tile" data-review-round="2"`, `data-result="running" data-active>`)
		requireAll(t, mode+" task view", taskView, `data-back`, `id="task-missing"`)

		footer := between(t, page, `<footer class="fp-footer" id="footer">`, "</footer>")
		requireAll(t, mode+" footer", footer, `id="snapshot"`, `<p>Last data change <time datetime="2026-12-18T09:59:00Z">`, "Telemetry: 0 dropped updates · 0 storage errors")

		dashboard := withoutTaskView(t, page)
		for _, empty := range []string{
			"No configured provider", "No active runs.", "No open tasks.", "No finished tasks.",
			"No tasks recorded yet.", "No release versions observed.", "No steps recorded.", "Release data unavailable",
		} {
			if strings.Contains(dashboard, empty) {
				t.Errorf("%s: full snapshot shows the empty state %q", mode, empty)
			}
		}
	}
}

func TestUncollectedDataIsLabelledInEverySectionUntilItArrives(t *testing.T) {
	uncollected := func(page string) map[string]int {
		return map[string]int{
			"limits":       strings.Count(dashboardSection(t, page, "limits"), uncollectedLabel),
			"distribution": strings.Count(countCard(t, page, "release-distribution"), uncollectedLabel),
			"releases":     strings.Count(section(t, page, "releases"), uncollectedLabel),
			"usage":        strings.Count(dashboardPage(t, page, "usage"), uncollectedLabel),
		}
	}
	_, pages := fullPages(t)
	for mode, page := range pages {
		for name, labels := range uncollected(page) {
			if labels == 0 && name != "usage" {
				t.Errorf("%s: %s hides that its data is not collected", mode, name)
			}
		}
	}
	snap, pauses := fullSnapshot()
	for _, provider := range []string{"codex", "gemini"} {
		snap.ProviderLimits = append(snap.ProviderLimits, store.ProviderLimits{Provider: provider, ObservedAt: slotAt(60), Windows: limitPair(5, slotAt(237), 1, slotAt(4000))})
	}
	escalated := 0
	snap.Releases.Counts.Escalated = &escalated
	for i := range snap.Releases.Versions {
		v := &snap.Releases.Versions[i]
		v.Milestone = &store.ReleaseMilestone{Number: 4, Title: v.Tag, URL: "https://github.com/o/r/milestone/4"}
		v.PullRequests = []store.ReleasePullRequest{{Number: 40, URL: "https://github.com/o/r/pull/40", MergedAt: *minutes(20)}}
	}
	snap.Aggregates.Last7Days = &store.UsageWindow{
		From: "2026-12-12", To: "2026-12-18", ByProvider: snap.Aggregates.ByProvider, ByModel: snap.Aggregates.ByModel, ByRole: snap.Aggregates.ByRole,
	}
	for mode, page := range pausedPages(t, fullSlots, snap, pauses) {
		for name, labels := range uncollected(page) {
			if labels != 0 {
				t.Errorf("%s: %s labels collected data as missing %d times", mode, name, labels)
			}
		}
		if strings.Contains(withoutTaskView(t, page), `class="no-data-yet"`) {
			t.Errorf("%s: a block outside the known gaps lacks collected data", mode)
		}
		requireAll(t, mode+" usage", dashboardSection(t, page, "usage"), `<h3>Breakdown <span class="period">last 7 days, Dec 12 – Dec 18 UTC</span></h3>`)
	}
}

func TestBothViewsShareBlocksFromOneFullSnapshot(t *testing.T) {
	_, pages := fullPages(t)
	offline, live := pages["offline"], pages["live"]
	for _, id := range []string{"waiting", "today", "summary", "tasks", "history", "task-usage", "usage", "trend"} {
		if dashboardSection(t, offline, id) != dashboardSection(t, live, id) {
			t.Errorf("block %s differs between the views", id)
		}
	}
	if section(t, offline, "releases") != section(t, live, "releases") {
		t.Error("release outcomes differ between the views")
	}
	if taskSection(t, offline) != taskSection(t, live) {
		t.Error("task pages differ between the views")
	}
	if sharedFooter(t, offline) != sharedFooter(t, live) {
		t.Error("footer differs between the views")
	}
	offlinePause := dashboardSection(t, offline, "limits")
	livePause := dashboardSection(t, live, "limits")
	for _, id := range []string{"attention", "active", "limits"} {
		if ticker.ReplaceAllString(dashboardSection(t, live, id), "") != dashboardSection(t, offline, id) {
			t.Errorf("block %s differs between the views beyond the countdown", id)
		}
	}
	if strings.Contains(offlinePause, "data-deadline") || !strings.Contains(livePause, `data-deadline="2026-12-18T10:55:00Z"`) {
		t.Error("only the live view may count down to the next attempt")
	}
	absolute := `Next attempt at <time datetime="2026-12-18T10:55:00Z">2026-12-18 10:55:00 UTC</time>`
	if !strings.Contains(offlinePause, absolute) || !strings.Contains(livePause, absolute) {
		t.Error("both views must show the absolute retry time")
	}
}

var (
	externalAssets = []*regexp.Regexp{
		regexp.MustCompile(`(?i)<script[^>]*\ssrc=`),
		regexp.MustCompile(`(?i)<link\b[^>]*rel="stylesheet"`),
		regexp.MustCompile(`(?i)<(?:img|iframe|object|embed|audio|video|source)\b`),
		regexp.MustCompile(`(?i)@import|@font-face|url\(`),
	}
	linkTag        = regexp.MustCompile(`<link\b[^>]*>`)
	remoteURL      = regexp.MustCompile(`https?://[^"<\s]+`)
	requestTarget  = regexp.MustCompile(`fetch\(([^,)]+)`)
	cssClass       = regexp.MustCompile(`\.([A-Za-z][A-Za-z0-9_-]*)`)
	classAttribute = regexp.MustCompile(`class="([^"]*)"`)
	stateClass     = regexp.MustCompile(`^(?:is|stage|fill|share)-`)
	forcedTheme    = regexp.MustCompile(`<[a-z]+\b[^>]*\sdata-theme=`)
	statusChip     = regexp.MustCompile(`<span class="chip is-([a-z_-]+)"><span aria-hidden="true">([^<]*)</span>([^<]*)</span>`)
	railStage      = regexp.MustCompile(`<li class="rail-stage stage-([a-z]+)"[^>]*><span aria-hidden="true">([^<]+)</span>[^<]+(?:<span class="rail-count">[^<]+</span>)?<span class="sr-only"> ([a-z]+)</span></li>`)
)

func selfContainmentProblems(page string, live bool) []string {
	var problems []string
	text := html.UnescapeString(page)
	for _, bad := range externalAssets {
		if bad.MatchString(text) {
			problems = append(problems, "external asset "+bad.String())
		}
	}
	links := linkTag.FindAllString(text, -1)
	if len(links) != 1 || !strings.Contains(links[0], `rel="icon" type="image/svg+xml" href="data:image/svg+xml;base64,`) {
		problems = append(problems, "links other than the embedded favicon")
	}
	for _, m := range remoteURL.FindAllString(text, -1) {
		if !strings.HasPrefix(m, "https://github.com/o/r/") {
			problems = append(problems, "remote URL "+m)
		}
	}
	if strings.Count(page, "<script") != 2 || strings.Count(page, "<style>") != 1 {
		problems = append(problems, "not exactly two inline scripts and one inline style")
	}
	if !live {
		for _, hook := range []string{"fetch(", "XMLHttpRequest", "setInterval", "setTimeout", "data-deadline", "data-live"} {
			if strings.Contains(page, hook) {
				problems = append(problems, "offline live hook "+hook)
			}
		}
		return problems
	}
	requests := requestTarget.FindAllStringSubmatch(page, -1)
	if len(requests) == 0 {
		problems = append(problems, "live page does not poll")
	}
	for _, r := range requests {
		if r[1] != `"api/status"` && r[1] != `"./"` {
			problems = append(problems, "request to "+r[1])
		}
	}
	return problems
}

func themeProblems(page, css string) []string {
	var problems []string
	if !strings.Contains(page, "<html lang=\"en\">\n") || forcedTheme.MatchString(page) {
		problems = append(problems, "forced theme")
	}
	_, after, found := strings.Cut(page, "<style>\n")
	style, _, closed := strings.Cut(after, "</style>")
	if !found || !closed || style != css {
		problems = append(problems, "inline styles differ from the embedded assets")
	}
	dark, light, system := strings.Index(style, darkTokens), strings.Index(style, lightTokens), strings.Index(style, systemLight)
	if dark < 0 || light < dark || system < light {
		problems = append(problems, "theme selectors missing or out of order")
	}
	defined := map[string]bool{}
	for _, m := range cssClass.FindAllStringSubmatch(css, -1) {
		defined[m[1]] = true
	}
	seen := map[string]bool{}
	for _, m := range classAttribute.FindAllStringSubmatch(page, -1) {
		for _, name := range strings.Fields(m[1]) {
			if stateClass.MatchString(name) && !defined[name] && !seen[name] {
				seen[name] = true
				problems = append(problems, "unstyled state class "+name)
			}
		}
	}
	sort.Strings(problems)
	return problems
}

func readableStateProblems(page string) ([]string, map[string]bool) {
	var problems []string
	classes := map[string]bool{}
	chips := statusChip.FindAllStringSubmatch(page, -1)
	if opened := strings.Count(page, `<span class="chip `); opened == 0 || len(chips) != opened {
		problems = append(problems, "chip without the glyph and word structure")
	}
	for _, c := range chips {
		if strings.TrimSpace(c[2]) == "" || strings.TrimSpace(c[3]) == "" {
			problems = append(problems, "chip is-"+c[1]+" lacks a glyph or a word")
		}
		classes[c[1]] = true
	}
	stages := railStage.FindAllStringSubmatch(page, -1)
	if opened := strings.Count(page, `<li class="rail-stage `); opened == 0 || len(stages) != opened {
		problems = append(problems, "rail stage without a glyph, a label and a state word")
	}
	for _, m := range stages {
		if m[1] != m[3] {
			problems = append(problems, "rail stage "+m[1]+" names state "+m[3])
		}
	}
	return problems, classes
}

func TestFullSnapshotViewsAreSelfContained(t *testing.T) {
	_, pages := fullPages(t)
	for mode, page := range pages {
		if problems := selfContainmentProblems(page, mode == "live"); len(problems) > 0 {
			t.Errorf("%s: %v", mode, problems)
		}
	}
}

func TestFullSnapshotViewsUseThemeSelectorsAndStyledClasses(t *testing.T) {
	_, pages := fullPages(t)
	css := pageAsset(t, "factory-panel.css") + pageAsset(t, "limits.css") + pageAsset(t, "dashboard.css")
	for mode, page := range pages {
		if problems := themeProblems(page, css); len(problems) > 0 {
			t.Errorf("%s: %v", mode, problems)
		}
	}
}

func TestFullSnapshotStatesHaveGlyphAndWord(t *testing.T) {
	_, pages := fullPages(t)
	for mode, page := range pages {
		problems, classes := readableStateProblems(page)
		if len(problems) > 0 {
			t.Errorf("%s: %v", mode, problems)
		}
		for _, want := range []string{"waiting", "free", "paused", "available", "unknown", "running", "succeeded", "failed", "recovered"} {
			if !classes[want] {
				t.Errorf("%s: no %s chip in the full snapshot", mode, want)
			}
		}
	}
}

func TestFullSnapshotChecksRejectBrokenPages(t *testing.T) {
	_, pages := fullPages(t)
	css := pageAsset(t, "factory-panel.css") + pageAsset(t, "limits.css") + pageAsset(t, "dashboard.css")
	offline, live := pages["offline"], pages["live"]
	cases := []struct {
		name  string
		check func(string) []string
		page  string
		want  string
	}{
		{"remote stylesheet", func(p string) []string { return selfContainmentProblems(p, false) },
			strings.Replace(offline, "</head>", `<link rel="stylesheet" href="https://cdn.example/x.css"></head>`, 1), "external asset"},
		{"web font", func(p string) []string { return selfContainmentProblems(p, false) },
			strings.Replace(offline, "</style>", "@font-face{src:url(f.woff)}</style>", 1), "external asset"},
		{"remote link", func(p string) []string { return selfContainmentProblems(p, false) },
			strings.Replace(offline, "</footer>", `<a href="https://example.com/">x</a></footer>`, 1), "remote URL https://example.com/"},
		{"offline timer", func(p string) []string { return selfContainmentProblems(p, false) },
			strings.Replace(offline, "})();", "setInterval(f,1);})();", 1), "offline live hook setInterval"},
		{"cross-origin poll", func(p string) []string { return selfContainmentProblems(p, true) },
			strings.Replace(live, `fetch("api/status"`, `fetch("https://github.com/o/r/status"`, 1), `request to "https://github.com/o/r/status"`},
		{"forced theme", func(p string) []string { return themeProblems(p, css) },
			strings.Replace(offline, `<html lang="en">`, `<html lang="en" data-theme="dark">`, 1), "forced theme"},
		{"missing light theme", func(p string) []string {
			return themeProblems(p, strings.Replace(css, lightTokens, "[data-theme=light]{", 1))
		},
			strings.Replace(offline, lightTokens, "[data-theme=light]{", 1), "theme selectors missing or out of order"},
		{"unstyled state", func(p string) []string { return themeProblems(p, css) },
			strings.Replace(offline, `class="chip is-failed"`, `class="chip is-exploded"`, 1), "unstyled state class is-exploded"},
		{"colour-only chip", func(p string) []string { problems, _ := readableStateProblems(p); return problems },
			strings.Replace(offline, `<span aria-hidden="true">✕</span>failed</span>`, `<span aria-hidden="true">✕</span></span>`, 1), "chip is-failed lacks a glyph or a word"},
		{"rail without state word", func(p string) []string { problems, _ := readableStateProblems(p); return problems },
			strings.Replace(offline, `<span class="sr-only"> done</span>`, "", 1), "rail stage without a glyph, a label and a state word"},
	}
	for _, tc := range cases {
		if tc.page == offline || tc.page == live {
			t.Fatalf("%s: the mutation did not apply", tc.name)
		}
		problems := tc.check(tc.page)
		if !slices.ContainsFunc(problems, func(p string) bool { return strings.HasPrefix(p, tc.want) }) {
			t.Errorf("%s: problems = %v, want %q", tc.name, problems, tc.want)
		}
	}
}

func TestFullSnapshotCostReadsUnknownNotZero(t *testing.T) {
	_, pages := fullPages(t)
	for mode, page := range pages {
		row := between(t, dashboardSection(t, page, "history"), `data-key="task:cycle-f"`, "\n</div>")
		if !strings.Contains(row, `<span class="history-cost mono num"><span class="unknown">unknown</span> <span class="cov">0/1 measured</span></span>`) {
			t.Errorf("%s: unmeasured cost must read unknown: %s", mode, row)
		}
	}
}

func TestFullSnapshotNarrowLayoutRules(t *testing.T) {
	_, pages := fullPages(t)
	css := pageAsset(t, "factory-panel.css") + pageAsset(t, "limits.css") + pageAsset(t, "dashboard.css")
	requireAll(t, "embedded styles", css,
		".rail-scroll{", ".table-wrap{overflow-x:auto;", ".scroll{overflow-x:auto;max-width:100%",
		"@media (max-width:700px){", "overflow-wrap:anywhere", ".sections{position:fixed;",
	)
	wrapped := regexp.MustCompile(`<div class="(?:scroll|table-wrap)(?: [^"]*)?"[^>]*><table`)
	for mode, page := range pages {
		tables := strings.Count(page, "<table")
		if n := len(wrapped.FindAllString(page, -1)); tables == 0 || n != tables {
			t.Errorf("%s: %d tables, %d inside scroll containers", mode, tables, n)
		}
		rails := strings.Count(page, `<ol class="rail"`)
		if n := strings.Count(page, `<div class="rail-scroll"`); rails == 0 || n != rails {
			t.Errorf("%s: %d rails, %d inside rail scroll containers", mode, rails, n)
		}
		if strings.Contains(page, " style=") {
			t.Errorf("%s: page uses inline styles", mode)
		}
	}
}
