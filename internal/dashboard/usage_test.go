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

func amount(exact, short string) string {
	return `<span class="breakdown-amount" title="` + exact + `">` + short + `</span>`
}

func facts(text string) string { return `">` + text + `</p>` }

func TestUsageTabsGroupAggregatesInBothViews(t *testing.T) {
	snap := usageSnapshot()
	s := NewServer(ServerOptions{Repository: "o/r"})
	s.Publish(snap)
	pages := map[string]string{
		"offline": render(t, Input{Repository: "o/r", Snapshot: snap}),
		"live":    liveResponse(t, s, "/"),
	}
	tabs := `<div class="section-head"><h3>Breakdown <span class="period">Dec 12 – Dec 18 UTC</span></h3><div class="seg" role="tablist" aria-label="Group usage by">` +
		`<button class="btn" type="button" role="tab" id="usage-tab-provider" data-usage-tab="provider" aria-controls="usage-panel-provider" aria-selected="true" tabindex="0">Provider</button>` +
		`<button class="btn" type="button" role="tab" id="usage-tab-model" data-usage-tab="model" aria-controls="usage-panel-model" aria-selected="false" tabindex="-1">Model</button>` +
		`<button class="btn" type="button" role="tab" id="usage-tab-role" data-usage-tab="role" aria-controls="usage-panel-role" aria-selected="false" tabindex="-1">Role</button></div></div>`
	for mode, page := range pages {
		usage := dashboardSection(t, page, "usage")
		if !strings.Contains(usage, tabs) {
			t.Errorf("%s: usage lacks the Provider, Model and Role tabs beside its heading: %s", mode, usage)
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
		for _, gone := range []string{"no-data-yet", "Cache", "Reasoning", "Unknown values were not reported", "Bars compare", `class="cov"`} {
			if strings.Contains(usage, gone) {
				t.Errorf("%s: breakdown still contains %q", mode, gone)
			}
		}

		provider := usagePanel(t, usage, "provider")
		rows := map[string][]string{
			"(unknown)": {
				`<span class="breakdown-name mono unknown">(unknown)</span>`,
				`<span class="breakdown-amount unknown" title="measured on 0 of 1 step">unknown</span>`,
				facts("1 step · avg 0s · tokens unknown · 0/1 measured"),
				`<div class="bar-fill fill-0"></div>`,
			},
			"claude": {
				`<span class="breakdown-name mono">claude</span>`,
				`<span class="sr-only">Cost (USD) </span>` + amount("$0.5000, measured on 1 of 2 steps", "$0.50"),
				`<div class="bar" aria-hidden="true"><div class="bar-track"><div class="bar-fill fill-20"></div></div></div>`,
				`title="Cost $0.5000, measured on 1 of 2 steps; input tokens 150, measured on 2 of 2 steps; output tokens 15, measured on 2 of 2 steps`,
				facts("2 steps · avg 0s · 150 in · 15 out · cost 1/2, tokens 2/2 measured"),
			},
			"codex": {
				amount("$0.0000, measured on 1 of 1 step", "$0.00"),
				`<div class="bar-fill fill-0"></div>`,
				`output tokens unknown, measured on 0 of 1 step`,
				facts("1 step · avg 0s · 20 in · output unknown · cost 1/1, in 1/1, out 0/1 measured"),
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
		if !strings.Contains(usageRow(t, role, "coder"), facts("2 steps · avg 0s · 150 in · 15 out · cost 1/2, tokens 2/2 measured")) || !strings.Contains(usageRow(t, role, "(unknown)"), `class="breakdown-name mono unknown"`) {
			t.Errorf("%s: role panel = %s", mode, role)
		}
		usageRow(t, role, "reviewer")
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
	rows := []breakdownRow{
		newBreakdownRow("a", store.Usage{Steps: 4, CostUSD: store.Metric[float64]{Total: ptr(2.0), Measured: 4, Eligible: 4}}),
		newBreakdownRow("b", store.Usage{Steps: 1, CostUSD: store.Metric[float64]{Eligible: 1}}),
		newBreakdownRow("c", store.Usage{Steps: 2, CostUSD: store.Metric[float64]{Total: ptr(0.0), Measured: 2, Eligible: 2}}),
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
	for _, rule := range []string{".bar-fill.fill-0{width:0}", ".bar-fill.fill-10{width:50%}", ".bar-fill.fill-20{width:100%}", ".table .num{text-align:right}"} {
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
		if !strings.Contains(usage, `<h3>Breakdown <span class="period">Dec 12 – Dec 18 UTC</span></h3>`) {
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
	if strings.Count(empty, "No steps recorded.") != 3 || !strings.Contains(empty, `<span class="period">Dec 12 – Dec 18 UTC</span>`) {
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
		if !strings.Contains(row, `>unknown</span>`) || !strings.Contains(row, "tokens unknown · 0/1 measured") {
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
	if strings.Count(quiet, "No steps recorded.") != 3 || !strings.Contains(quiet, `<span class="period">Dec 12 – Dec 18 UTC</span>`) {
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
			`tabindex="-1">Usage <span class="period">last 7 days</span></h2>`,
			`<p class="trend-foot">Dec 12 – Dec 18 UTC · `,
			`<h3>Breakdown <span class="period">Dec 12 – Dec 18 UTC</span></h3>`,
			`<h3>Usage by provider, model and role <span class="period">last 7 days, Dec 12 – Dec 18 UTC</span></h3>`,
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

func metric[T int64 | float64](total T, measured, eligible int) store.Metric[T] {
	m := store.Metric[T]{Measured: measured, Eligible: eligible}
	if measured > 0 {
		m.Total = &total
	}
	return m
}

func breakdownPage(t *testing.T, byProvider []store.KeyUsage, byModel []store.ModelUsage, byRole []store.KeyUsage) string {
	t.Helper()
	return render(t, Input{Snapshot: &store.Snapshot{GeneratedAt: t0, Aggregates: store.Aggregates{Last7Days: &store.UsageWindow{
		From: "2026-12-12", To: "2026-12-18", ByProvider: byProvider, ByModel: byModel, ByRole: byRole,
	}}}})
}

func TestUsageFactsNameWhatTheCoverageCounts(t *testing.T) {
	for name, c := range map[string]struct {
		usage       store.Usage
		price, line string
	}{
		"complete": {
			store.Usage{Steps: 8, AvgDurationMS: 190_000, CostUSD: metric(2.314, 8, 8), InputTokens: metric[int64](1_120_000, 8, 8), OutputTokens: metric[int64](92_000, 8, 8)},
			amount("$2.3140, measured on 8 of 8 steps", "$2.31"), "8 steps · avg 3m 10s · 1.12M in · 92K out · 8/8 measured",
		},
		"partial": {
			store.Usage{Steps: 136, AvgDurationMS: 516_000, CostUSD: metric(212.9736, 129, 136), InputTokens: metric[int64](420_000_000, 129, 136), OutputTokens: metric[int64](2_780_000, 129, 136)},
			amount("$212.9736, measured on 129 of 136 steps", "$212.97"), "136 steps · avg 8m 36s · 420M in · 2.78M out · 129/136 measured",
		},
		"unknown": {
			store.Usage{Steps: 4, AvgDurationMS: 160_000, CostUSD: metric(0.0, 0, 4), InputTokens: metric[int64](0, 0, 4), OutputTokens: metric[int64](0, 0, 4)},
			`<span class="breakdown-amount unknown" title="measured on 0 of 4 steps">unknown</span>`, "4 steps · avg 2m 40s · tokens unknown · 0/4 measured",
		},
		"unknown cost": {
			store.Usage{Steps: 32, AvgDurationMS: 630_000, CostUSD: metric(0.0, 0, 32), InputTokens: metric[int64](145_000_000, 31, 32), OutputTokens: metric[int64](444_000, 31, 32)},
			`>unknown</span>`, "32 steps · avg 10m 30s · 145M in · 444K out · cost 0/32, tokens 31/32 measured",
		},
		"unknown tokens": {
			store.Usage{Steps: 2, AvgDurationMS: 1000, CostUSD: metric(1.0, 2, 2), InputTokens: metric[int64](0, 0, 2), OutputTokens: metric[int64](0, 0, 2)},
			`>$1.00</span>`, "2 steps · avg 1s · tokens unknown · cost 2/2, tokens 0/2 measured",
		},
		"tiny cost": {
			store.Usage{Steps: 1, CostUSD: metric(0.00002, 1, 1), InputTokens: metric[int64](5, 1, 1), OutputTokens: metric[int64](0, 1, 1)},
			amount("$0.00002, measured on 1 of 1 step", "&lt;$0.01"), "1 step · avg 0s · 5 in · 0 out · 1/1 measured",
		},
	} {
		page := breakdownPage(t, []store.KeyUsage{{Key: "p", Usage: c.usage}}, nil, nil)
		row := usageRow(t, usagePanel(t, dashboardSection(t, page, "usage"), "provider"), "p")
		requireAll(t, name, row, c.price, facts(c.line))
		if strings.Count(row, "<p ") != 1 {
			t.Errorf("%s: a row must have one line of facts: %s", name, row)
		}
	}
}

func hostRun(steps ...store.Step) *store.Snapshot {
	steps = append(steps,
		store.Step{WorkerID: store.WorkerHost, Role: string(store.StageWaitingMerge), DurationMS: 3_000_000},
		store.Step{WorkerID: store.WorkerHost, Role: string(store.StageWaitingMerge), DurationMS: 2_178_000},
	)
	return trendSnapshot(t0, trendRun("r", t0, steps...))
}

func TestUsageKeepsMergeWaitsOutOfProvidersAndModels(t *testing.T) {
	agent := measuredStep(1, 10, 1)
	agent.Model = "opus"
	usage := dashboardSection(t, render(t, Input{Snapshot: hostRun(agent)}), "usage")
	for _, key := range []string{"provider", "model"} {
		panel := usagePanel(t, usage, key)
		if strings.Contains(panel, unknownKey) || strings.Contains(panel, "0/0") || strings.Count(panel, "<li") != 1 {
			t.Errorf("%s tab shows the factory's own steps: %s", key, panel)
		}
	}
	wait := usageRow(t, usagePanel(t, usage, "role"), "waiting_merge")
	requireAll(t, "merge wait", wait, `<span class="breakdown-name mono">merge wait</span>`, `<p class="breakdown-facts mono">2 steps · avg 43m 9s</p>`)
	for _, gone := range []string{"unknown", "measured", "Cost", "bar"} {
		if strings.Contains(wait, gone) {
			t.Errorf("merge wait row contains %q: %s", gone, wait)
		}
	}

	only := dashboardSection(t, render(t, Input{Snapshot: hostRun()}), "usage")
	if strings.Count(only, "No steps recorded.") != 2 {
		t.Errorf("a week of merge waits has no provider and no model: %s", only)
	}
}

func TestUsageKeepsARealUnknownProviderApartFromMergeWaits(t *testing.T) {
	snap := hostRun(store.Step{Role: "coder", DurationMS: 60_000}, store.Step{Role: "coder", DurationMS: 120_000, InputTokens: ptr[int64](7)})
	page := render(t, Input{Snapshot: snap})
	usage := dashboardSection(t, page, "usage")
	for _, key := range []string{"provider", "model"} {
		row := usageRow(t, usagePanel(t, usage, key), unknownKey)
		requireAll(t, key, row, facts("2 steps · avg 1m 30s · 7 in · output unknown · cost 0/2, in 1/2, out 0/2 measured"))
	}
	keys := dashboardSection(t, page, "usage-keys")
	if strings.Contains(keys, "merge wait") || strings.Contains(keys, "0/0") {
		t.Errorf("details expect usage from merge waits: %s", keys)
	}
	if got := snap.Aggregates.Last7Days.ByProvider[0].Usage; got.Steps != 4 || got.DurationMS != 5_358_000 {
		t.Errorf("rendering changed the aggregates: %+v", got)
	}

	mixed := store.Usage{Steps: 3, DurationMS: 90_000, AvgDurationMS: 30_000, CostUSD: metric(0.0, 0, 2)}
	row, ok := agentRow("", mixed, store.Usage{})
	if !ok || row.Steps != 2 || !row.AvgUnknown {
		t.Errorf("a duration that cannot be separated must stay unknown: %+v", row)
	}
	unmatched := breakdownPage(t, []store.KeyUsage{{Usage: mixed}}, nil, nil)
	requireAll(t, "unmatched", dashboardSection(t, unmatched, "usage"), "2 steps · avg unknown · tokens unknown")
}

func TestUsageDetailsHoldEverythingElseInOneClosedBlock(t *testing.T) {
	pages := shellPages(t, "o/r", usageSnapshot(), nil)
	for mode, page := range pages {
		body := dashboardPage(t, page, "usage")
		main, details, ok := strings.Cut(body, `<details class="usage-more" id="usage-details" data-key="usage-details">`)
		if !ok || strings.Count(body, "<details") != 1 {
			t.Fatalf("%s: Usage needs one closed details block", mode)
		}
		requireAll(t, mode+" details", details, "<summary>Details: cache, reasoning, all-time totals and task usage</summary>",
			`<section id="usage-keys">`, `<section id="summary">`, `<section id="task-usage">`)
		for _, moved := range []string{"Cache", "Reasoning", "All-time", "Task usage", "<table"} {
			if strings.Contains(main, moved) {
				t.Errorf("%s: %q must be in the details only", mode, moved)
			}
		}
		keys := dashboardSection(t, page, "usage-keys")
		requireAll(t, mode+" keys", keys, `<div class="scroll"><table class="usage">`,
			`<tbody data-usage-group="provider"><tr><th scope="rowgroup">Provider</th>`, `<tbody data-usage-group="model">`, `<tbody data-usage-group="role">`,
			"<th>Cache read tokens</th><th>Cache write tokens</th><th>Reasoning tokens</th>")
		requireAll(t, mode+" claude", between(t, keys, "<td>claude</td>", "</tr>"), "<td>2</td>",
			`<span class="partial">$0.5000</span> <span class="cov">partial, 1/2 measured</span>`,
			`<span class="complete">150</span> <span class="cov">2/2 measured</span>`,
			`<span class="partial">40</span> <span class="cov">partial, 1/2 measured</span>`,
			`<span class="unknown">unknown</span> <span class="cov">0/2 measured</span>`)
	}
	if dashboardPage(t, pages["offline"], "usage") != dashboardPage(t, pages["live"], "usage") {
		t.Error("Usage differs between offline and live views")
	}
	live := pageAsset(t, "live.js")
	requireAll(t, "live script", live, `root.querySelectorAll("details[data-key]")`, "keepExpanded(next);")
}

func TestExactCostNeverHidesANonZeroSum(t *testing.T) {
	for usd, want := range map[float64]string{0: "$0.0000", 0.00002: "$0.00002", 0.0001: "$0.0001", 0.123456: "$0.1235", 212.97090000000003: "$212.9709", 211.9536: "$211.9536"} {
		if got := exactCost(usd); got != want {
			t.Errorf("exactCost(%v) = %q, want %q", usd, got, want)
		}
	}
}

func TestUsageTotalsSpaceTheAverageDuration(t *testing.T) {
	page := render(t, Input{Snapshot: trendSnapshot(t0, trendRun("r", t0, store.Step{Provider: "claude", DurationMS: 516_000}))})
	requireAll(t, "totals", dashboardSection(t, page, "summary"), `<span class="label">Avg step duration</span><span class="stat-value">8m 36s</span>`)
}
