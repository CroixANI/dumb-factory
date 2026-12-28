package dashboard

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/store"
)

var trendNow = time.Date(2026, 12, 26, 16, 19, 19, 0, time.UTC)

func trendRun(id string, at time.Time, steps ...store.Step) store.RunSummary {
	for i := range steps {
		if steps[i].FinishedAt == nil {
			finished := at
			steps[i].FinishedAt = &finished
		}
	}
	return store.RunSummary{RunID: id, Status: store.StatusSucceeded, StartedAt: at, Steps: steps}
}

func measuredStep(cost float64, input, output int64) store.Step {
	return store.Step{Provider: "claude", Role: "coder", CostUSD: ptr(cost), InputTokens: ptr(input), OutputTokens: ptr(output)}
}

func trendSnapshot(at time.Time, runs ...store.RunSummary) *store.Snapshot {
	return &store.Snapshot{GeneratedAt: at, Aggregates: store.Aggregate(runs, at)}
}

func weekRuns() []store.RunSummary {
	day := func(n int) time.Time { return time.Date(2026, 12, n, 12, 0, 0, 0, time.UTC) }
	return []store.RunSummary{
		trendRun("old", day(19), measuredStep(99, 9_000_000, 9_000_000)),
		trendRun("d20", day(20), measuredStep(3.10, 1_500_000, 100_000)),
		trendRun("d22", day(22), measuredStep(0, 0, 0)),
		trendRun("d23", day(23), store.Step{Provider: "agy", Role: "coder"}),
		trendRun("d24", day(24), measuredStep(0.001, 2000, 100), store.Step{Provider: "agy", Role: "coder", InputTokens: ptr[int64](500)}),
		trendRun("d25", day(25), store.Step{WorkerID: store.WorkerHost}),
		trendRun("d26", day(26), measuredStep(6.20, 3_000_000, 200_000)),
		trendRun("later", day(27), measuredStep(50, 1, 1)),
	}
}

func trendPanel(t *testing.T, page, metric string) string {
	t.Helper()
	trend := dashboardSection(t, page, "trend")
	start := indexOrFail(t, trend, `data-trend-panel="`+metric+`"`)
	end := strings.Index(trend[start:], "</p>\n</div>")
	if end < 0 {
		t.Fatalf("unterminated %s chart", metric)
	}
	return trend[start : start+end]
}

func trendDayMarkup(t *testing.T, panel, date string) string {
	t.Helper()
	start := indexOrFail(t, panel, `data-day="`+date+`"`)
	end := strings.Index(panel[start:], "</div>")
	if end < 0 {
		t.Fatalf("unterminated day %s", date)
	}
	return panel[start : start+end]
}

func trendPages(t *testing.T, snap *store.Snapshot) map[string]string {
	t.Helper()
	pages := shellPages(t, "o/r", snap, nil)
	if dashboardSection(t, pages["offline"], "trend") != dashboardSection(t, pages["live"], "trend") {
		t.Fatal("daily trend differs between live and offline views")
	}
	return pages
}

func TestTrendCoversTheSevenUTCDaysOfTheSnapshot(t *testing.T) {
	for mode, page := range trendPages(t, trendSnapshot(trendNow, weekRuns()...)) {
		trend := dashboardSection(t, page, "trend")
		requireAll(t, mode+" trend heading", trend,
			`<div class="trend" data-trend-panel="cost">`, `<div class="trend" data-trend-panel="tokens" hidden>`,
			`<h3>Cost per day (USD)</h3>`, `<h3>Input + output tokens per day</h3>`, `<p class="trend-foot">Dec 20 – Dec 26 UTC · `)
		requireAll(t, mode+" page heading", dashboardPage(t, page, "usage"),
			`<div class="section-head"><h2 class="page-title" id="usage-title" tabindex="-1">Usage <span class="period">last 7 days</span></h2><div class="seg" role="group" aria-label="Trend metric">`+
				`<button class="btn" type="button" id="trend-metric-cost" data-trend-metric="cost" aria-pressed="true">Cost</button>`+
				`<button class="btn" type="button" id="trend-metric-tokens" data-trend-metric="tokens" aria-pressed="false">Tokens</button></div></div>`)
		for _, gone := range []string{"A day without a bar", "Cost as reported", "Tokens are input plus output", "marks a partly measured day"} {
			if strings.Contains(trend, gone) {
				t.Errorf("%s: trend still explains %q", mode, gone)
			}
		}
		for _, metric := range []string{trendCost, trendTokens} {
			panel := trendPanel(t, page, metric)
			if n := strings.Count(panel, `class="trend-day"`); n != 7 {
				t.Errorf("%s %s: days = %d, want 7", mode, metric, n)
			}
			last := -1
			for day := 20; day <= 26; day++ {
				i := indexOrFail(t, panel, `data-day="2026-12-`+strconv.Itoa(day)+`"`)
				if i < last {
					t.Errorf("%s %s: day %d is out of order", mode, metric, day)
				}
				last = i
			}
			for _, outside := range []string{"2026-12-19", "2026-12-27", "no-data-yet"} {
				if strings.Contains(panel, outside) {
					t.Errorf("%s %s: chart contains %q", mode, metric, outside)
				}
			}
		}
	}
}

func TestTrendCostKeepsNoWorkUnknownPartialAndZeroApart(t *testing.T) {
	page := trendPages(t, trendSnapshot(trendNow, weekRuns()...))["offline"]
	cost := trendPanel(t, page, trendCost)
	for date, want := range map[string]struct {
		state, value, short, title string
		bar                        bool
	}{
		"2026-12-20": {dayComplete, "$3.10", "$3", "$3.1000, measured on 1 of 1 step", true},
		"2026-12-21": {dayNoWork, "no work", "", "", false},
		"2026-12-22": {dayComplete, "$0.00", "$0", "$0.0000, measured on 1 of 1 step", false},
		"2026-12-23": {dayUnknown, "unknown", "", "measured on 0 of 1 step", false},
		"2026-12-24": {dayPartial, "&lt;$0.01", "&lt;$1", "$0.0010, measured on 1 of 2 steps", true},
		"2026-12-25": {dayNoData, "no data", "", "", false},
		"2026-12-26": {dayComplete, "$6.20", "$6", "$6.2000, measured on 1 of 1 step", true},
	} {
		day := trendDayMarkup(t, cost, date)
		value := want.value
		if want.short != "" {
			value = `<span class="trend-wide">` + want.value + `</span><span class="trend-narrow">` + want.short + `</span>`
		}
		requireAll(t, date, day, `data-state="`+want.state+`"`, `<span class="trend-amount mono `+want.state+`">`+value+`</span>`)
		if strings.Contains(day, "title=") != (want.title != "") || want.title != "" && !strings.Contains(day, ` title="`+want.title+`"`) {
			t.Errorf("%s: title is not %q: %s", date, want.title, day)
		}
		if marked := strings.Contains(day, `<span class="trend-mark">◐</span>`); marked != (want.state == dayPartial) {
			t.Errorf("%s: partial mark = %v: %s", date, marked, day)
		}
		if strings.Contains(day, "<rect") != want.bar {
			t.Errorf("%s: bar = %v, want %v: %s", date, !want.bar, want.bar, day)
		}
	}
	requireAll(t, "cost heights", cost,
		`<svg width="100%" height="100.000%" aria-hidden="true" focusable="false"><rect width="100%" height="100%"/></svg>`,
		`<svg width="100%" height="50.000%"`,
		`<svg width="100%" height="0.016%"`,
		`<span class="trend-value mono partial" title="$9.3010, measured on 4 of 6 steps"><span class="sr-only">7-day total </span>$9.30</span>`,
		`<p class="trend-foot">Dec 20 – Dec 26 UTC · <span class="trend-mark">◐</span> partial, 4/6 measured`,
		`aria-label="Cost in USD per UTC day. Dec 20: $3.10; Dec 21: no work; Dec 22: $0.00; Dec 23: unknown; Dec 24: &lt;$0.01, partial, measured on 1 of 2 steps; Dec 25: no data; Dec 26: $6.20;"`,
		`<span class="trend-label mono"><span class="trend-month">Dec </span>20</span>`)
}

func TestTrendTokensCombineInputAndOutputHonestly(t *testing.T) {
	page := trendPages(t, trendSnapshot(trendNow, weekRuns()...))["offline"]
	tokens := trendPanel(t, page, trendTokens)
	requireAll(t, "tokens", tokens,
		`4.8M</span>`,
		` title="4,802,600, input measured on 5 and output on 4 of 6 steps"`,
		`<span class="trend-mark">◐</span> partial, in 5/6, out 4/6 measured`,
		`Dec 20: 1.6M; Dec 21: no work; Dec 22: 0; Dec 23: unknown; Dec 24: 2.6K, partial, input measured on 2 and output on 1 of 2 steps; Dec 25: no data; Dec 26: 3.2M;`)

	runs := []store.RunSummary{trendRun("r", trendNow,
		store.Step{Provider: "a", InputTokens: ptr[int64](10)},
		store.Step{Provider: "b", OutputTokens: ptr[int64](5)},
	)}
	split := trendPanel(t, render(t, Input{Snapshot: trendSnapshot(trendNow, runs...)}), trendTokens)
	requireAll(t, "disjoint coverage", split,
		`7-day total </span>15</span>`, "partial, 1/2 measured",
		"input and output each measured on 1 of 2 steps",
		`data-state="partial"`)
	if strings.Contains(split, "measured on 2 of 2") {
		t.Errorf("disjoint input and output must not read as fully measured: %s", split)
	}

	complete := trendPanel(t, render(t, Input{Snapshot: trendSnapshot(trendNow, trendRun("r", trendNow, measuredStep(1, 7, 3)))}), trendTokens)
	requireAll(t, "complete coverage", complete,
		`7-day total </span>10</span>`, `UTC · 1/1 measured`)
	if strings.Contains(complete, "◐") {
		t.Errorf("complete values carry the partial mark: %s", complete)
	}
}

func TestTrendTotalsWithoutMeasurements(t *testing.T) {
	unknown := render(t, Input{Snapshot: trendSnapshot(trendNow, trendRun("r", trendNow, store.Step{Provider: "agy"}))})
	for _, metric := range []string{trendCost, trendTokens} {
		panel := trendPanel(t, unknown, metric)
		requireAll(t, metric+" unknown", panel, `7-day total </span>unknown</span>`, ` title="`, "measured on 0 of 1 step", "UTC · 0/1 measured")
		for _, zero := range []string{"$0.00", "<rect", "◐"} {
			if strings.Contains(panel, zero) {
				t.Errorf("%s: unmeasured week contains %q", metric, zero)
			}
		}
	}

	zero := render(t, Input{Snapshot: trendSnapshot(trendNow, trendRun("r", trendNow, measuredStep(0, 0, 0)))})
	requireAll(t, "zero cost", trendPanel(t, zero, trendCost), `7-day total </span>$0.00</span>`)
	requireAll(t, "zero tokens", trendPanel(t, zero, trendTokens), `7-day total </span>0</span>`)
	if strings.Contains(dashboardSection(t, zero, "trend"), "<rect") || strings.Contains(dashboardSection(t, zero, "usage")+dashboardSection(t, zero, "trend"), "NaN") {
		t.Error("an all-zero week must draw no bar and divide by nothing")
	}
}

func TestTrendOfAnEmptySnapshot(t *testing.T) {
	empty := render(t, Input{Snapshot: &store.Snapshot{GeneratedAt: trendNow}})
	for _, metric := range []string{trendCost, trendTokens} {
		panel := trendPanel(t, empty, metric)
		requireAll(t, metric+" empty", panel, `<span class="trend-value mono nowork"><span class="sr-only">7-day total </span>no data</span>`, "UTC · 0 steps")
		if n := strings.Count(panel, `data-state="nowork"`); n != 7 || strings.Contains(panel, "<rect") || strings.Contains(panel, "unknown") {
			t.Errorf("%s: empty week has %d days without work: %s", metric, n, panel)
		}
	}

	for _, in := range []Input{{}, {Snapshot: &store.Snapshot{Aggregates: store.Aggregate(weekRuns(), t0)}}} {
		trend := dashboardSection(t, render(t, in), "trend")
		requireAll(t, "unknown snapshot time", trend,
			`<span class="period">last 7 days, UTC</span>`, `<p class="empty">No data: the snapshot time is unknown.</p>`)
		if strings.Contains(trend, "data-trend-panel") || strings.Contains(trend, "Jan 1") {
			t.Errorf("a snapshot without a time must not invent days: %s", trend)
		}
	}
}

func TestTrendDaysFollowUTCMidnight(t *testing.T) {
	midnight := time.Date(2027, 1, 2, 0, 0, 0, 0, time.UTC)
	runs := []store.RunSummary{
		trendRun("before", midnight.Add(-time.Second), measuredStep(1, 1, 1)),
		trendRun("at", midnight, measuredStep(2, 2, 2)),
	}
	at := newTrend(trendSnapshot(midnight.In(time.FixedZone("west", -5*3600)), runs...))
	if at.From != "Dec 27" || at.To != "Jan 2" {
		t.Fatalf("window = %s..%s", at.From, at.To)
	}
	days := at.Charts[0].Days
	if days[0].Date != "2026-12-27" || days[5].Amount.Text != "$1.00" || days[6].Amount.Text != "$2.00" {
		t.Errorf("days around midnight = %+v", days)
	}
	before := newTrend(trendSnapshot(midnight.Add(-time.Nanosecond), runs...))
	if before.To != "Jan 1" || before.Charts[0].Total.Text != "$1.00" {
		t.Errorf("window before midnight = %s..%s total %s", before.From, before.To, before.Charts[0].Total.Text)
	}
}

func TestTrendMetricSwitchWorksOfflineAndSurvivesUpdates(t *testing.T) {
	page := render(t, Input{Repository: "o/r", Snapshot: trendSnapshot(trendNow, weekRuns()...)})
	if !strings.Contains(page, pageAsset(t, "usage.js")) || strings.Contains(page, "fetch(") {
		t.Fatal("offline report must switch the metric with the embedded script alone")
	}
	script := pageAsset(t, "usage.js")
	requireAll(t, "usage script", script,
		`var usageView={tab:"provider",metric:"cost"};`,
		`root.querySelectorAll("[data-trend-metric]")`,
		`root.querySelectorAll("[data-trend-panel]")`,
		`buttons[i].setAttribute("aria-pressed",String(buttons[i].getAttribute("data-trend-metric")===usageView.metric));`,
		`panels[j].hidden=panels[j].getAttribute("data-trend-panel")!==usageView.metric;`,
		`usageView.metric=button.getAttribute("data-trend-metric");`,
		"applyTrend(root);",
	)
	if strings.Contains(script, "innerHTML") || strings.Contains(script, "textContent") {
		t.Error("the switch must only toggle the server-rendered charts")
	}

	server := NewServer(ServerOptions{Repository: "o/r"})
	server.Publish(trendSnapshot(trendNow, weekRuns()...))
	_, swap, ok := strings.Cut(liveResponse(t, server, "/"), "function swap(html){")
	if !ok || indexOrFail(t, swap, "applyUsage(next);") > indexOrFail(t, swap, `document.getElementById("view").replaceWith(next);`) {
		t.Error("the selected metric must be applied before the view is replaced")
	}
}

func TestTrendFitsNarrowScreens(t *testing.T) {
	css := pageAsset(t, "dashboard.css")
	requireAll(t, "usage styles", css,
		"grid-template-columns:repeat(7,minmax(0,1fr))",
		`[data-page="usage"] .trend-month,[data-page="usage"] .trend-wide{display:none}`,
		`[data-page="usage"] .trend-narrow{display:inline}`,
		`[data-page="usage"] .trend-day[data-state="partial"] rect{`,
		`[data-page="usage"] .usage-more>summary{padding:13px 0}`,
	)
	narrow := between(t, css, `[data-page="usage"] .trend-days{gap:var(--s-1)}`, "\n}\n")
	for _, lost := range []string{"border", ".breakdown"} {
		if strings.Contains(narrow, lost) {
			t.Errorf("phones change %q of the usage cards: %s", lost, narrow)
		}
	}
}

func TestTrendAmountsWithoutCentsNeverReadAsZero(t *testing.T) {
	for usd, want := range map[float64]string{0: "$0", 0.001: "<$1", 0.99: "<$1", 1: "$1", 31.24: "$31", 109.6: "$110", 999.7: "$1000", 1234.5: "$1234", 12345: "$12.3K"} {
		if got := wholeCost(usd); got != want {
			t.Errorf("wholeCost(%v) = %q, want %q", usd, got, want)
		}
	}
}
