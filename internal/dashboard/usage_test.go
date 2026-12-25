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
	return &store.Snapshot{GeneratedAt: t0.Add(time.Hour), Recent: []store.RunSummary{run}, Aggregates: store.Aggregate([]store.RunSummary{run})}
}

func usagePanel(t *testing.T, usage, key string) string {
	t.Helper()
	start := indexOrFail(t, usage, `id="usage-panel-`+key+`"`)
	end := strings.Index(usage[start:], "</table>")
	if end < 0 {
		t.Fatalf("unterminated usage panel %s", key)
	}
	return usage[start : start+end]
}

func usageRow(t *testing.T, panel, key string) string {
	t.Helper()
	start := indexOrFail(t, panel, `<tr data-usage-key="`+key+`">`)
	end := strings.Index(panel[start:], "</tr>")
	if end < 0 {
		t.Fatalf("unterminated usage row %s", key)
	}
	return panel[start : start+end]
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
			`<div class="table-wrap usage-panel" role="tabpanel" id="usage-panel-provider" data-usage-panel="provider" aria-labelledby="usage-tab-provider"><table class="table usage-table">`,
			`<div class="table-wrap usage-panel" role="tabpanel" id="usage-panel-model" data-usage-panel="model" aria-labelledby="usage-tab-model" hidden><table class="table usage-table">`,
			`<div class="table-wrap usage-panel" role="tabpanel" id="usage-panel-role" data-usage-panel="role" aria-labelledby="usage-tab-role" hidden><table class="table usage-table">`,
		} {
			if !strings.Contains(usage, panel) {
				t.Errorf("%s: usage lacks panel %q", mode, panel)
			}
		}
		if strings.Contains(usage, "Usage by provider") || strings.Count(usage, "<h2>") != 1 {
			t.Errorf("%s: usage must be one block with tabs, not three tables: %s", mode, usage)
		}

		provider := usagePanel(t, usage, "provider")
		if !strings.Contains(provider, `<th class="label" scope="col">Provider</th>`) {
			t.Errorf("%s: provider panel lacks its column header", mode)
		}
		rows := map[string][]string{
			"(unknown)": {
				`<th scope="row" class="mono unknown">(unknown)</th>`,
				`<span class="mono unknown">unknown</span><div class="bar-track"><div class="bar-fill fill-0"></div></div><span class="cov">0/1 measured</span>`,
				`<td class="mono num"><span class="unknown">unknown</span> <span class="cov">0/1 measured</span></td>`,
				`<span class="mono">1</span><div class="bar-track"><div class="bar-fill fill-10"></div></div>`,
			},
			"claude": {
				`<th scope="row" class="mono">claude</th>`,
				`<span class="mono">2</span><div class="bar-track"><div class="bar-fill fill-20"></div></div>`,
				`<span class="mono partial">$0.5000</span><div class="bar-track"><div class="bar-fill fill-20"></div></div><span class="cov">partial, 1/2 measured</span>`,
				`<td class="mono num"><span class="complete">150</span> <span class="cov">2/2 measured</span></td>`,
				`<td class="mono num"><span class="partial">40</span> <span class="cov">partial, 1/2 measured</span></td>`,
			},
			"codex": {
				`<span class="mono complete">$0.0000</span><div class="bar-track"><div class="bar-fill fill-0"></div></div><span class="cov">1/1 measured</span>`,
				`<td class="mono num"><span class="complete">20</span> <span class="cov">1/1 measured</span></td>`,
				`<td class="mono num"><span class="unknown">unknown</span> <span class="cov">0/1 measured</span></td>`,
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
		if !strings.Contains(usageRow(t, role, "coder"), `<span class="mono">2</span>`) || !strings.Contains(usageRow(t, role, "(unknown)"), `class="mono unknown"`) {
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
	for i, want := range [][2]int{{20, 20}, {5, 0}, {10, 0}} {
		if rows[i].StepsShare != want[0] || rows[i].CostShare != want[1] {
			t.Errorf("row %s shares = %d/%d, want %v", rows[i].Key, rows[i].StepsShare, rows[i].CostShare, want)
		}
	}
	shareBars(nil)

	tabs := newUsageTabs(store.Aggregates{})
	if len(tabs) != 3 || tabs[0].Key != usageProvider || !tabs[0].Selected || tabs[1].Selected || tabs[2].Selected ||
		tabs[1].Key != usageModel || tabs[2].Key != usageRole {
		t.Fatalf("tabs = %+v, want Provider selected by default", tabs)
	}
	usage := dashboardSection(t, render(t, Input{}), "usage")
	if strings.Count(usage, `<tr><td colspan="9" class="muted">No steps recorded.</td></tr>`) != 3 || !strings.Contains(usage, `data-usage-tab="role"`) {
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
	script := between(t, page, "<script>\n", "</script>")
	if !strings.Contains(script, pageAsset(t, "usage.js")) {
		t.Error("offline report lacks the usage tab script")
	}
	for _, live := range []string{"fetch(", "XMLHttpRequest", "setTimeout", "setInterval", "api/status"} {
		if strings.Contains(page, live) {
			t.Errorf("offline report contains %q", live)
		}
	}
	role := usagePanel(t, dashboardSection(t, page, "usage"), "role")
	if !strings.Contains(role, `<th class="label" scope="col">Role</th>`) || !strings.Contains(role, `data-usage-key="coder"`) {
		t.Errorf("offline report lacks role usage rows: %s", role)
	}

	usage := pageAsset(t, "usage.js")
	for _, hook := range []string{
		`var usageView={tab:"provider"};`,
		`tabs[j].setAttribute("aria-selected",String(selected));`,
		"tabs[j].tabIndex=selected?0:-1;",
		`panels[k].hidden=panels[k].getAttribute("data-usage-panel")!==usageView.tab;`,
		`usageView.tab=tab.getAttribute("data-usage-tab");`,
		`return tab&&tab.closest("#usage")?tab:null;`,
		"if(!known){return;}",
		`if(event.key==="ArrowRight")`, `else if(event.key==="ArrowLeft")`, `else if(event.key==="Home")`, `else if(event.key==="End")`,
		"tabs[next].focus();",
		"applyUsage(document);",
	} {
		if !strings.Contains(usage, hook) {
			t.Errorf("usage script missing %q", hook)
		}
	}
	for _, forbidden := range []string{"fetch(", "innerHTML", "localStorage", "summary"} {
		if strings.Contains(usage, forbidden) {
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
	next.Aggregates = store.Aggregate(next.Recent)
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
