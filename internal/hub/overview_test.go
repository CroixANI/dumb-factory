package hub

import (
	"html"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/fleet"
	"dumb-factory/internal/store"
)

const testHome = "/home/user"

var now = time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)

func ptr[T any](v T) *T { return &v }

func slots(working, waiting, free int) fleet.Slots {
	s := fleet.Slots{Working: working, Waiting: waiting, Free: free}
	for status, n := range map[fleet.SlotStatus]int{fleet.SlotWorking: working, fleet.SlotWaiting: waiting, fleet.SlotFree: free} {
		for i := 0; i < n; i++ {
			s.Statuses = append(s.Statuses, status)
		}
	}
	return s
}

func day(runs int, total *float64, measured, eligible int) *store.DaySummary {
	return &store.DaySummary{
		Day: "2026-12-27", Runs: store.RunCounts{Total: runs, Succeeded: max(runs-2, min(runs, 1))},
		CostUSD: store.Metric[float64]{Total: total, Measured: measured, Eligible: eligible},
	}
}

func snapshot(repositories ...fleet.Repository) *fleet.Snapshot {
	return &fleet.Snapshot{GeneratedAt: now, Day: "2026-12-27", Repositories: repositories, Summary: fleet.Summary{Repositories: len(repositories)}}
}

func activeRepository(name string) fleet.Repository {
	return fleet.Repository{Name: name, Folder: "/work/" + name, State: fleet.StateActive, HeartbeatAt: now, Slots: slots(1, 0, 1), Today: day(1, ptr(1.5), 2, 2)}
}

func render(t *testing.T, snap *fleet.Snapshot) string {
	t.Helper()
	out, err := renderPage(newPage(snap, testHome), 1)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func block(t *testing.T, page, start, end string) string {
	t.Helper()
	_, after, ok := strings.Cut(page, start)
	inner, _, closed := strings.Cut(after, end)
	if !ok || !closed {
		t.Fatalf("missing %s…%s", start, end)
	}
	return inner
}

func row(t *testing.T, page, name string) string {
	t.Helper()
	return block(t, page, `<li class="repo" data-repository="`+name+`"`, "</li>")
}

func plainText(markup string) string {
	text := regexp.MustCompile(`<[^>]*>`).ReplaceAllString(markup, " ")
	return strings.Join(strings.Fields(html.UnescapeString(text)), " ")
}

func requireAll(t *testing.T, name, text string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(text, want) {
			t.Errorf("%s lacks %q:\n%s", name, want, text)
		}
	}
}

func TestRowsShowTheFactoryState(t *testing.T) {
	for name, tc := range map[string]struct {
		state     fleet.State
		heartbeat time.Time
		class     string
		want      []string
	}{
		"active":           {fleet.StateActive, now, "is-live", []string{"● active"}},
		"stopped":          {fleet.StateStopped, now.Add(-2 * time.Hour), "is-offline", []string{"○ stopped stopped 2h ago", "last known: 1 working of 2"}},
		"stopped long ago": {fleet.StateStopped, now.AddDate(0, 0, -5), "is-offline", []string{"○ stopped stopped Dec 22"}},
		"crashed":          {fleet.StateNoSignal, now.Add(-9 * time.Minute), "is-lost", []string{"⚠ no signal no report for 9m", "last known: 1 working of 2", "⚠ Last snapshot 09:51 UTC"}},
		"crashed earlier":  {fleet.StateNoSignal, now.Add(-125 * time.Minute), "is-lost", []string{"no report for 2h 5m"}},
		"crashed long ago": {fleet.StateNoSignal, now.Add(-51 * time.Hour), "is-lost", []string{"no report for 2d 3h"}},
		"future heartbeat": {fleet.StateNoSignal, now.Add(time.Hour), "is-lost", []string{"last report in the future"}},
		"no heartbeat":     {fleet.StateNoSignal, time.Time{}, "is-lost", []string{"⚠ no signal last known"}},
	} {
		t.Run(name, func(t *testing.T) {
			repo := activeRepository("o/r")
			repo.State, repo.HeartbeatAt = tc.state, tc.heartbeat
			markup := row(t, render(t, snapshot(repo)), "o/r")
			requireAll(t, "row", strings.ReplaceAll(plainText(markup), "Slots ", ""), tc.want...)
			requireAll(t, "row", markup, `<span class="chip `+tc.class+`"><span aria-hidden="true">`)
			if tc.state == fleet.StateActive && strings.Contains(markup, "last known") {
				t.Error("slots of an active factory read as last known")
			}
		})
	}
}

func TestUnreadableRepositoryShowsUnknownValues(t *testing.T) {
	text := plainText(row(t, render(t, snapshot(fleet.Repository{Name: "o/r", State: fleet.StateUnknown})), "o/r"))
	requireAll(t, "row", text, "folder unknown", "? unknown state file not readable", "Slots unknown", "Today unknown", "Cost today unknown")
	if regexp.MustCompile(`\d`).MatchString(text) {
		t.Errorf("an unreadable repository shows a number: %s", text)
	}
}

func TestSlotSquaresAndCounts(t *testing.T) {
	for name, tc := range map[string]struct {
		slots    fleet.Slots
		released int
		squares  int
		hidden   string
		want     string
	}{
		"released PRs":   {slots(3, 0, 1), 2, 4, "", "+2 PR 3 working · 0 waiting · 1 free"},
		"exactly fits":   {slots(9, 3, 4), 0, 16, "", "9 working · 3 waiting · 4 free"},
		"one too many":   {slots(9, 3, 5), 0, 15, "+2", "+2 9 working · 3 waiting · 5 free"},
		"the most slots": {slots(40, 10, 14), 0, 15, "+49", "+49 40 working · 10 waiting · 14 free"},
	} {
		t.Run(name, func(t *testing.T) {
			repo := activeRepository("o/r")
			repo.Slots, repo.WaitingPRs = tc.slots, tc.released
			markup := row(t, render(t, snapshot(repo)), "o/r")
			requireAll(t, "row", plainText(markup), tc.want)
			if got := strings.Count(markup, `class="square `); got != tc.squares {
				t.Errorf("squares = %d, want %d", got, tc.squares)
			}
			if hidden := strings.Contains(markup, "hidden-squares"); hidden != (tc.hidden != "") {
				t.Errorf("hidden squares shown = %v, want %q", hidden, tc.hidden)
			}
			if strings.Contains(markup, " PR<") != (tc.released > 0) {
				t.Errorf("released PRs do not match %d: %s", tc.released, markup)
			}
		})
	}
	idle := activeRepository("o/r")
	idle.State, idle.Slots = fleet.StateStopped, slots(0, 0, 2)
	requireAll(t, "idle", plainText(row(t, render(t, snapshot(idle)), "o/r")), "2 slots, idle")
	squares := newSlots(fleet.Repository{Slots: slots(2, 1, 1)}).Squares
	if !slices.Equal(squares, []fleet.SlotStatus{fleet.SlotWorking, fleet.SlotWorking, fleet.SlotWaiting, fleet.SlotFree}) {
		t.Errorf("squares = %v, want working, waiting, free", squares)
	}
}

func TestDayRunsAndCost(t *testing.T) {
	for name, tc := range map[string]struct {
		today *store.DaySummary
		want  string
	}{
		"measured":      {day(14, ptr(3.421), 18, 18), "Today 14 runs · 12 ✓ succeeded Cost today $3.42"},
		"measured zero": {day(1, ptr(0.0), 1, 1), "Today 1 run · 1 ✓ succeeded Cost today $0.00"},
		"partial":       {day(14, ptr(3.42), 12, 18), "Today 14 runs · 12 ✓ succeeded Cost today $3.42 12 of 18 steps"},
		"unknown cost":  {day(2, nil, 0, 3), "Today 2 runs · 1 ✓ succeeded Cost today unknown 0 of 3 steps"},
		"no runs":       {day(0, nil, 0, 0), "Today no runs Cost today no data"},
		"older version": {nil, "Today unknown Cost today unknown"},
	} {
		t.Run(name, func(t *testing.T) {
			repo := activeRepository("o/r")
			repo.Today = tc.today
			want := tc.want + " Cost all time unknown"
			if text := plainText(row(t, render(t, snapshot(repo)), "o/r")); !strings.HasSuffix(text, want) {
				t.Errorf("row = %q, want the suffix %q", text, want)
			}
		})
	}
	failed := activeRepository("o/r")
	failed.Today = &store.DaySummary{Day: "2026-12-27", Runs: store.RunCounts{Total: 3, Failed: 3}}
	page := render(t, snapshot(failed))
	requireAll(t, "failed runs", row(t, page, "o/r"), `3 runs · 0&nbsp;<span aria-hidden="true">✓</span><span class="sr-only">succeeded</span>`)
	requireAll(t, "repositories", page, `<h2 class="sr-only" id="repositories-title">Repositories</h2>`, `<span class="label">Today</span>`)
	if strings.Contains(page, "Today is") {
		t.Error("the page still names the day above the rows")
	}
}

func TestAllTimeCostWithoutRunsToday(t *testing.T) {
	for name, tc := range map[string]struct {
		cost store.Metric[float64]
		want string
	}{
		"no steps": {store.Metric[float64]{}, "no data"},
		"unknown":  {store.Metric[float64]{Eligible: 2}, "unknown 0 of 2 steps"},
		"zero":     {store.Metric[float64]{Total: ptr(0.0), Measured: 1, Eligible: 1}, "$0.00"},
		"partial":  {store.Metric[float64]{Total: ptr(12.3456), Measured: 3, Eligible: 7}, "$12.35 3 of 7 steps"},
	} {
		t.Run(name, func(t *testing.T) {
			repo := activeRepository("o/r")
			repo.Today = day(0, nil, 0, 0)
			repo.AllTimeCostUSD = &tc.cost
			page := render(t, snapshot(repo))
			requireAll(t, "headers", page, `<span class="label">Cost today</span><span class="label">Cost all time</span>`)
			requireAll(t, "idle row", plainText(row(t, page, "o/r")), "Today no runs Cost today no data Cost all time "+tc.want)
		})
	}
}

func TestTotals(t *testing.T) {
	snap := snapshot(activeRepository("o/r"))
	snap.Summary = fleet.Summary{
		Repositories: 7, Active: 4, BusySlots: 5, WorkingSlots: 3, WaitingSlots: 2, Capacity: 12, NeedsAttention: 1,
		Cost: fleet.CostSummary{Steps: store.Metric[float64]{Total: ptr(30.78), Measured: 40, Eligible: 43}, MeasuredRepositories: 6, UnmeasuredRepositories: 1},
	}
	requireAll(t, "totals", plainText(block(t, render(t, snap), `<section id="totals"`, "</section>")),
		"Factories 4 / 7 active / all", "Slots busy 5 / 12 3 working · 2 waiting", "Need attention 1 repository",
		"Cost today $30.78 6 of 7 repos measured · 40 of 43 steps")

	for name, tc := range map[string]struct {
		cost fleet.CostSummary
		want costView
	}{
		"complete":   {fleet.CostSummary{Steps: store.Metric[float64]{Total: ptr(2.0), Measured: 1, Eligible: 1}, MeasuredRepositories: 1}, costView{"$2.00", "complete", "1 of 1 repo measured"}},
		"unmeasured": {fleet.CostSummary{Steps: store.Metric[float64]{Eligible: 3}, UnmeasuredRepositories: 2}, costView{"unknown", "unknown", "0 of 2 repos measured"}},
		"idle":       {fleet.CostSummary{}, costView{"no data", "nodata", "no steps today"}},
	} {
		if got := newTotalCost(tc.cost); got != tc.want {
			t.Errorf("%s: total cost = %+v, want %+v", name, got, tc.want)
		}
	}
}

func TestFiltersMatchRowsAndKeepTotals(t *testing.T) {
	crashed, stopped, waiting := activeRepository("o/crashed"), activeRepository("o/stopped"), activeRepository("o/waiting")
	crashed.State, crashed.NeedsAttention = fleet.StateNoSignal, true
	stopped.State = fleet.StateStopped
	waiting.NeedsAttention = true
	page := render(t, snapshot(activeRepository("o/calm"), crashed, waiting, fleet.Repository{Name: "o/broken", State: fleet.StateUnknown}, stopped))
	for name, filters := range map[string]string{
		"o/calm": "all active", "o/crashed": "all attention", "o/waiting": "all active attention", "o/broken": "all", "o/stopped": "all stopped",
	} {
		requireAll(t, name, page, `data-repository="`+name+`" data-filters="`+filters+`"`)
	}
	tools := block(t, page, `aria-label="Filter repositories">`, "</div>")
	if got := plainText(tools); got != "All Active Needs attention Stopped" {
		t.Errorf("filters = %q", got)
	}
	if strings.Count(tools, `aria-pressed="true"`) != 1 || !strings.Contains(tools, `id="filter-all" data-filter="all" aria-pressed="true"`) {
		t.Errorf("want all repositories selected at first: %s", tools)
	}
	script, err := pageFiles.ReadFile("hub.js")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(script), "data-total") {
		t.Error("the filter must not change the totals")
	}
}

func TestStoppingFactoryRowCountsAsActive(t *testing.T) {
	repo := activeRepository("o/stopping")
	repo.State, repo.StoppingSince, repo.Slots = fleet.StateStopping, ptr(now.Add(-7*time.Minute)), slots(2, 0, 1)
	page := render(t, snapshot(repo))
	markup := row(t, page, "o/stopping")
	requireAll(t, "row", plainText(markup), "◐ stopping since 09:53 UTC", "2 working · 0 waiting · 1 free")
	requireAll(t, "row", markup, `<span class="chip is-stopping"><span aria-hidden="true">◐</span>stopping</span>`, `href="r/o/stopping/"`)
	if strings.Contains(markup, "last known") || strings.Contains(markup, "is-last-known") {
		t.Errorf("the slots of a stopping factory read as last known: %s", markup)
	}
	requireAll(t, "page", page, `data-repository="o/stopping" data-filters="all active"`)
	if got := plainText(block(t, page, `aria-label="Filter repositories">`, "</div>")); got != "All Active Needs attention Stopped" {
		t.Errorf("filters = %q", got)
	}

	repo.StoppingSince = nil
	text := plainText(row(t, render(t, snapshot(repo)), "o/stopping"))
	if !strings.Contains(text, "◐ stopping") || strings.Contains(text, "since") {
		t.Errorf("stopping without a start time: %s", text)
	}
}

func TestPauseNamesProviderAndNextAttempt(t *testing.T) {
	repo := activeRepository("o/r")
	repo.Pauses = []fleet.Pause{
		{Provider: "antigravity", Groups: []string{"claude-gpt"}, NextAttempt: ptr(now.Add(90 * time.Minute))},
		{Provider: "codex"},
	}
	snap := snapshot(repo)
	snap.Limits = []store.ProviderLimits{{Provider: "antigravity", Group: "claude-gpt", Label: "Claude/GPT", ObservedAt: now}}
	requireAll(t, "row", plainText(row(t, render(t, snap), "o/r")),
		"! antigravity Claude/GPT paused · resumes 11:30 UTC", "! codex paused · next attempt unknown")
}

func TestLongLabelsDoNotMultiplyWithPauses(t *testing.T) {
	paused := activeRepository("o/paused")
	for i := 0; i < 1000; i++ {
		paused.Pauses = append(paused.Pauses, fleet.Pause{Provider: "claude", Groups: []string{"g"}})
	}
	label := strings.Repeat("é", 100_000)
	snap := snapshot(activeRepository("o/healthy"), paused)
	snap.Limits = []store.ProviderLimits{{Provider: "claude", Group: "g", Label: label, ObservedAt: now}}
	page := render(t, snap)
	row(t, page, "o/healthy")
	requireAll(t, "row", page[strings.Index(page, `id="repositories"`):], "claude "+strings.Repeat("é", 64)+"… paused")
	if len(page) > 2<<20 {
		t.Errorf("page has %d bytes", len(page))
	}
	if snap.Limits[0].Label != label {
		t.Error("the snapshot changed")
	}
}

func TestLimitAlertsReplaceTheLimitsBlock(t *testing.T) {
	repo := activeRepository("o/r")
	repo.LimitAlerts = []fleet.LimitAlert{
		{Provider: "claude", Window: "5h", UsedPercent: 72, LimitAt: ptr(now.Add(time.Hour))},
		{Provider: "antigravity", Group: "g", Window: "wk", UsedPercent: 100},
	}
	snap := snapshot(repo, activeRepository("o/calm"))
	snap.Limits = []store.ProviderLimits{{Provider: "antigravity", Group: "g", Label: "Gemini", ObservedAt: now}}
	page := render(t, snap)
	requireAll(t, "row", plainText(row(t, page, "o/r")), "! claude 5h at 72% · limit ~ 11:00 UTC at this pace", "! antigravity Gemini wk at 100%")
	if strings.Contains(row(t, page, "o/calm"), "repo-alert") {
		t.Error("a repository without alerts shows one")
	}
	if strings.Contains(page, `id="limits"`) {
		t.Error("the overview still has a limits block")
	}
}

func TestSectionsLinkBothPages(t *testing.T) {
	page := render(t, snapshot())
	nav := block(t, page, `<nav class="seg sections"`, "</nav>")
	requireAll(t, "sections", nav, `href="./"`, `href="statistics"`)
	if strings.Count(nav, "aria-current") != 1 || strings.Index(nav, "aria-current") > strings.Index(nav, `href="statistics"`) {
		t.Errorf("want Repositories alone as the current page: %s", nav)
	}
	if strings.Count(page, `href="statistics"`) != 1 || strings.Index(page, "<nav") > strings.Index(page, "</header>") {
		t.Error("want one Statistics link, in the header")
	}
}

func TestNoRepositories(t *testing.T) {
	requireAll(t, "page", render(t, snapshot()), "No factory of this user has stored its state on this machine yet.")
}

func TestPageEscapesStoredText(t *testing.T) {
	evil := `"><script>alert(1)</script><img src=x onerror=alert(2)>`
	repo := activeRepository(evil)
	repo.Folder = evil
	repo.Pauses = []fleet.Pause{{Provider: evil, Groups: []string{evil}}}
	snap := snapshot(repo)
	snap.Limits = []store.ProviderLimits{{Provider: evil, Group: evil, Label: evil, ObservedAt: now, Windows: []store.LimitWindow{{Kind: store.LimitWindow5h, UsedPercent: ptr(5.0)}}}}
	page := render(t, snap)
	if strings.Contains(page, "<script>alert") || strings.Contains(page, "<img") {
		t.Fatal("stored text reaches the page as markup")
	}
	if strings.Count(page, "<script") != 2 {
		t.Errorf("script elements = %d, want 2", strings.Count(page, "<script"))
	}
}

func TestPageIsSelfContained(t *testing.T) {
	page := html.UnescapeString(render(t, snapshot(activeRepository("o/r"))))
	page = regexp.MustCompile(`<link rel="icon" type="image/svg\+xml" href="data:image/svg\+xml;base64,[^"]+">`).ReplaceAllString(page, "")
	for _, external := range []string{`https?://`, `(?i)<script[^>]*\ssrc=`, `(?i)<link\b`, `(?i)<img\b`, `(?i)@import`, `(?i)url\(`, `\sstyle=`} {
		if found := regexp.MustCompile(external).FindString(page); found != "" {
			t.Errorf("the page has an external or inline reference %q", found)
		}
	}
	for _, control := range []string{"<form", "<input", "POST"} {
		if strings.Contains(page, control) {
			t.Errorf("the read-only page contains %q", control)
		}
	}
	for _, link := range regexp.MustCompile(`\shref="[^"]*"`).FindAllString(page, -1) {
		if link != ` href="r/o/r/"` && link != ` href="statistics"` && link != ` href="./"` {
			t.Errorf("the page links outside the hub: %s", link)
		}
	}
	requireAll(t, "page", page, `id="theme-switch"`, `localStorage.getItem(key)`, `[data-theme="light"]{`, `<html lang="en">`)
}

func TestStylesUseOnlyFactoryPanelTokens(t *testing.T) {
	page := render(t, snapshot())
	for _, name := range []string{"hub.css", "statistics.css"} {
		css, err := pageFiles.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if found := regexp.MustCompile(`#[0-9A-Fa-f]{3,8}\b|rgba?\(|hsla?\(`).FindString(string(css)); found != "" {
			t.Errorf("%s has the literal colour %q", name, found)
		}
		for _, token := range regexp.MustCompile(`var\((--[a-z0-9-]+)\)`).FindAllStringSubmatch(string(css), -1) {
			if !strings.Contains(page, token[1]+":") {
				t.Errorf("%s uses the undefined token %s", name, token[1])
			}
		}
	}
}

func TestWorkOutsideSlotsIsNamedNextToTheSlotCounts(t *testing.T) {
	merging := fleet.OutsideWork{Kind: store.KindArchive, WaitingMerge: true}
	archiving, repairing := fleet.OutsideWork{Kind: store.KindArchive}, fleet.OutsideWork{Kind: store.KindIssue}
	for name, tc := range map[string]struct {
		work []fleet.OutsideWork
		want string
	}{
		"none":              {nil, ""},
		"archive":           {[]fleet.OutsideWork{archiving}, "+ 1 outside slots: release archive"},
		"archive merging":   {[]fleet.OutsideWork{merging}, "+ 1 outside slots: release archive waiting for merge"},
		"several factories": {[]fleet.OutsideWork{archiving, archiving, repairing}, "+ 3 outside slots: release archive, PR repair"},
	} {
		repo := activeRepository("o/r")
		repo.Slots, repo.Outside = slots(0, 0, 2), tc.work
		snap := snapshot(repo)
		snap.Summary = fleet.Summary{Repositories: 1, Active: 1, Capacity: 2, Outside: tc.work}
		page := render(t, snap)
		tile := plainText(block(t, page, `data-total="slots"`, "</div>"))
		line := plainText(row(t, page, "o/r"))
		requireAll(t, name+" tile", tile, "Slots busy 0 / 2 0 working · 0 waiting")
		requireAll(t, name+" row", line, "0 working · 0 waiting · 2 free")
		if tc.want == "" {
			if strings.Contains(page, "outside slots") {
				t.Errorf("%s: the page names work outside slots", name)
			}
			continue
		}
		if !strings.HasSuffix(tile, "0 waiting "+tc.want) {
			t.Errorf("%s: tile = %q, want the suffix %q", name, tile, tc.want)
		}
		requireAll(t, name+" row", line, "2 free "+tc.want)
	}
	stopped := activeRepository("o/r")
	stopped.State, stopped.Outside = fleet.StateStopped, []fleet.OutsideWork{archiving}
	requireAll(t, "stopped row", plainText(row(t, render(t, snapshot(stopped)), "o/r")), "last known: + 1 outside slots: release archive")
}

func TestActiveFactoryShowsItsUptime(t *testing.T) {
	for name, tc := range map[string]struct {
		state   fleet.State
		started *time.Time
		want    string
	}{
		"hours":     {fleet.StateActive, ptr(now.Add(-6*time.Hour - 12*time.Minute)), "● active up 6h 12m Slots"},
		"days":      {fleet.StateActive, ptr(now.Add(-27*time.Hour - 40*time.Minute)), "● active up 1d 3h Slots"},
		"minutes":   {fleet.StateActive, ptr(now.Add(-25*time.Minute - 59*time.Second)), "● active up 25m Slots"},
		"just now":  {fleet.StateActive, ptr(now), "● active up 0m Slots"},
		"unknown":   {fleet.StateActive, nil, "● active Slots"},
		"future":    {fleet.StateActive, ptr(now.Add(time.Minute)), "● active Slots"},
		"stopped":   {fleet.StateStopped, ptr(now.Add(-time.Hour)), "○ stopped stopped 0m ago Slots"},
		"stopping":  {fleet.StateStopping, ptr(now.Add(-time.Hour)), "◐ stopping Slots"},
		"no signal": {fleet.StateNoSignal, ptr(now.Add(-time.Hour)), "⚠ no signal no report for 0m Slots"},
	} {
		repo := activeRepository("o/r")
		repo.State, repo.StartedAt = tc.state, tc.started
		requireAll(t, name, plainText(row(t, render(t, snapshot(repo)), "o/r")), tc.want)
	}
}

func TestFolderIsShortInsideTheHomeFolder(t *testing.T) {
	for folder, shown := range map[string]string{
		"/home/user/projects/r":  "~/projects/r",
		"/home/user2/projects/r": "/home/user2/projects/r",
		"/work/r":                "/work/r",
	} {
		repo := activeRepository("o/r")
		repo.Folder = folder
		requireAll(t, folder, row(t, render(t, snapshot(repo)), "o/r"), ` title="`+folder+`">`+shown+`</span></a>`)
	}
}

func TestRowLayoutRules(t *testing.T) {
	data, err := pageFiles.ReadFile("hub.css")
	if err != nil {
		t.Fatal(err)
	}
	css := string(data)
	requireAll(t, "hub.css", css,
		".repo-grid{border:1px solid var(--line);background:var(--surface)}",
		".repo-head{border-bottom:1px solid var(--line)}",
		".repo:not([hidden])~.repo{border-top:1px solid var(--line-faint)}",
		".repo{position:relative;", ".repo:hover{background:var(--hover)}",
		`.repo-name>a::after{content:"";position:absolute;inset:0}`,
		".repo-name>a:focus-visible::after{outline:2px solid var(--info);",
		".repo-cost{align-items:flex-end;", ".repo-head>:nth-last-child(-n+2){text-align:right}")
	requireAll(t, "phone rules", block(t, css, "@media (max-width:700px){", "\n}"),
		".sections{position:fixed;", ".section-glyph{display:block;",
		".repo-grid{border-width:1px 0 0;background:transparent}",
		".repo{grid-template-columns:minmax(0,1fr) fit-content(48%);",
		".repo-name{grid-column:1}", ".repo-state{grid-column:2;",
		".repo-runs,.repo-cost{display:none}")
	script, err := pageFiles.ReadFile("hub.js")
	if err != nil {
		t.Fatal(err)
	}
	if regexp.MustCompile(`\brepos?\b`).Match(script) {
		t.Error("a row must open its dashboard through its link alone")
	}
}
