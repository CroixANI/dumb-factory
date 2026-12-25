package dashboard

import (
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/store"
)

const recoveredCodex = `data-provider="codex" data-status="recovered"><span class="chip is-recovered"><span aria-hidden="true">✓</span>recovered</span><span class="mono">codex</span>`

var outcomeAttrs = regexp.MustCompile(`data-outcome="([a-z_]+)" data-count="(\d+)"`)

func taskOutcomes(t *testing.T, page string) string {
	t.Helper()
	var parts []string
	for _, m := range outcomeAttrs.FindAllStringSubmatch(countCard(t, page, "task-counts"), -1) {
		parts = append(parts, m[1]+"="+m[2])
	}
	return strings.Join(parts, " ")
}

func metricTile(label, value, state, sub, subClass string) string {
	valueClass := "stat-value"
	if state != "" {
		valueClass += " " + state
	}
	return `<div class="stat"><span class="label">` + label + `</span><span class="` + valueClass + `">` + value + `</span><span class="` + subClass + `">` + sub + `</span></div>`
}

func summaryPages(t *testing.T, snap *store.Snapshot, pauses []ProviderPause) map[string]string {
	t.Helper()
	pages := shellPages(t, "o/r", snap, pauses)
	if dashboardSection(t, pages["offline"], "summary") != dashboardSection(t, pages["live"], "summary") {
		t.Fatal("summary differs between live and offline views")
	}
	return pages
}

func TestSummaryEmptyState(t *testing.T) {
	server := NewServer(ServerOptions{Repository: "o/r", Slots: 2})
	pages := map[string]string{
		"offline": render(t, Input{Repository: "o/r", Slots: 2}),
		"live":    liveResponse(t, server, "/"),
	}
	if dashboardSection(t, pages["offline"], "summary") != dashboardSection(t, pages["live"], "summary") {
		t.Fatal("empty summary differs between live and offline views")
	}
	for mode, page := range pages {
		summary := dashboardSection(t, page, "summary")
		for _, want := range []string{
			`<span class="stat-value">0 / 2</span><span class="stat-sub">0 PRs waiting for merge</span>`,
			metricTile("Cost (USD)", "no data", "nodata", "0 steps", "stat-sub"),
			metricTile("Input tokens", "no data", "nodata", "0 steps", "stat-sub"),
			metricTile("Output tokens", "no data", "nodata", "0 steps", "stat-sub"),
			metricTile("Avg step duration", "no data", "nodata", "0 steps", "stat-sub"),
			`<span class="label">Tasks</span><span class="stat-value">0</span><span class="stat-sub">0 finished · 0 open</span>`,
			`<span class="label">Physical runs</span><span class="stat-value">0</span>`,
			`<p class="empty">No tasks recorded yet. Outcomes appear here when a slot picks up an issue.</p>`,
		} {
			if !strings.Contains(summary, want) {
				t.Errorf("%s: empty summary missing %q", mode, want)
			}
		}
		for _, unwanted := range []string{"$0.0000", `class="runbar"`, "data-outcome=", "measured on"} {
			if strings.Contains(summary, unwanted) {
				t.Errorf("%s: empty summary contains %q", mode, unwanted)
			}
		}
		providers := dashboardSection(t, page, "providers")
		if !strings.Contains(providers, `<p class="muted">No provider pause observed in this snapshot.</p>`) ||
			strings.Contains(providers, `class="pause"`) || strings.Contains(providers, "provider-list") {
			t.Errorf("%s: empty providers = %s", mode, providers)
		}
	}
}

func usageRun(id, cycle string, steps ...store.Step) store.RunSummary {
	r := cycleRun(id, cycle, 1, t0.Add(-time.Hour), store.StatusFailed)
	r.Steps = steps
	return r
}

func TestSummaryKeepsUnknownDistinctFromZero(t *testing.T) {
	mixed := groupedSnapshot(t0, []store.RunSummary{usageRun("mixed", "cycle-mixed",
		store.Step{Provider: "claude", Role: "coder", CostUSD: ptr(0.0), InputTokens: ptr[int64](10), DurationMS: 1000},
		store.Step{Provider: "codex", Role: "reviewer", InputTokens: ptr[int64](5), DurationMS: 3000},
	)})
	for mode, page := range summaryPages(t, mixed, nil) {
		summary := dashboardSection(t, page, "summary")
		for _, want := range []string{
			metricTile("Cost (USD)", "$0.0000", "", "partial, measured on 1 of 2 steps", "stat-sub partial"),
			metricTile("Input tokens", "15", "", "measured on 2 of 2 steps", "stat-sub"),
			metricTile("Output tokens", "unknown", "unknown", "measured on 0 of 2 steps", "stat-sub"),
			metricTile("Avg step duration", "2s", "", "2 steps", "stat-sub"),
		} {
			if !strings.Contains(summary, want) {
				t.Errorf("%s: mixed summary missing %q", mode, want)
			}
		}
	}

	zero := groupedSnapshot(t0, []store.RunSummary{usageRun("zero", "cycle-zero",
		store.Step{Provider: "claude", Role: "coder", CostUSD: ptr(0.0), InputTokens: ptr[int64](0), OutputTokens: ptr[int64](0)},
	)})
	for mode, page := range summaryPages(t, zero, nil) {
		summary := dashboardSection(t, page, "summary")
		for _, want := range []string{
			metricTile("Cost (USD)", "$0.0000", "", "measured on 1 of 1 step", "stat-sub"),
			metricTile("Input tokens", "0", "", "measured on 1 of 1 step", "stat-sub"),
			metricTile("Output tokens", "0", "", "measured on 1 of 1 step", "stat-sub"),
		} {
			if !strings.Contains(summary, want) {
				t.Errorf("%s: measured zero summary missing %q", mode, want)
			}
		}
		if strings.Contains(summary, `unknown</span><span class="stat-sub">measured`) || strings.Contains(summary, "no data") {
			t.Errorf("%s: measured zeros read as missing data", mode)
		}
	}

	unmeasured := groupedSnapshot(t0, []store.RunSummary{usageRun("none", "cycle-none", store.Step{Provider: "codex", Role: "coder"})})
	summary := dashboardSection(t, render(t, Input{Snapshot: unmeasured}), "summary")
	if !strings.Contains(summary, metricTile("Cost (USD)", "unknown", "unknown", "measured on 0 of 1 step", "stat-sub")) || strings.Contains(summary, "$0") {
		t.Errorf("unreported cost must read unknown, never zero: %s", summary)
	}
}

func TestTaskDistributionCountsTasksNotRetries(t *testing.T) {
	runs := []store.RunSummary{
		cycleRun("a1", "cycle-a", 1, t0.Add(-5*time.Hour), store.StatusFailed),
		cycleRun("a2", "cycle-a", 2, t0.Add(-4*time.Hour), store.StatusFailed),
		cycleRun("a3", "cycle-a", 3, t0.Add(-3*time.Hour), store.StatusFailed),
		cycleRun("b1", "cycle-b", 1, t0.Add(-2*time.Hour), store.StatusEscalated),
		cycleRun("c1", "cycle-c", 1, t0.Add(-time.Hour), store.StatusEscalated),
	}
	snap := groupedSnapshot(t0, runs)
	for mode, page := range summaryPages(t, snap, nil) {
		if got := taskOutcomes(t, page); got != "succeeded=0 failed=1 escalated=2 interrupted=0 waiting=0 running=0" {
			t.Errorf("%s: outcomes = %q, want one task per cycle", mode, got)
		}
		dist := countCard(t, page, "task-counts")
		for _, want := range []string{
			` data-total="3">`,
			`<div class="runbar" aria-hidden="true"><span class="is-failed share-7"></span><span class="is-escalated share-13"></span></div>`,
			`<span data-outcome="failed" data-count="1"><span class="is-failed" aria-hidden="true">✕</span>1 failed</span>`,
			`<span data-outcome="succeeded" data-count="0"><span class="is-succeeded" aria-hidden="true">✓</span>0 succeeded</span>`,
			"One entry per task. Retries add physical runs, not tasks.",
		} {
			if !strings.Contains(dist, want) {
				t.Errorf("%s: distribution missing %q in %s", mode, want, dist)
			}
		}
		if strings.Contains(dist, "data-outcome=\"unknown\"") || strings.Contains(dist, `class="empty"`) {
			t.Errorf("%s: distribution shows an absent outcome or the empty state", mode)
		}
		if !strings.Contains(countCard(t, page, "task-total"), `<span class="stat-value">3</span>`) ||
			!strings.Contains(countCard(t, page, "run-counts"), `<span class="stat-value">5</span><span class="stat-sub">0 succeeded · 3 failed · 2 escalated · 0 interrupted</span>`) {
			t.Errorf("%s: tiles = %s / %s, want 3 tasks over 5 runs", mode, countCard(t, page, "task-total"), countCard(t, page, "run-counts"))
		}
	}
}

func TestDistributionSharesAndOutcomes(t *testing.T) {
	share := func(d distributionView) string {
		var parts []string
		for _, o := range d.Outcomes {
			parts = append(parts, fmt.Sprintf("%s:%d/%d%s", o.Outcome, o.Count, o.Share, o.Glyph))
		}
		return strings.Join(parts, " ")
	}
	for _, tc := range []struct {
		name   string
		counts store.TaskCounts
		want   string
	}{
		{"empty", store.TaskCounts{}, "succeeded:0/0✓ failed:0/0✕ escalated:0/0↑ interrupted:0/0⊘ waiting:0/0‖ running:0/0●"},
		{"tiny share stays visible", store.TaskCounts{Total: 100, Succeeded: 99, Failed: 1}, "succeeded:99/20✓ failed:1/1✕ escalated:0/0↑ interrupted:0/0⊘ waiting:0/0‖ running:0/0●"},
		{"unknown only when present", store.TaskCounts{Total: 4, Waiting: 1, Running: 1, Unknown: 2}, "succeeded:0/0✓ failed:0/0✕ escalated:0/0↑ interrupted:0/0⊘ waiting:1/5‖ running:1/5● unknown:2/10?"},
	} {
		if got := share(newDistribution(tc.counts, 0)); got != tc.want {
			t.Errorf("%s: %s, want %s", tc.name, got, tc.want)
		}
	}
	d := newDistribution(store.TaskCounts{Total: 5, Succeeded: 2, Waiting: 1, Running: 2}, 2)
	if d.Total != 5 || d.Finished != 2 || d.Open != 3 {
		t.Errorf("distribution totals = %+v", d)
	}
}

func quotaPauses() (*store.Snapshot, []ProviderPause) {
	snap := shellSnapshot()
	observed := t0.Add(-time.Minute)
	snap.Availability = []store.ProviderAvailability{
		{Provider: "antigravity", Status: store.ProviderAvailable, ObservedAt: &observed, Slots: []int{}, Cycles: []string{}},
		{Provider: "codex", Status: store.ProviderProbing, Reason: "authentication", ReasonCode: store.PauseReasonAuthentication, ObservedAt: &observed, Slots: []int{}, Cycles: []string{"cycle-9"}},
		{Provider: "gemini", Status: store.ProviderUnknown, Slots: []int{}, Cycles: []string{}},
	}
	return snap, []ProviderPause{{Provider: "claude", Paused: true, Reason: "usage_limit", ObservedAt: t0, NextAttempt: t0.Add(time.Hour), Slots: []int{2, 1, 1}}}
}

func TestPauseNoticeShowsQuotaPause(t *testing.T) {
	snap, pauses := quotaPauses()
	pages := shellPages(t, "o/r", snap, pauses)
	for mode, page := range pages {
		providers := dashboardSection(t, page, "providers")
		if n := strings.Count(providers, `<div class="pause" `); n != 2 {
			t.Fatalf("%s: pause blocks = %d, want claude and codex", mode, n)
		}
		claude, codex, _ := strings.Cut(between(t, providers, `data-provider="claude"`, `<ul class="provider-list">`), `data-provider="codex"`)
		for _, want := range []string{
			` data-status="paused" data-reason="quota" data-retry-at="2026-12-18T11:30:00Z">`,
			`<span class="label">Provider</span><span class="pause-provider">claude</span><span class="chip is-paused"><span aria-hidden="true">‖</span>paused</span><span class="text-2">Quota exhausted · usage_limit</span>`,
			`Next attempt at <time datetime="2026-12-18T11:30:00Z">2026-12-18 11:30:00 UTC</time>`,
			`<span class="label">Waiting on it</span><span class="mono">affected slots: 1, 2</span>`,
			`<div class="pause-note">Provider reset <span class="unknown">unknown</span> · last observed at <time datetime="2026-12-18T10:30:00Z">`,
			"Recovery is pending until reported by a running factory.",
		} {
			if !strings.Contains(claude, want) {
				t.Errorf("%s: quota pause missing %q", mode, want)
			}
		}
		for _, want := range []string{
			` data-status="probing" data-reason="authentication">`,
			`<span class="chip is-probing"><span aria-hidden="true">↻</span>probing</span><span class="text-2">Authentication required · authentication</span>`,
			`Next attempt at <span class="unknown">unknown</span>`,
			`<span class="mono">affected cycles: cycle-9</span>`,
		} {
			if !strings.Contains(codex, want) {
				t.Errorf("%s: probing pause missing %q", mode, want)
			}
		}
		if strings.Contains(codex, "data-retry-at") || strings.Contains(codex, "data-deadline") {
			t.Errorf("%s: a pause without a known retry time must not count down", mode)
		}
		for _, want := range []string{
			`<li data-provider="antigravity" data-status="available"><span class="chip is-available"><span aria-hidden="true">✓</span>available</span><span class="mono">antigravity</span><span class="cov">observed at <time datetime="2026-12-18T10:29:00Z">`,
			`<li data-provider="gemini" data-status="unknown"><span class="chip is-unknown"><span aria-hidden="true">?</span>unknown</span><span class="mono">gemini</span><span class="cov">no availability evidence yet</span></li>`,
		} {
			if !strings.Contains(providers, want) {
				t.Errorf("%s: provider list missing %q", mode, want)
			}
		}
		if strings.Contains(providers, "No provider pause observed") {
			t.Errorf("%s: a pause is shown together with the empty state", mode)
		}
	}
	countdown := `<span class="big" data-deadline="2026-12-18T11:30:00Z">at 2026-12-18 11:30:00 UTC</span>`
	if !strings.Contains(pages["live"], countdown) {
		t.Error("live pause lacks the countdown")
	}
	if strings.Contains(pages["offline"], `class="big"`) {
		t.Error("offline pause shows a countdown element")
	}

	bare := render(t, Input{Providers: []ProviderPause{{Provider: "claude", Paused: true, Reason: "connection reset", ObservedAt: t0}}})
	for _, want := range []string{`data-reason="unknown">`, "Cause unknown · connection reset", `<span class="unknown">no affected work recorded</span>`} {
		if !strings.Contains(bare, want) {
			t.Errorf("pause without affected work missing %q", want)
		}
	}
}

func TestDisconnectedLiveViewKeepsPauseAndSummary(t *testing.T) {
	snap, pauses := quotaPauses()
	pages := shellPages(t, "o/r", snap, pauses)
	live, offline := pages["live"], pages["offline"]
	for _, want := range []string{
		`<div class="banner" id="connection" role="status" hidden><strong>⚠ Connection lost</strong>`,
		`<span class="badge is-lost" data-mode="lost" hidden>`,
	} {
		if !strings.Contains(live, want) {
			t.Errorf("live page lacks the disconnected state %q", want)
		}
	}
	ticker := regexp.MustCompile(`<span class="big" data-deadline="[^"]+">[^<]*</span>`)
	if ticker.ReplaceAllString(dashboardSection(t, live, "providers"), "") != dashboardSection(t, offline, "providers") {
		t.Error("live pause block differs from the offline report beyond the countdown")
	}
	if dashboardSection(t, live, "summary") != dashboardSection(t, offline, "summary") {
		t.Error("live summary differs from the offline report")
	}
	failure := between(t, live, "}catch(err){", "}finally{")
	if !strings.Contains(failure, "connection(true);") || strings.Contains(failure, "replaceWith") || strings.Contains(failure, "innerHTML") || strings.Contains(failure, "swap(") {
		t.Errorf("a failed poll must keep the last snapshot on screen: %s", failure)
	}
	for _, want := range []string{"setInterval(tick,1000)", `"due now; waiting for the factory to report recovery"`} {
		if !strings.Contains(live, want) {
			t.Errorf("live countdown missing %q", want)
		}
	}
}

func TestSummaryAndPauseStylesUseComponentClasses(t *testing.T) {
	panel := pageAsset(t, "factory-panel.css")
	for _, rule := range []string{
		".stats{", ".stat-value.unknown,.stat-value.nodata{", ".stat-sub.partial{", ".distribution{", ".distribution-head{",
		".runbar>span{background:currentColor;flex:1 1 0", ".legend>span{", ".pauses{", ".pause>.pause-note{grid-column:1/-1",
		".pause-provider{", ".pause .chip{", ".provider-list{", ".provider-list li{", ".empty{",
	} {
		if !strings.Contains(panel, rule) {
			t.Errorf("factory-panel.css missing %q", rule)
		}
	}
	for share := 1; share <= distributionShares; share++ {
		if rule := fmt.Sprintf(".share-%d{flex-grow:%d}", share, share); !strings.Contains(panel, rule) {
			t.Errorf("factory-panel.css missing %q", rule)
		}
	}
	states := []string{"available", "recovered", "paused", "probing", "unknown"}
	for _, o := range newDistribution(store.TaskCounts{Total: 1, Unknown: 1}, 0).Outcomes {
		states = append(states, o.Outcome)
	}
	for _, state := range states {
		if !regexp.MustCompile(`\.is-` + state + `[,{]`).MatchString(panel) {
			t.Errorf("factory-panel.css lacks a colour for .is-%s", state)
		}
	}
	blocks := pageAsset(t, "dashboard.css")
	for _, stale := range []string{".notice{", ".card{", ".cards{"} {
		if strings.Contains(blocks, stale) {
			t.Errorf("dashboard.css keeps the replaced rule %q", stale)
		}
	}
	for status := range providerGlyphs {
		if pauseView := newPause(providerEntry{Provider: "p", Status: status}); pauseView.Glyph == "" || pauseView.ReasonLabel == "" {
			t.Errorf("status %s renders without a glyph or reason: %+v", status, pauseView)
		}
	}
	if odd := newPause(providerEntry{Provider: "p", Status: "mystery"}); odd.Glyph != "?" || odd.ReasonLabel != "Cause unknown" {
		t.Errorf("unexpected status = %+v, want the unknown glyph and cause", odd)
	}
}
