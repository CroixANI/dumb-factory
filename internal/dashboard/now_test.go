package dashboard

import (
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/store"
)

func waitingSlots(t *testing.T) (*store.Snapshot, []ProviderPause) {
	t.Helper()
	first, second := slotCodingRun(), slotCodingRun()
	second.RunID, second.CycleID, second.IssueNumber, second.Slot, second.IssueTitle = "run-8", "cycle-8", 8, 2, "Second task"
	snap := groupedSnapshot(slotAt(30), []store.RunSummary{first, second})
	snap.ProviderLimits = []store.ProviderLimits{{Provider: "antigravity", Group: "claude-gpt", Label: "Claude/GPT", ObservedAt: slotAt(30)}}
	return snap, []ProviderPause{{
		Provider: "antigravity", Groups: []string{"claude-gpt"}, Paused: true, Reason: "usage_limit",
		ObservedAt: slotAt(29), NextAttempt: slotAt(40), Slots: []int{1, 2}, Runs: []string{"run-7", "run-8"},
	}}
}

func pausedPages(t *testing.T, slots int, snap *store.Snapshot, pauses []ProviderPause) map[string]string {
	t.Helper()
	server := NewServer(ServerOptions{Repository: "o/r", Slots: slots})
	server.Publish(snap)
	server.SetProviders(pauses)
	return map[string]string{
		"offline": render(t, Input{Repository: "o/r", Slots: slots, Snapshot: snap, Providers: pauses}),
		"live":    liveResponse(t, server, "/"),
	}
}

func TestAttentionNamesEveryWaitingSlot(t *testing.T) {
	snap, pauses := waitingSlots(t)
	resumes := `resumes <time datetime="2026-12-18T09:40:00Z" title="2026-12-18 09:40:00 UTC" data-clock="2026-12-18T09:30:00Z">09:40 UTC</time>`
	for mode, page := range pausedPages(t, 4, snap, pauses) {
		until := resumes
		if mode == "live" {
			until += `<span class="ticker" data-deadline="2026-12-18T09:40:00Z"></span>`
		}
		attention := dashboardSection(t, page, "attention")
		requireAll(t, mode+" attention", attention,
			`<a class="mono" href="#task=cycle-7" data-task-link="attention:slot:1:cycle-7">#7</a> waiting on antigravity Claude/GPT · Quota exhausted · <span class="attention-time">`+until+`</span></li>`,
			`<a class="mono" href="#task=cycle-8" data-task-link="attention:slot:2:cycle-8">#8</a> waiting on antigravity Claude/GPT · Quota exhausted · <span class="attention-time">`+until+`</span></li>`)
		if n := strings.Count(attention, "<li "); n != 2 {
			t.Errorf("%s: attention lines = %d, want one per slot", mode, n)
		}
		active := dashboardSection(t, page, "active")
		requireAll(t, mode+" waiting slot", slotArticle(t, active, 1), ` data-state="waiting"`,
			`<p class="slot-wait">Waiting for antigravity Claude/GPT · Quota exhausted · `+until+`</p>`)
		for _, slot := range []int{3, 4} {
			requireAll(t, mode+" free slots", slotArticle(t, active, slot), fmt.Sprintf(`<span class="label">Slot %d</span>`, slot),
				`<span class="chip is-free"><span aria-hidden="true">○</span>free</span>`, "Free. Picks up the next labeled issue.")
		}
		if strings.Contains(page, `data-deadline="`) != (mode == "live") {
			t.Errorf("%s: only the live view may count down", mode)
		}
	}
}

func TestAttentionIsAbsentWithoutAReason(t *testing.T) {
	recovered := []ProviderPause{{Provider: "claude", ObservedAt: t0, Slots: []int{1}}}
	idle := []ProviderPause{{Provider: "claude", Paused: true, Reason: "usage_limit", ObservedAt: t0}}
	for name, pauses := range map[string][]ProviderPause{"nothing": nil, "recovered": recovered, "pause without a slot": idle} {
		snap := shellSnapshot()
		if name == "recovered" {
			snap.Availability = []store.ProviderAvailability{{Provider: "claude", Status: store.ProviderPaused, Slots: []int{1}}}
		}
		for mode, page := range shellPages(t, "o/r", snap, pauses) {
			if strings.Contains(page, `id="attention"`) || strings.Contains(page, `class="slot-wait"`) {
				t.Errorf("%s, %s: an attention block without a waiting slot", name, mode)
			}
		}
	}
	if strings.Contains(render(t, Input{}), `id="attention"`) {
		t.Error("an empty page asks for attention")
	}
}

func TestCompactSlotRowsOpenTheTaskPage(t *testing.T) {
	run := slotFixRun()
	waiting := fullWaitingRun()
	snap := groupedSnapshot(slotAt(30), []store.RunSummary{run, waiting})
	for mode, page := range slotPages(t, 1, snap) {
		card := slotArticle(t, dashboardSection(t, page, "active"), 1)
		requireAll(t, mode+" slot row", card,
			`<a class="mono row-task" href="#task=cycle-7" data-task-link="row:slot:1:cycle-7">#7</a>`,
			`<span class="mono row-elapsed"><span class="sr-only">Elapsed </span><span data-since="2026-12-18T09:00:00Z">30m</span></span>`)
		merge := dashboardSection(t, page, "waiting")
		requireAll(t, mode+" waiting row", merge, `data-task-link="row:waiting:cycle-archive-w"`,
			`<span class="row-pr" data-key="waiting-pr-row:cycle-archive-w"><a class="mono" href="`+fullWaitingPR+`" target="_blank" rel="noopener">PR #43 <span aria-hidden="true">↗</span></a></span><span class="chip is-waiting">`, `data-since="2026-12-18T09:07:00Z">23m</span>`)
		requireAll(t, mode+" task page", taskPage(t, page, "cycle-7"), `<a class="mono" href="https://github.com/o/r/issues/7" target="_blank" rel="noopener">#7</a>`, `<dt>Slot</dt><dd>1</dd>`)
		if strings.Contains(taskPage(t, page, "cycle-archive-w"), "<dt>Slot</dt>") {
			t.Errorf("%s: a waiting PR occupies no slot", mode)
		}
		origins := map[string]bool{}
		for _, m := range regexp.MustCompile(` data-(?:task|page)-link="([^"]+)"`).FindAllStringSubmatch(page, -1) {
			if origins[m[1]] {
				t.Errorf("%s: link origin %q is not unique", mode, m[1])
			}
			origins[m[1]] = true
		}
	}
	css := pageAsset(t, "dashboard.css")
	requireAll(t, "dashboard.css", css,
		`[data-page="now"] .slot:not(.is-free)>.slot-head>.label:not(.slot-outside){position:absolute;`,
		`[data-page="now"] .slot-title{display:flex;`,
		`[data-page="now"] .slot[data-slot]>.rail-scroll{order:1;margin-top:auto}`)
	for _, hidden := range regexp.MustCompile(`([^{}]*)\{display:none\}`).FindAllStringSubmatch(css, -1) {
		for _, kept := range []string{".row-task", ".row-elapsed", ".row-pr", ".slot-no-pr", ".slot-wait", ".slot-outside"} {
			if strings.Contains(hidden[1], kept) {
				t.Errorf("rule %q hides %s", hidden[1], kept)
			}
		}
	}
	narrow := between(t, css, "@media (max-width:700px){\n[data-page=\"now\"]", "\n}\n")
	requireAll(t, "narrow rules", narrow,
		`[data-page="now"] :is(.slot>.slot-repair,.slot>.rail-scroll,.slot>.rail-ci){display:none}`,
		".row-pr>a{min-height:var(--target);margin:-12px 0}")
}

func TestSlotRowLinksItsPullRequest(t *testing.T) {
	external := "https://example.com/change/7"
	for url, label := range map[string]string{slotPR: "PR #42", external: external} {
		with, without := slotFixRun(), slotCodingRun()
		with.PRURL = url
		without.RunID, without.CycleID, without.IssueNumber, without.Slot = "run-8", "cycle-8", 8, 2
		snap := groupedSnapshot(slotAt(30), []store.RunSummary{with, without})
		for mode, page := range slotPages(t, 3, snap) {
			active := dashboardSection(t, page, "active")
			requireAll(t, mode+" slot with a PR", slotArticle(t, active, 1),
				`data-task-link="row:slot:1:cycle-7">#7</a><span class="row-pr" data-key="slot-pr-row:1:cycle-7"><a class="mono" href="`+url+`" target="_blank" rel="noopener">`+label+` <span aria-hidden="true">↗</span></a></span><span class="chip is-running">`)
			if n := strings.Count(slotArticle(t, active, 1), `href="`+url+`"`); n != 1 {
				t.Errorf("%s: the card links its pull request %d times, want once", mode, n)
			}
			for _, slot := range []int{2, 3} {
				if card := slotArticle(t, active, slot); strings.Contains(card, "row-pr") {
					t.Errorf("%s: slot %d links a pull request it does not have: %s", mode, slot, card)
				}
			}
		}
	}
}

func TestSlotLinksKeepTheirFocusIdentityWhenPullRequestsChange(t *testing.T) {
	first, second := slotCodingRun(), slotCodingRun()
	second.RunID, second.CycleID, second.IssueNumber, second.Slot = "run-8", "cycle-8", 8, 2
	without := slotPages(t, 2, groupedSnapshot(slotAt(30), []store.RunSummary{first, second}))
	first.PRURL = slotPR
	earlier := slotPages(t, 2, groupedSnapshot(slotAt(30), []store.RunSummary{first, second}))
	second.PRURL = "https://github.com/o/r/pull/43"
	both := slotPages(t, 2, groupedSnapshot(slotAt(30), []store.RunSummary{first, second}))
	for mode := range without {
		states := []map[string]string{}
		for _, pages := range []map[string]string{without, earlier, both} {
			states = append(states, focusTargets(t, dashboardSection(t, pages[mode], "active")))
		}
		if len(states[0]) != 2 || len(states[1]) != 3 || len(states[2]) != 4 {
			t.Fatalf("%s: slot links share a focus identity: %v", mode, states)
		}
		for _, before := range states {
			for _, after := range states {
				for identity, link := range before {
					if got, ok := after[identity]; ok && got != link {
						t.Errorf("%s: focus on %s as %s moves to %s", mode, link, identity, got)
					}
				}
			}
		}
		for identity := range states[0] {
			if _, ok := states[2][identity]; !ok {
				t.Errorf("%s: focus identity %s is lost when pull requests appear", mode, identity)
			}
		}
	}
}

func focusTargets(t *testing.T, section string) map[string]string {
	t.Helper()
	decoder := xml.NewDecoder(strings.NewReader("<section>" + section + "</section>"))
	decoder.Strict, decoder.AutoClose, decoder.Entity = false, xml.HTMLAutoClose, xml.HTMLEntity
	targets, owners, links := map[string]string{}, []string{"active"}, map[string]int{}
	for {
		token, err := decoder.Token()
		if errors.Is(err, io.EOF) {
			return targets
		}
		if err != nil {
			t.Fatalf("parse %s: %v", section, err)
		}
		switch element := token.(type) {
		case xml.StartElement:
			attributes := map[string]string{}
			for _, attribute := range element.Attr {
				attributes[attribute.Name.Local] = attribute.Value
			}
			owner := owners[len(owners)-1]
			for _, name := range []string{"id", "data-key"} {
				if attributes[name] != "" {
					owner = attributes[name]
				}
			}
			owners = append(owners, owner)
			if element.Name.Local == "a" {
				targets[fmt.Sprintf("%s#%d", owner, links[owner])] = attributes["class"] + " " + attributes["href"]
				links[owner]++
			}
		case xml.EndElement:
			owners = owners[:len(owners)-1]
		}
	}
}

func TestNowSectionsAreBorderedSurfaces(t *testing.T) {
	css := pageAsset(t, "dashboard.css")
	requireAll(t, "dashboard.css", css,
		`[data-page="now"]{gap:var(--s-3)}`,
		`[data-page="now"]>section{border:1px solid var(--line);background:var(--band);padding:var(--s-6) 20px}`,
		`[data-page="now"]>:is(#waiting,#limits){background:var(--bg)}`,
		"#attention{border:1px solid var(--warn);background:var(--warn-bg);padding:14px 20px}",
		`[data-page="now"] .slot{border:0;background:var(--tile)}`,
		`[data-page="now"] .slot.is-waiting{background:var(--warn-bg)}`,
		`[data-page="now"] .slot.waiting-pr{background:var(--tile)}`,
		`[data-page="now"] .slot.is-free{border:1px dashed var(--line-soft);background:transparent;color:var(--muted)}`,
		`[data-page="now"] .limits{gap:var(--s-3);border:0;grid-template-columns:repeat(auto-fit,minmax(min(240px,100%),1fr))}`,
		`[data-page="now"] .limit:not(.limit-paused){background:var(--tile)}`,
		`[data-page="now"] .stats{gap:var(--s-4);border:0}`,
		`[data-page="now"] .stat{border:0;padding:0}`,
	)
	narrow := between(t, css, "@media (max-width:700px){\n[data-page=\"now\"]", "\n}\n")
	requireAll(t, "narrow rules", narrow,
		"background:var(--gutter)}",
		`[data-page="now"]>section{padding:var(--s-4) 14px}`,
		"#attention{padding:14px}",
		`[data-page="now"] .slots{display:flex;flex-direction:column;gap:var(--s-2)}`,
		`[data-page="now"] .limits{gap:var(--s-2)}`,
		`[data-page="now"] .limit>:is(.limit-note,.limit-foot){display:none}`,
	)
	if strings.Count(css, "var(--gutter)") != 1 {
		t.Error("only the narrow Now page sits on the gutter")
	}
	limitsCSS := pageAsset(t, "limits.css")
	requireAll(t, "limits.css", limitsCSS, "\n.limit-short{display:none}\n")
	requireAll(t, "narrow limit rules", between(t, limitsCSS, "@media (max-width:700px){", "\n}"),
		".limit-short{display:block;", ".limit-short-ahead{color:var(--warn-text)}")
	panelCSS := pageAsset(t, "factory-panel.css")
	requireAll(t, "factory-panel.css", panelCSS,
		"--band:#15171B;--tile:#1D2025;--gutter:#050607;",
		"--band:#FFFFFF;--tile:#F1F1EE;--gutter:#E6E6E2;")
	if n := strings.Count(panelCSS, "--band:#FFFFFF;--tile:#F1F1EE;--gutter:#E6E6E2;"); n != 2 {
		t.Errorf("light surfaces are defined %d times, want the forced and the system theme", n)
	}
}

func todaySnapshot(at time.Time, steps, measured int) *store.Snapshot {
	run := usageRun("today", "cycle-today")
	run.StartedAt = at
	for i := 0; i < steps; i++ {
		finished := at
		step := store.Step{Provider: "claude", Role: "coder", FinishedAt: &finished, DurationMS: 218_000}
		if i < measured {
			step.CostUSD, step.InputTokens, step.OutputTokens = ptr(0.40583), ptr[int64](200_833), ptr[int64](15_500)
		}
		run.Steps = append(run.Steps, step)
	}
	return &store.Snapshot{GeneratedAt: t0, Aggregates: store.Aggregate([]store.RunSummary{run}, t0)}
}

func TestTodayShowsPartlyMeasuredDay(t *testing.T) {
	for mode, page := range shellPages(t, "o/r", todaySnapshot(t0, 18, 12), nil) {
		today := dashboardSection(t, page, "today")
		requireAll(t, mode+" today", today,
			`<span class="mono today-day" data-day="2026-12-18">2026-12-18 UTC</span>`,
			`<a class="block-link" href="#view=usage" data-page-link="today-usage">Usage details`,
			`<span class="label">Runs</span><span class="stat-value">1</span>`,
			`<span data-outcome="failed" data-count="1"><span class="is-failed" aria-hidden="true">✕</span> 1 failed</span>`,
			`<span data-outcome="succeeded" data-count="0">`, `<span data-outcome="escalated" data-count="0">`, `<span data-outcome="interrupted" data-count="0">`,
			metricTile("Cost (USD)", "$4.87", "", "partial, measured on 12 of 18 steps", "stat-sub partial"),
			`<span class="stat-value" title="2,409,996">2.41M <span class="stat-unit">in</span></span><span class="mono today-output"><span title="186,000">186K</span> <span class="stat-unit">out</span></span><span class="stat-sub partial">partial, measured on 12 of 18 steps</span>`,
			metricTile("Average step", "3m 38s", "", "18 steps", "stat-sub"),
		)
		if strings.Contains(today, `data-outcome="running"`) || strings.Contains(today, "no data yet") {
			t.Errorf("%s: today shows an absent outcome or the label for uncollected data: %s", mode, today)
		}
	}
}

func TestTodayUsesTheUTCDayOfTheSnapshot(t *testing.T) {
	yesterday := time.Date(2026, 12, 17, 23, 59, 59, 0, time.UTC)
	midnight := time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC)
	for at, runs := range map[time.Time]string{yesterday: "0", midnight: "1"} {
		snap := todaySnapshot(at, 1, 1)
		snap.GeneratedAt = midnight.In(time.FixedZone("west", -8*3600))
		today := dashboardSection(t, render(t, Input{Snapshot: snap}), "today")
		requireAll(t, "UTC boundary", today, "2026-12-18 UTC", `<span class="label">Runs</span><span class="stat-value">`+runs+`</span>`)
	}
	unknown := dashboardSection(t, render(t, Input{}), "today")
	requireAll(t, "no snapshot", unknown, `<span class="unknown">unknown UTC day</span>`)
}

func TestTodayWithoutWorkOrMeasurements(t *testing.T) {
	empty := dashboardSection(t, render(t, Input{Snapshot: &store.Snapshot{GeneratedAt: t0}}), "today")
	requireAll(t, "day without work", empty, `<span class="stat-value">0</span>`,
		metricTile("Cost (USD)", "no data", "nodata", "0 steps", "stat-sub"),
		`<span class="label">Tokens in / out</span><span class="stat-value nodata">no data</span><span class="stat-sub">0 steps</span>`,
		metricTile("Average step", "no data", "nodata", "0 steps", "stat-sub"))
	unmeasured := dashboardSection(t, render(t, Input{Snapshot: todaySnapshot(t0, 2, 0)}), "today")
	requireAll(t, "unmeasured day", unmeasured, metricTile("Cost (USD)", "unknown", "unknown", "measured on 0 of 2 steps", "stat-sub"),
		`<span class="stat-value unknown">unknown <span class="stat-unit">in</span></span><span class="mono today-output"><span class="unknown">unknown</span>`)
	for name, today := range map[string]string{"empty": empty, "unmeasured": unmeasured} {
		if strings.Contains(today, "$0") || strings.Contains(today, "no data yet") {
			t.Errorf("%s: measured metrics read as zero or uncollected: %s", name, today)
		}
	}
}

func TestTodayShowsRunningRunsAndSeparateTokenCoverage(t *testing.T) {
	snap := todaySnapshot(t0, 1, 1)
	snap.Aggregates.ByDay[0].Runs = store.RunCounts{Total: 3, Running: 2, Other: 1}
	snap.Aggregates.ByDay[0].Usage.OutputTokens = store.Metric[int64]{Eligible: 1}
	today := dashboardSection(t, render(t, Input{Snapshot: snap}), "today")
	requireAll(t, "running runs", today,
		`<span data-outcome="running" data-count="2"><span class="is-running" aria-hidden="true">●</span> 2 running</span>`,
		`<span data-outcome="unknown" data-count="1">`, "measured on 1 of 1 step</span>", "measured on 0 of 1 step</span>")
}

func TestLiveTimersKeepClockTimesReadable(t *testing.T) {
	requireAll(t, "localize.js", pageAsset(t, "localize.js"),
		`reference=t.getAttribute("data-clock");`, "t.textContent=clockText(d,new Date(reference));",
		"if(date.toDateString()===reference.toDateString()){return date.toLocaleTimeString([],time);}")
	requireAll(t, "live.js", pageAsset(t, "live.js"), `document.querySelectorAll("[data-deadline]")`, `cs[i].textContent="in "+`)
	if !strings.Contains(pageAsset(t, "dashboard.css"), `.ticker:not(:empty)::before{content:" · "}`) {
		t.Error("the countdown must read as a continuation of the absolute time")
	}
}

func TestNarrowSlotRowsLeaveTaskPagesAlone(t *testing.T) {
	_, narrow, ok := strings.Cut(pageAsset(t, "dashboard.css"), "@media (max-width:700px){\n[data-page=\"now\"]")
	narrow, _, closed := strings.Cut(narrow, "\n}\n")
	if !ok || !closed {
		t.Fatal("dashboard.css lacks the narrow rules of Now")
	}
	for _, line := range strings.Split(narrow, "\n") {
		if strings.HasPrefix(line, ".slot") && !strings.HasPrefix(line, ".slots-free{") {
			t.Errorf("narrow rule %q also changes the slot heads of task pages", line)
		}
	}
	_, pages := fullPages(t)
	for mode, page := range pages {
		requireAll(t, mode+" task page", taskPage(t, page, "cycle-7"), `<div class="task-head"><a class="task-back"`, `<strong class="mono" title="Round 1 of 3">Round 1</strong>`)
	}
}

func TestNarrowLimitRowKeepsThePausedBackground(t *testing.T) {
	css := pageAsset(t, "dashboard.css")
	requireAll(t, "dashboard.css", css, ".limit-paused{background:var(--warn-bg)}")
	for _, m := range regexp.MustCompile(`(?m)^\.limit(?:-paused)?\{([^}]*)\}`).FindAllStringSubmatch(css, -1) {
		if strings.Contains(m[1], "background") && m[1] != "background:var(--warn-bg)" {
			t.Errorf("a limit rule {%s} replaces the amber background", m[1])
		}
	}
}

func TestStatusAndPageAgreeOnWaitingSlots(t *testing.T) {
	snap, pauses := waitingSlots(t)
	recovered := []ProviderPause{{Provider: "antigravity", ObservedAt: slotAt(31)}}
	paused := *snap
	paused.Availability = []store.ProviderAvailability{{Provider: "antigravity", Status: store.ProviderPaused, Slots: []int{1, 2}}}
	for name, c := range map[string]struct {
		snap     *store.Snapshot
		pauses   []ProviderPause
		pausedBy string
		state    string
	}{
		"pause before the next snapshot":    {snap, pauses, "antigravity", "waiting"},
		"recovery before the next snapshot": {&paused, recovered, "", "running"},
	} {
		server := NewServer(ServerOptions{Repository: "o/r", Slots: 2})
		server.Publish(c.snap)
		server.SetProviders(c.pauses)
		if got := statusBody(t, serve(t, server, StatusPath)).SlotCards[0].PausedBy; got != c.pausedBy {
			t.Errorf("%s: status paused_by = %q, want %q", name, got, c.pausedBy)
		}
		card := slotArticle(t, dashboardSection(t, liveResponse(t, server, "/"), "active"), 1)
		if !strings.HasPrefix(card, ` data-state="`+c.state+`"`) {
			t.Errorf("%s: the page shows another state than %q: %.60s", name, c.state, card)
		}
	}
}

func TestTaskPageShowsTheWaitOfItsSlot(t *testing.T) {
	snap, pauses := waitingSlots(t)
	for mode, page := range pausedPages(t, 2, snap, pauses) {
		task := taskPage(t, page, "cycle-7")
		requireAll(t, mode+" waiting task", task,
			`>← Now</a><span class="chip is-waiting"><span aria-hidden="true">‖</span>waiting</span></div>`,
			`<span data-time="quota" data-state="complete">Quota pauses <span class="complete">0s</span> <span class="unknown" data-pending>+ active pending</span></span>`,
			`<p class="slot-wait">Waiting for antigravity Claude/GPT · Quota exhausted · resumes <time datetime="2026-12-18T09:40:00Z"`)
		if strings.Contains(task, "data-deadline") {
			t.Errorf("%s: a task page counts down", mode)
		}
	}
}

func TestSlotRowTicksWithoutAServerDuration(t *testing.T) {
	run := slotCodingRun()
	snap := groupedSnapshot(run.StartedAt.Add(-time.Second), []store.RunSummary{run})
	for mode, page := range slotPages(t, 1, snap) {
		requireAll(t, mode+" slot row", slotArticle(t, dashboardSection(t, page, "active"), 1),
			`<span class="sr-only">Elapsed </span><span data-since="2026-12-18T09:00:00Z"><span class="unknown">unknown</span></span></span>`)
	}
}
