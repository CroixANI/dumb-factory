package dashboard

import (
	"regexp"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/store"
)

func pausedRows(page string) int {
	return strings.Count(page, `limit-paused" data-provider="`)
}

func limitRow(t *testing.T, page, provider, group string) string {
	t.Helper()
	marker := ` data-provider="` + provider + `"`
	if group != "" {
		marker += ` data-group="` + group + `"`
	}
	limits := dashboardSection(t, page, "limits")
	at := indexOrFail(t, limits, marker+` data-status="`)
	if strings.Count(limits, marker+` data-status="`) != 1 {
		t.Fatalf("limit row %s %s is repeated", provider, group)
	}
	start := strings.LastIndex(limits[:at], "<li ")
	return limits[start : at+indexOrFail(t, limits[at:], "</li>")]
}

func limitWindow(kind string, used float64, reset time.Time) store.LimitWindow {
	duration := store.LimitWindow5hSeconds
	if kind == store.LimitWindowWeekly {
		duration = store.LimitWindowWeeklySeconds
	}
	return store.LimitWindow{Kind: kind, UsedPercent: &used, DurationSeconds: duration, ResetsAt: &reset}
}

func limitPair(used5h float64, reset5h time.Time, usedWeekly float64, resetWeekly time.Time) []store.LimitWindow {
	return []store.LimitWindow{limitWindow(store.LimitWindow5h, used5h, reset5h), limitWindow(store.LimitWindowWeekly, usedWeekly, resetWeekly)}
}

func limitsSnapshot(limits ...store.ProviderLimits) *store.Snapshot {
	return &store.Snapshot{GeneratedAt: t0, ProviderLimits: limits}
}

func available(provider string) store.ProviderAvailability {
	observed := t0.Add(-time.Minute)
	return store.ProviderAvailability{Provider: provider, Status: store.ProviderAvailable, ObservedAt: &observed, Slots: []int{}, Cycles: []string{}}
}

func TestLimitRowShowsBothWindowsAndTheBar(t *testing.T) {
	snap := limitsSnapshot(store.ProviderLimits{Provider: "codex", ObservedAt: t0.Add(-10 * time.Minute), Windows: limitPair(39.25, t0.Add(80*time.Minute), 15, t0.Add(72*time.Hour))})
	snap.Availability = []store.ProviderAvailability{available("codex")}
	for mode, page := range shellPages(t, "o/r", snap, nil) {
		row := limitRow(t, page, "codex", "")
		requireAll(t, mode+" limits", row,
			`<li class="limit" data-provider="codex" data-status="available" title="read at 2026-12-18 10:20:00 UTC">`,
			`<strong class="mono limit-name">codex</strong><span class="mono limit-used"><span>5h 39%</span> · <span>wk 15%</span></span>`,
			`<svg class="limit-bar" role="meter" aria-label="codex 5-hour window" aria-valuemin="0" aria-valuemax="100" aria-valuenow="39.25" aria-valuetext="39% used, 70% of the window elapsed">`,
			`<rect class="limit-fill" y="3" width="39.25%" height="5"/><rect class="limit-tick" x="70.00%" width="2" height="11"/>`,
			`5h resets <time datetime="2026-12-18T11:50:00Z" title="2026-12-18 11:50:00 UTC" data-clock="2026-12-18T10:30:00Z">11:50 UTC</time>`,
			`wk resets <time datetime="2026-12-21T10:30:00Z" title="2026-12-21 10:30:00 UTC" data-clock="2026-12-18T10:30:00Z">2026-12-21 10:30 UTC</time>`,
		)
		if n := strings.Count(row, `<p class="limit-note">`); n != 1 || strings.Contains(row, `class="chip`) || strings.Contains(row, "limit-status") || strings.Contains(row, "observed at") {
			t.Errorf("%s: a normal row has %d reset lines or shows its status: %s", mode, n, row)
		}
		if strings.Contains(row, "no data yet") || strings.Contains(row, "at this pace") {
			t.Errorf("%s: collected limits on pace look missing or urgent: %s", mode, row)
		}
	}
}

func TestLimitRowsWithoutCollectedData(t *testing.T) {
	used := 50.0
	snap := limitsSnapshot(
		store.ProviderLimits{Provider: "empty", ObservedAt: t0},
		store.ProviderLimits{Provider: "other", ObservedAt: t0, Windows: []store.LimitWindow{{Kind: "1h", UsedPercent: &used}}},
	)
	snap.Availability = []store.ProviderAvailability{available("claude"), {Provider: "codex", Status: store.ProviderUnknown}}
	for mode, page := range shellPages(t, "o/r", snap, nil) {
		for _, provider := range []string{"claude", "codex", "empty", "other"} {
			row := limitRow(t, page, provider, "")
			requireAll(t, mode+" uncollected limits", row, `<li class="limit" `,
				`<span>5h 0%</span> · <span>wk 0%</span> <span class="no-data-yet">no data yet</span></span>`,
				`aria-label="`+provider+` 5-hour window"`,
				`aria-valuenow="0" aria-valuetext="no data yet"><rect class="limit-track" y="3" width="100%" height="5"/><rect class="limit-fill" y="3" width="0%" height="5"/></svg>`)
			if strings.Count(row, "no data yet") != 2 || strings.Contains(row, "limit-tick") || strings.Contains(row, "resets") || strings.Contains(row, "read at") {
				t.Errorf("%s: uncollected limits invent values or repeat the label: %s", mode, row)
			}
		}
		if strings.Contains(page, `id="attention"`) {
			t.Errorf("%s: missing limits need attention", mode)
		}
	}
}

const limitUsed = `<span class="mono limit-used">`

func requireWeeklyOnly(t *testing.T, stage, row string) {
	t.Helper()
	if strings.Contains(row, "5h") || strings.Contains(row, "5-hour") {
		t.Errorf("%s: a window that the reading lacks is mentioned: %s", stage, row)
	}
}

func TestLimitRowShowsOnlyTheReportedWindows(t *testing.T) {
	reset := t0.Add(time.Hour)
	unmeasured := store.LimitWindow{Kind: store.LimitWindow5h, DurationSeconds: store.LimitWindow5hSeconds, ResetsAt: &reset}
	week := limitWindow(store.LimitWindowWeekly, 0, t0.Add(72*time.Hour))
	hours := limitWindow(store.LimitWindow5h, 0, reset)
	snap := limitsSnapshot(
		store.ProviderLimits{Provider: "a", ObservedAt: t0, Windows: []store.LimitWindow{unmeasured, week}},
		store.ProviderLimits{Provider: "b", ObservedAt: t0, Windows: []store.LimitWindow{hours}},
		store.ProviderLimits{Provider: "c", ObservedAt: t0, Windows: []store.LimitWindow{week, hours}},
	)
	for mode, page := range shellPages(t, "o/r", snap, nil) {
		first := limitRow(t, page, "a", "")
		requireAll(t, mode+" null five-hour percentage", first, limitUsed+`<span>5h 0%</span> <span class="no-data-yet">no data yet</span> · <span>wk 0%</span></span>`,
			`aria-label="a 5-hour window"`, `aria-valuetext="no data yet"`, "5h resets <time", "wk resets <time")
		if strings.Contains(first, "limit-tick") || strings.Contains(first, "0% used") {
			t.Errorf("%s: a null percentage reads as measured: %s", mode, first)
		}
		hoursOnly := limitRow(t, page, "b", "")
		requireAll(t, mode+" five-hour window only", hoursOnly, limitUsed+`<span>5h 0%</span></span></div>`,
			`aria-label="b 5-hour window"`, `aria-valuetext="0% used, 80% of the window elapsed"`, `<p class="limit-note">5h resets <time`)
		if strings.Contains(hoursOnly, "wk ") || strings.Contains(hoursOnly, "weekly") || strings.Contains(hoursOnly, "no data yet") {
			t.Errorf("%s: a window that the reading lacks is mentioned: %s", mode, hoursOnly)
		}
		both := limitRow(t, page, "c", "")
		requireAll(t, mode+" both windows", both, limitUsed+`<span>5h 0%</span> · <span>wk 0%</span></span>`, `aria-label="c 5-hour window"`)
		if strings.Contains(both, "no data yet") {
			t.Errorf("%s: a measured zero carries the label: %s", mode, both)
		}
	}
}

func TestLimitRowWithOnlyAWeeklyWindow(t *testing.T) {
	snap := limitsSnapshot(store.ProviderLimits{Provider: "codex", ObservedAt: t0, Windows: []store.LimitWindow{limitWindow(store.LimitWindowWeekly, 7, t0.Add(72*time.Hour))}})
	for mode, page := range shellPages(t, "o/r", snap, nil) {
		row := limitRow(t, page, "codex", "")
		requireAll(t, mode+" weekly only", row, `<li class="limit" `,
			`<strong class="mono limit-name">codex</strong>`+limitUsed+`<span>wk 7%</span></span></div>`,
			`<svg class="limit-bar" role="meter" aria-label="codex weekly window" aria-valuemin="0" aria-valuemax="100" aria-valuenow="7" aria-valuetext="7% used, 57% of the window elapsed">`,
			`<rect class="limit-fill" y="3" width="7%" height="5"/><rect class="limit-tick" x="57.14%" width="2" height="11"/>`,
			`<p class="limit-note">wk resets <time datetime="2026-12-21T10:30:00Z"`, ` title="read at 2026-12-18 10:30:00 UTC">`)
		requireWeeklyOnly(t, mode, row)
		if strings.Contains(row, "no data yet") || strings.Contains(page, `id="attention"`) {
			t.Errorf("%s: a weekly window on pace looks missing or urgent: %s", mode, row)
		}
	}
}

func TestWeeklyOnlyRowAheadOfPaceOrFull(t *testing.T) {
	week := func(provider string, used float64) store.ProviderLimits {
		return store.ProviderLimits{Provider: provider, ObservedAt: t0, Windows: []store.LimitWindow{limitWindow(store.LimitWindowWeekly, used, t0.Add(100*time.Hour))}}
	}
	for mode, page := range shellPages(t, "o/r", limitsSnapshot(week("ahead", 60), week("full", 100)), nil) {
		ahead, full := limitRow(t, page, "ahead", ""), limitRow(t, page, "full", "")
		projection := `limit ~<time datetime="2026-12-20T07:50:00Z" title="2026-12-20 07:50:00 UTC" data-clock="2026-12-18T10:30:00Z">2026-12-20 07:50 UTC</time> at this pace`
		requireAll(t, mode+" ahead", ahead, `<li class="limit limit-alert" `, limitUsed+`<span class="limit-strong">wk 60%</span></span></div>`,
			`aria-label="ahead weekly window"`, `aria-valuenow="60"`, `wk resets <time datetime="2026-12-22T14:30:00Z"`, `</time> · <span class="limit-strong">`+projection+"</span></p>")
		requireAll(t, mode+" full", full, `<li class="limit limit-alert" `, limitUsed+`<span class="limit-strong">wk 100%</span></span></div>`,
			`aria-label="full weekly window"`, `<rect class="limit-fill" y="3" width="100%" height="5"/>`)
		requireWeeklyOnly(t, mode, ahead)
		requireWeeklyOnly(t, mode, full)
		attention := dashboardSection(t, page, "attention")
		requireAll(t, mode+" attention", attention, `<span class="mono">ahead</span> wk at 60% · <span class="attention-time">`+projection)
		if strings.Count(attention, "<li ") != 1 || strings.Contains(attention, "5h") {
			t.Errorf("%s: want one weekly line: %s", mode, attention)
		}
	}
}

func TestWeeklyOnlyRowWithoutAPercentage(t *testing.T) {
	reset := t0.Add(72 * time.Hour)
	snap := limitsSnapshot(store.ProviderLimits{Provider: "codex", ObservedAt: t0, Windows: []store.LimitWindow{
		{Kind: store.LimitWindowWeekly, DurationSeconds: store.LimitWindowWeeklySeconds, ResetsAt: &reset},
	}})
	for mode, page := range shellPages(t, "o/r", snap, nil) {
		row := limitRow(t, page, "codex", "")
		requireAll(t, mode+" unknown weekly share", row, limitUsed+`<span>wk 0%</span> <span class="no-data-yet">no data yet</span></span></div>`,
			`aria-label="codex weekly window" aria-valuemin="0" aria-valuemax="100" aria-valuenow="0" aria-valuetext="no data yet"`,
			`<p class="limit-note">wk resets <time`)
		requireWeeklyOnly(t, mode, row)
		if strings.Contains(row, "limit-tick") {
			t.Errorf("%s: an unknown share has a tick: %s", mode, row)
		}
	}
}

func TestPausedWeeklyOnlyRow(t *testing.T) {
	snap := limitsSnapshot(store.ProviderLimits{Provider: "codex", ObservedAt: t0, Windows: []store.LimitWindow{limitWindow(store.LimitWindowWeekly, 7, t0.Add(72*time.Hour))}})
	pause := ProviderPause{Provider: "codex", Paused: true, Reason: "usage_limit", ObservedAt: t0, NextAttempt: t0.Add(time.Hour), Slots: []int{1}}
	for mode, page := range shellPages(t, "o/r", snap, []ProviderPause{pause}) {
		row := limitRow(t, page, "codex", "")
		requireAll(t, mode+" paused weekly only", row, `<li class="limit limit-alert limit-paused"`, limitUsed+`<span>wk 7%</span></span></div>`,
			`aria-label="codex weekly window"`, "Next attempt at", "Provider reset", "affected slots: 1", "Quota exhausted")
		requireWeeklyOnly(t, mode, row)
	}
}

func TestLimitRowsPerModelGroup(t *testing.T) {
	snap := limitsSnapshot(
		store.ProviderLimits{Provider: "antigravity", Group: "claude-gpt", Label: "Claude/GPT", ObservedAt: t0, Windows: limitPair(100, t0.Add(30*time.Minute), 88, t0.Add(10*time.Hour))},
		store.ProviderLimits{Provider: "antigravity", Group: "gemini", Label: "Gemini", ObservedAt: t0, Windows: limitPair(12, t0.Add(time.Hour), 30, t0.Add(10*time.Hour))},
	)
	pause := ProviderPause{Provider: "antigravity", Paused: true, Reason: "usage_limit", ObservedAt: t0, NextAttempt: t0.Add(time.Hour), Slots: []int{1}}
	pause.Groups = []string{"claude-gpt"}
	for mode, page := range shellPages(t, "o/r", snap, []ProviderPause{pause}) {
		paused, free := limitRow(t, page, "antigravity", "claude-gpt"), limitRow(t, page, "antigravity", "gemini")
		requireAll(t, mode+" paused group", paused, `<li class="limit limit-alert limit-paused"`, "antigravity · Claude/GPT", "5h 100%", "Next attempt at")
		requireAll(t, mode+" other group", free, `<li class="limit" `, "antigravity · Gemini", "5h 12%", `data-status="unknown"`)
		if pausedRows(page) != 1 || strings.Contains(free, "Next attempt") {
			t.Errorf("%s: the pause of one group reached another row: %s", mode, free)
		}
	}
	pause.Groups = nil
	if n := pausedRows(render(t, Input{Snapshot: snap, Providers: []ProviderPause{pause}})); n != 2 {
		t.Errorf("a provider-wide pause marks %d rows, want both groups", n)
	}
	pause.Groups = []string{"other"}
	page := render(t, Input{Snapshot: snap, Providers: []ProviderPause{pause}})
	requireAll(t, "paused group without limits", limitRow(t, page, "antigravity", "other"), "antigravity · other", `<span>5h 0%</span> · <span>wk 0%</span> <span class="no-data-yet">no data yet</span></span>`,
		`aria-label="antigravity · other 5-hour window"`, "affected slots: 1", "Quota exhausted")
	if pausedRows(page) != 1 {
		t.Errorf("paused rows = %d, want only the group without limits", pausedRows(page))
	}
}

func TestLimitRowOutOfDateWindow(t *testing.T) {
	snap := limitsSnapshot(store.ProviderLimits{Provider: "claude", ObservedAt: t0.Add(-3 * time.Hour), Windows: limitPair(90, t0, 100, t0.Add(-time.Hour))})
	for mode, page := range shellPages(t, "o/r", snap, nil) {
		row := limitRow(t, page, "claude", "")
		requireAll(t, mode+" expired window", row, `<li class="limit" `, `<span>5h 90%</span> <span class="limit-old">out of date</span>`,
			`<span>wk 100%</span> <span class="limit-old">out of date</span>`, `aria-valuetext="90% used, out of date"`, "5h window ended <time")
		if strings.Contains(row, "at this pace") || strings.Contains(row, "limit-tick") || strings.Contains(page, `id="attention"`) {
			t.Errorf("%s: an expired window still projects: %s", mode, row)
		}
	}
}

func TestLimitRowProjectsWindowsAheadOfPace(t *testing.T) {
	snap := limitsSnapshot(store.ProviderLimits{Provider: "claude", ObservedAt: t0, Windows: limitPair(72, t0.Add(177*time.Minute), 60, t0.Add(100*time.Hour))})
	for mode, page := range shellPages(t, "o/r", snap, nil) {
		row, attention := limitRow(t, page, "claude", ""), dashboardSection(t, page, "attention")
		hours := `limit ~<time datetime="2026-12-18T11:17:50Z" title="2026-12-18 11:17:50 UTC" data-clock="2026-12-18T10:30:00Z">11:17 UTC</time> at this pace`
		week := `<time datetime="2026-12-20T07:50:00Z" title="2026-12-20 07:50:00 UTC" data-clock="2026-12-18T10:30:00Z">2026-12-20 07:50 UTC</time> at this pace`
		requireAll(t, mode+" projection", row, `<li class="limit limit-alert" `, `<span class="limit-strong">5h 72%</span>`,
			`<p class="limit-note">5h resets <time datetime="2026-12-18T13:27:00Z"`, `</time> · <span class="limit-strong">`+hours+`</span> · wk resets <time datetime="2026-12-22T14:30:00Z"`,
			`</time> · <span class="limit-strong">limit ~`+week+"</span></p>")
		requireAll(t, mode+" attention", attention, `<span class="mono">claude</span> 5h at 72% · <span class="attention-time">`+hours, `<span class="mono">claude</span> wk at 60% · <span class="attention-time">limit ~`+week)
		if strings.Count(attention, "<li ") != 2 {
			t.Errorf("%s: want one line per window: %s", mode, attention)
		}
	}
}

func TestLimitsEscapeUntrustedText(t *testing.T) {
	evil := `"><img src=x onerror="x">`
	limits := store.ProviderLimits{Provider: evil, Group: evil, Label: evil, ObservedAt: t0, Windows: limitPair(72, t0.Add(177*time.Minute), 1, t0.Add(time.Hour))}
	pauses := []ProviderPause{{Provider: evil, Groups: []string{evil}, Paused: true, Reason: evil, ObservedAt: t0, Slots: []int{1}}}
	snap := shellSnapshot()
	snap.ProviderLimits = []store.ProviderLimits{limits}
	for mode, page := range shellPages(t, "o/r", snap, pauses) {
		for _, id := range []string{"attention", "active", "limits"} {
			body := dashboardSection(t, page, id)
			if strings.Contains(body, "<img") || !strings.Contains(body, "&#34;&gt;&lt;img") {
				t.Errorf("%s: block %s does not escape provider text: %s", mode, id, body)
			}
		}
	}
}

func TestLimitRowUnknownResetHasNoProjection(t *testing.T) {
	used := 85.0
	page := render(t, Input{Snapshot: limitsSnapshot(store.ProviderLimits{Provider: "claude", ObservedAt: t0, Windows: []store.LimitWindow{{Kind: store.LimitWindow5h, UsedPercent: &used}}})})
	row := limitRow(t, page, "claude", "")
	requireAll(t, "unknown reset", row, `5h resets <span class="unknown">unknown</span>`, `aria-valuetext="85% used"`)
	if strings.Contains(row, "at this pace") || strings.Contains(row, "limit-tick") || strings.Contains(page, `id="attention"`) {
		t.Errorf("a window without a reset time has a projection: %s", row)
	}
}

func TestLimitRowKeepsAResetWithoutAPercentage(t *testing.T) {
	future, passed := t0.Add(time.Hour), t0.Add(-time.Hour)
	snap := limitsSnapshot(store.ProviderLimits{Provider: "codex", ObservedAt: t0.Add(-time.Minute), Windows: []store.LimitWindow{
		{Kind: store.LimitWindow5h, DurationSeconds: store.LimitWindow5hSeconds, ResetsAt: &future},
		{Kind: store.LimitWindowWeekly, DurationSeconds: store.LimitWindowWeeklySeconds, ResetsAt: &passed},
	}})
	for mode, page := range shellPages(t, "o/r", snap, nil) {
		row := limitRow(t, page, "codex", "")
		requireAll(t, mode+" limits", row, "no data yet", `5h resets <time datetime="2026-12-18T11:30:00Z"`,
			`wk window ended <time datetime="2026-12-18T09:30:00Z"`, ` title="read at 2026-12-18 10:29:00 UTC">`)
		if strings.Contains(row, "out of date") || strings.Contains(row, "at this pace") {
			t.Errorf("%s: a missing percentage looks measured: %s", mode, row)
		}
	}
}

func shortLine(row string) string {
	_, line, ok := strings.Cut(row, `<p class="limit-short`)
	if !ok {
		return ""
	}
	line, _, _ = strings.Cut(line, "</p>")
	return timeTag.ReplaceAllString(line, "$1")
}

var timeTag = regexp.MustCompile(`<time datetime="([^"]+)"[^>]*>[^<]*</time>`)

func TestShortLimitLine(t *testing.T) {
	hours := func(used float64, reset time.Time) store.LimitWindow {
		return limitWindow(store.LimitWindow5h, used, reset)
	}
	week := limitWindow(store.LimitWindowWeekly, 15, t0.Add(72*time.Hour))
	passed := limitWindow(store.LimitWindowWeekly, 15, t0.Add(-time.Hour))
	noReset := hours(85, t0)
	noReset.ResetsAt = nil
	cases := map[string]struct {
		windows []store.LimitWindow
		want    string
	}{
		"usual":        {[]store.LimitWindow{hours(39, t0.Add(80*time.Minute)), week}, `">5h resets 2026-12-18T11:50:00Z`},
		"weekly-only":  {[]store.LimitWindow{week}, `">wk resets 2026-12-21T10:30:00Z`},
		"unknown-5h":   {[]store.LimitWindow{noReset, week}, `">wk resets 2026-12-21T10:30:00Z`},
		"unknown-both": {[]store.LimitWindow{noReset}, `">5h resets <span class="unknown">unknown</span>`},
		"ahead":        {[]store.LimitWindow{hours(72, t0.Add(177*time.Minute)), week}, ` limit-short-ahead">5h resets 2026-12-18T13:27:00Z · limit ~2026-12-18T11:17:50Z at this pace`},
		"weekly-ahead": {[]store.LimitWindow{hours(1, t0.Add(time.Hour)), limitWindow(store.LimitWindowWeekly, 60, t0.Add(100*time.Hour))}, ` limit-short-ahead">wk resets 2026-12-22T14:30:00Z · limit ~2026-12-20T07:50:00Z at this pace`},
		"ended":        {[]store.LimitWindow{hours(90, t0.Add(-time.Hour))}, `">5h window ended 2026-12-18T09:30:00Z`},
		"ended-weekly": {[]store.LimitWindow{hours(39, t0.Add(80*time.Minute)), passed}, `">5h resets 2026-12-18T11:50:00Z · wk window ended 2026-12-18T09:30:00Z`},
		"no-reading":   {nil, ""},
	}
	var limits []store.ProviderLimits
	for name, c := range cases {
		limits = append(limits, store.ProviderLimits{Provider: name, ObservedAt: t0, Windows: c.windows})
	}
	for mode, page := range shellPages(t, "o/r", limitsSnapshot(limits...), nil) {
		for name, c := range cases {
			if got := shortLine(limitRow(t, page, name, "")); got != c.want {
				t.Errorf("%s, %s: short line = %q, want %q", mode, name, got, c.want)
			}
		}
	}
}

func TestShortLimitLineOfAPausedRow(t *testing.T) {
	snap := limitsSnapshot(store.ProviderLimits{Provider: "codex", ObservedAt: t0, Windows: limitPair(72, t0.Add(177*time.Minute), 15, t0.Add(-time.Hour))})
	pause := ProviderPause{Provider: "codex", Paused: true, Reason: "usage_limit", ObservedAt: t0, NextAttempt: t0.Add(time.Hour)}
	server := NewServer(ServerOptions{Repository: "o/r"})
	server.Publish(snap)
	server.SetProviders([]ProviderPause{pause})
	for mode, page := range map[string]string{
		"offline": render(t, Input{Repository: "o/r", Snapshot: snap, Providers: []ProviderPause{pause}}),
		"live":    liveResponse(t, server, "/"),
	} {
		want := `"><span class="chip is-paused"><span aria-hidden="true">‖</span>paused</span> next attempt 2026-12-18T11:30:00Z`
		if mode == "live" {
			want += `<span class="ticker" data-deadline="2026-12-18T11:30:00Z"></span>`
		}
		want += ` · wk window ended 2026-12-18T09:30:00Z`
		if got := shortLine(limitRow(t, page, "codex", "")); got != want {
			t.Errorf("%s: short line = %q, want %q", mode, got, want)
		}
	}
}
