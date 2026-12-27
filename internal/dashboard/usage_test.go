package dashboard

import (
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/store"
)

func usageSnapshot() *store.Snapshot {
	run := store.RunSummary{
		RunID: "run-usage", IssueNumber: 3, Status: store.StatusSucceeded, StartedAt: t0,
		Steps: []store.Step{
			{Provider: "claude", Model: "opus", Role: "coder", CostUSD: ptr(0.5), InputTokens: ptr[int64](100), OutputTokens: ptr[int64](10), CacheReadTokens: ptr[int64](40)},
			{Provider: "claude", Role: "coder", InputTokens: ptr[int64](50), OutputTokens: ptr[int64](5)},
			{Provider: "codex", Model: "gpt", Role: "reviewer", CostUSD: ptr(0.0), InputTokens: ptr[int64](20)},
			{Model: "opus"},
		},
	}
	return &store.Snapshot{GeneratedAt: t0.Add(time.Hour), Recent: []store.RunSummary{run}, Aggregates: store.Aggregate([]store.RunSummary{run}, t0.Add(time.Hour))}
}

func usagePanel(t *testing.T, usage, key string) string {
	t.Helper()
	start := indexOrFail(t, usage, `id="usage-panel-`+key+`"`)
	end := strings.Index(usage[start:], "</ul>")
	if end < 0 {
		t.Fatalf("unterminated usage panel %s", key)
	}
	return usage[start : start+end]
}

func usageRow(t *testing.T, panel, key string) string {
	t.Helper()
	start := indexOrFail(t, panel, `<li data-usage-key="`+key+`">`)
	end := strings.Index(panel[start:], "</li>")
	if end < 0 {
		t.Fatalf("unterminated usage row %s", key)
	}
	return panel[start : start+end]
}

func fact(label, value string) string {
	return `<div><dt>` + label + `</dt><dd class="mono">` + value + `</dd></div>`
}

func TestUsageTabsGroupAggregatesInBothViews(t *testing.T) {
	snap := usageSnapshot()
	s := NewServer(ServerOptions{Repository: "o/r"})
	s.Publish(snap)
	pages := map[string]string{
		"offline": render(t, Input{Repository: "o/r", Snapshot: snap}),
		"live":    liveResponse(t, s, "/"),
	}
	tabs := `<div class="seg" role="tablist" aria-label="Group usage by">` +
		`<button class="btn" type="button" role="tab" id="usage-tab-provider" data-usage-tab="provider" aria-controls="usage-panel-provider" aria-selected="true" tabindex="0">Provider</button>` +
		`<button class="btn" type="button" role="tab" id="usage-tab-model" data-usage-tab="model" aria-controls="usage-panel-model" aria-selected="false" tabindex="-1">Provider / model</button>` +
		`<button class="btn" type="button" role="tab" id="usage-tab-role" data-usage-tab="role" aria-controls="usage-panel-role" aria-selected="false" tabindex="-1">Role</button></div>`
	for mode, page := range pages {
		usage := dashboardSection(t, page, "usage")
		if !strings.Contains(usage, tabs) {
			t.Errorf("%s: usage lacks the Provider, Provider / model and Role tabs: %s", mode, usage)
		}
		for _, panel := range []string{
			`<div class="usage-panel" role="tabpanel" id="usage-panel-provider" data-usage-panel="provider" aria-labelledby="usage-tab-provider"><ul class="breakdown">`,
			`<div class="usage-panel" role="tabpanel" id="usage-panel-model" data-usage-panel="model" aria-labelledby="usage-tab-model" hidden><ul class="breakdown">`,
			`<div class="usage-panel" role="tabpanel" id="usage-panel-role" data-usage-panel="role" aria-labelledby="usage-tab-role" hidden><ul class="breakdown">`,
		} {
			if !strings.Contains(usage, panel) {
				t.Errorf("%s: usage lacks panel %q", mode, panel)
			}
		}
		if strings.Contains(usage, "Usage by provider") || strings.Count(usage, "<h3>") != 1 || strings.Contains(usage, "<table") {
			t.Errorf("%s: breakdown must be one list with tabs, not tables: %s", mode, usage)
		}
		if !strings.Contains(usage, `<h3>Breakdown <span class="period">last 7 days, Dec 12 – Dec 18 UTC</span></h3>`) || strings.Contains(usage, "no-data-yet") {
			t.Errorf("%s: breakdown must name the seven days it covers: %s", mode, usage)
		}

		provider := usagePanel(t, usage, "provider")
		rows := map[string][]string{
			"(unknown)": {
				`<span class="breakdown-name mono unknown">(unknown)</span>`,
				`<span class="breakdown-amount mono unknown">unknown</span> <span class="cov">0/1 measured</span>`,
				fact("Steps", "1"),
				fact("Input tokens", `<span class="unknown">unknown</span> <span class="cov">0/1 measured</span>`),
				`<div class="bar-fill fill-0"></div>`,
			},
			"claude": {
				`<span class="breakdown-name mono">claude</span>`,
				`<dt class="sr-only">Cost (USD)</dt><dd><span class="breakdown-amount mono partial">$0.5000</span> <span class="cov">partial, 1/2 measured</span></dd>`,
				`<div class="bar" aria-hidden="true"><div class="bar-track"><div class="bar-fill fill-20"></div></div></div>`,
				fact("Steps", "2"),
				fact("Avg step", "0s"),
				fact("Input tokens", `<span class="complete">150</span> <span class="cov">2/2 measured</span>`),
				fact("Output tokens", `<span class="complete">15</span> <span class="cov">2/2 measured</span>`),
				fact("Cache read", `<span class="partial">40</span> <span class="cov">partial, 1/2 measured</span>`),
				fact("Cache write", `<span class="unknown">unknown</span> <span class="cov">0/2 measured</span>`),
				fact("Reasoning", `<span class="unknown">unknown</span> <span class="cov">0/2 measured</span>`),
			},
			"codex": {
				`<span class="breakdown-amount mono complete">$0.0000</span> <span class="cov">1/1 measured</span>`,
				`<div class="bar-fill fill-0"></div>`,
				fact("Input tokens", `<span class="complete">20</span> <span class="cov">1/1 measured</span>`),
				fact("Output tokens", `<span class="unknown">unknown</span> <span class="cov">0/1 measured</span>`),
			},
		}
		for key, wants := range rows {
			row := usageRow(t, provider, key)
			for _, want := range wants {
				if !strings.Contains(row, want) {
					t.Errorf("%s: provider row %s lacks %q: %s", mode, key, want, row)
				}
			}
		}

		model := usagePanel(t, usage, "model")
		for _, key := range []string{"(unknown) / opus", "claude / (unknown)", "claude / opus", "codex / gpt"} {
			usageRow(t, model, key)
		}
		if strings.Contains(model, `data-usage-key=" / `) || strings.Contains(model, ` / "`) {
			t.Errorf("%s: model keys leave a blank part: %s", mode, model)
		}

		role := usagePanel(t, usage, "role")
		if !strings.Contains(usageRow(t, role, "coder"), fact("Steps", "2")) || !strings.Contains(usageRow(t, role, "(unknown)"), `class="breakdown-name mono unknown"`) {
			t.Errorf("%s: role panel = %s", mode, role)
		}
		usageRow(t, role, "reviewer")
		if !strings.Contains(usage, "Unknown values were not reported by the provider and differ from a measured zero.") {
			t.Errorf("%s: usage lacks the unknown value note", mode)
		}
	}
	if dashboardSection(t, pages["offline"], "usage") != dashboardSection(t, pages["live"], "usage") {
		t.Error("usage differs between offline and live views")
	}
}

func TestUsageKeysAndBars(t *testing.T) {
	for _, c := range []struct {
		in   store.ModelUsage
		want string
	}{
		{store.ModelUsage{Provider: "claude", Model: "opus"}, "claude / opus"},
		{store.ModelUsage{Model: "opus"}, "(unknown) / opus"},
		{store.ModelUsage{Provider: "claude"}, "claude / (unknown)"},
		{store.ModelUsage{}, ""},
	} {
		if got := modelKey(c.in); got != c.want {
			t.Errorf("modelKey(%+v) = %q, want %q", c.in, got, c.want)
		}
	}
	if v := newUsage("", store.Usage{}); v.Key != unknownKey || !v.KeyUnknown {
		t.Errorf("empty key = %+v", v)
	}
	if v := newUsage("<b>", store.Usage{}); v.Key != "<b>" || v.KeyUnknown {
		t.Errorf("reported key = %+v", v)
	}
	for _, c := range []struct {
		value, largest float64
		want           int
	}{
		{0, 0, 0}, {0, 5, 0}, {5, 0, 0}, {-1, 5, 0}, {5, 5, 20}, {1, 1000, 1}, {1, 3, 7}, {9, 3, 20},
	} {
		if got := share(c.value, c.largest); got != c.want {
			t.Errorf("share(%v, %v) = %d, want %d", c.value, c.largest, got, c.want)
		}
	}
	rows := []usageView{
		newUsage("a", store.Usage{Steps: 4, CostUSD: store.Metric[float64]{Total: ptr(2.0), Measured: 4, Eligible: 4}}),
		newUsage("b", store.Usage{Steps: 1, CostUSD: store.Metric[float64]{Eligible: 1}}),
		newUsage("c", store.Usage{Steps: 2, CostUSD: store.Metric[float64]{Total: ptr(0.0), Measured: 2, Eligible: 2}}),
	}
	shareBars(rows)
	for i, want := range []int{20, 0, 0} {
		if rows[i].CostShare != want {
			t.Errorf("row %s cost share = %d, want %d", rows[i].Key, rows[i].CostShare, want)
		}
	}
	shareBars(nil)

	tabs := newUsageTabs(store.Aggregates{})
	if len(tabs) != 3 || tabs[0].Key != usageProvider || !tabs[0].Selected || tabs[1].Selected || tabs[2].Selected ||
		tabs[1].Key != usageModel || tabs[2].Key != usageRole {
		t.Fatalf("tabs = %+v, want Provider selected by default", tabs)
	}
	usage := dashboardSection(t, render(t, Input{}), "usage")
	if strings.Count(usage, `<li class="breakdown-empty muted">No steps recorded.</li>`) != 3 || !strings.Contains(usage, `data-usage-tab="role"`) {
		t.Errorf("empty usage = %s", usage)
	}
	css := pageAsset(t, "factory-panel.css")
	for _, rule := range []string{".bar-fill.fill-0{width:0}", ".bar-fill.fill-10{width:50%}", ".bar-fill.fill-20{width:100%}", ".usage-tools{", ".table .num{text-align:right}"} {
		if !strings.Contains(css, rule) {
			t.Errorf("factory-panel.css missing %q", rule)
		}
	}
}

func TestUsageOfflineReportSwitchesTabsWithoutRequests(t *testing.T) {
	page := render(t, Input{Repository: "o/r", Snapshot: usageSnapshot()})
	script := between(t, page, "</head>", "</body>")
	if !strings.Contains(script, pageAsset(t, "usage.js")) {
		t.Error("offline report lacks the usage tab script")
	}
	for _, live := range []string{"fetch(", "XMLHttpRequest", "setTimeout", "setInterval", "api/status"} {
		if strings.Contains(page, live) {
			t.Errorf("offline report contains %q", live)
		}
	}
	role := usagePanel(t, dashboardSection(t, page, "usage"), "role")
	if !strings.Contains(role, `data-usage-key="coder"`) {
		t.Errorf("offline report lacks role usage rows: %s", role)
	}

	usage := pageAsset(t, "usage.js")
	for _, hook := range []string{
		`var usageView={tab:"provider",metric:"cost"};`,
		`applyTabs(root,"usage",usageView.tab);`,
		`listenTabs("usage",function(tab){`,
		"usageView.tab=tab;",
		"applyUsage(document);",
	} {
		if !strings.Contains(usage, hook) {
			t.Errorf("usage script missing %q", hook)
		}
	}
	for _, forbidden := range []string{"fetch(", "innerHTML", "localStorage", "summary"} {
		if strings.Contains(usage+pageAsset(t, "tabs.js"), forbidden) {
			t.Errorf("usage script must not use %q", forbidden)
		}
	}
}

func TestUsageTabSurvivesLiveUpdates(t *testing.T) {
	s := NewServer(ServerOptions{Repository: "o/r"})
	s.Publish(usageSnapshot())
	before := liveResponse(t, s, "/")
	next := usageSnapshot()
	next.GeneratedAt = next.GeneratedAt.Add(time.Minute)
	next.Recent[0].Steps = append(next.Recent[0].Steps, store.Step{Provider: "gemini", Role: "planner"})
	next.Aggregates = store.Aggregate(next.Recent, next.GeneratedAt)
	s.Publish(next)
	after := liveResponse(t, s, "/")
	for _, stable := range []string{`id="usage-tab-provider"`, `id="usage-tab-model"`, `id="usage-tab-role"`, `id="usage-panel-role"`} {
		if !strings.Contains(before, stable) || !strings.Contains(after, stable) {
			t.Errorf("usage view state anchor %s changed across updates", stable)
		}
	}
	usageRow(t, usagePanel(t, dashboardSection(t, after, "usage"), "role"), "planner")

	_, swap, ok := strings.Cut(after, "function swap(html){")
	if !ok {
		t.Fatal("live script lacks swap")
	}
	swap, _, _ = strings.Cut(swap, "function schedule(){")
	if indexOrFail(t, swap, "applyUsage(next);") > indexOrFail(t, swap, `document.getElementById("view").replaceWith(next);`) {
		t.Error("the selected usage tab must be applied before the view is replaced")
	}
	if strings.Contains(swap, "usageView=") || strings.Contains(swap, "usageView.tab=") {
		t.Error("a live update must not reset the selected usage tab")
	}
	if strings.Index(after, "var usageView=") > strings.Index(after, "function swap(html){") {
		t.Error("usage state must be defined before the live script uses it")
	}
}

func TestUsageBreakdownShowsTheCollectedSevenDays(t *testing.T) {
	snap := usageSnapshot()
	window := store.Aggregate([]store.RunSummary{{
		RunID: "run-week", Status: store.StatusSucceeded, StartedAt: t0,
		Steps: []store.Step{{Provider: "gemini", Model: "flash", Role: "planner", CostUSD: ptr(2.5)}},
	}}, t0)
	snap.Aggregates.Last7Days = &store.UsageWindow{
		From: "2026-12-12", To: "2026-12-18",
		ByProvider: window.ByProvider, ByModel: window.ByModel, ByRole: window.ByRole,
	}
	server := NewServer(ServerOptions{Repository: "o/r"})
	server.Publish(snap)
	for mode, page := range map[string]string{
		"offline": render(t, Input{Repository: "o/r", Snapshot: snap}),
		"live":    liveResponse(t, server, "/"),
	} {
		usage := dashboardSection(t, page, "usage")
		if !strings.Contains(usage, `<h3>Breakdown <span class="period">last 7 days, Dec 12 – Dec 18 UTC</span></h3>`) {
			t.Errorf("%s: seven-day breakdown is not headed with its dates: %s", mode, usage)
		}
		if strings.Contains(usage, "all recorded history") || strings.Contains(usage, `data-usage-key="claude"`) {
			t.Errorf("%s: seven-day breakdown mixes in all recorded history", mode)
		}
		usageRow(t, usagePanel(t, usage, "provider"), "gemini")
		usageRow(t, usagePanel(t, usage, "model"), "gemini / flash")
		usageRow(t, usagePanel(t, usage, "role"), "planner")
	}

	snap.Aggregates.Last7Days = &store.UsageWindow{From: "2026-12-12", To: "2026-12-18"}
	empty := dashboardSection(t, render(t, Input{Snapshot: snap}), "usage")
	if strings.Count(empty, "No steps recorded.") != 3 || !strings.Contains(empty, "last 7 days, Dec 12 – Dec 18 UTC") {
		t.Errorf("a collected week without work must stay empty: %s", empty)
	}
}

func TestUsageBreakdownLeavesOutWorkOlderThanSevenDays(t *testing.T) {
	run := store.RunSummary{
		RunID: "run-old", Status: store.StatusSucceeded, StartedAt: t0.AddDate(0, 0, -7),
		Steps: []store.Step{{Provider: "claude", Model: "opus", Role: "coder", CostUSD: ptr(4.0)}},
	}
	recent := store.RunSummary{
		RunID: "run-recent", Status: store.StatusSucceeded, StartedAt: t0.AddDate(0, 0, -6),
		Steps: []store.Step{{Provider: "codex", Model: "gpt", Role: "reviewer"}},
	}
	page := func(runs ...store.RunSummary) string {
		return render(t, Input{Snapshot: &store.Snapshot{GeneratedAt: t0, Aggregates: store.Aggregate(runs, t0)}})
	}

	whole := page(run, recent)
	usage := dashboardSection(t, whole, "usage")
	for panel, keys := range map[string][2]string{
		"provider": {"codex", "claude"},
		"model":    {"codex / gpt", "claude / opus"},
		"role":     {"reviewer", "coder"},
	} {
		row := usageRow(t, usagePanel(t, usage, panel), keys[0])
		if !strings.Contains(row, `<span class="breakdown-amount mono unknown">unknown</span> <span class="cov">0/1 measured</span>`) {
			t.Errorf("%s: an unmeasured cost must stay unknown: %s", panel, row)
		}
		if strings.Contains(usage, `data-usage-key="`+keys[1]+`"`) {
			t.Errorf("%s: work from before the seven days is shown", panel)
		}
	}
	if !strings.Contains(whole, `<span class="label">Cost (USD)</span><span class="stat-value">$4.0000</span>`) {
		t.Error("all-time totals must keep the older work")
	}

	quiet := dashboardSection(t, page(run), "usage")
	if strings.Count(quiet, "No steps recorded.") != 3 || !strings.Contains(quiet, "last 7 days, Dec 12 – Dec 18 UTC") {
		t.Errorf("a week without work must show empty lists: %s", quiet)
	}
}

func TestUsageBreakdownWithoutSevenDaysNamesAllRecordedHistory(t *testing.T) {
	snap := usageSnapshot()
	snap.Aggregates.Last7Days = nil
	usage := dashboardSection(t, render(t, Input{Snapshot: snap}), "usage")
	if !strings.Contains(usage, `<h3>Breakdown <span class="period">all recorded history</span></h3>`) || strings.Contains(usage, "no-data-yet") {
		t.Errorf("a snapshot without the seven days must show the history and say so: %s", usage)
	}
	usageRow(t, usagePanel(t, usage, "provider"), "claude")
}

func TestUsageSectionNamesEveryPeriodInOrder(t *testing.T) {
	for mode, page := range shellPages(t, "o/r", usageSnapshot(), nil) {
		last := -1
		for _, marker := range []string{
			`<h3>Daily trend <span class="period">last 7 days, `,
			`<h3>Breakdown <span class="period">last 7 days, `,
			`<h3>All-time totals</h3>`,
			`<h3>Task usage <span class="period">all recorded history</span></h3>`,
		} {
			i := indexOrFail(t, page, marker)
			if i < last {
				t.Errorf("%s: %q is out of order", mode, marker)
			}
			last = i
		}
	}
}
