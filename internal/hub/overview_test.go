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
		"stopped":          {fleet.StateStopped, now.Add(-2 * time.Hour), "is-offline", []string{"○ stopped since 08:00 UTC", "last known: 1 working"}},
		"stopped long ago": {fleet.StateStopped, now.AddDate(0, 0, -5), "is-offline", []string{"○ stopped since 2026-12-22 10:00 UTC"}},
		"crashed":          {fleet.StateNoSignal, now.Add(-9 * time.Minute), "is-lost", []string{"⚠ no signal last report 9m ago, 09:51 UTC", "last known: 1 working · 0 waiting · 1 free"}},
		"crashed earlier":  {fleet.StateNoSignal, now.Add(-125 * time.Minute), "is-lost", []string{"last report 2h 5m ago"}},
		"crashed long ago": {fleet.StateNoSignal, now.Add(-51 * time.Hour), "is-lost", []string{"last report 2d 3h ago"}},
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
	requireAll(t, "row", text, "folder unknown", "? unknown state file not readable", "Slots unknown", "Today (UTC) unknown", "Cost unknown")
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
		"one too many":   {slots(9, 3, 5), 0, 16, "+1", "+1 9 working · 3 waiting · 5 free"},
		"the most slots": {slots(40, 10, 14), 0, 16, "+48", "40 working · 10 waiting · 14 free"},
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
		"measured":      {day(14, ptr(3.421), 18, 18), "Today (UTC) 14 runs · 12 ✓ succeeded Cost $3.42"},
		"measured zero": {day(1, ptr(0.0), 1, 1), "Today (UTC) 1 run · 1 ✓ succeeded Cost $0.00"},
		"partial":       {day(14, ptr(3.42), 12, 18), "Today (UTC) 14 runs · 12 ✓ succeeded Cost $3.42 partial, measured on 12 of 18 steps"},
		"unknown cost":  {day(2, nil, 0, 3), "Today (UTC) 2 runs · 1 ✓ succeeded Cost unknown measured on 0 of 3 steps"},
		"no runs":       {day(0, nil, 0, 0), "Today (UTC) no runs Cost no data"},
		"older version": {nil, "Today (UTC) unknown Cost unknown"},
	} {
		t.Run(name, func(t *testing.T) {
			repo := activeRepository("o/r")
			repo.Today = tc.today
			if text := plainText(row(t, render(t, snapshot(repo)), "o/r")); !strings.HasSuffix(text, tc.want) {
				t.Errorf("row = %q, want the suffix %q", text, tc.want)
			}
		})
	}
	failed := activeRepository("o/r")
	failed.Today = &store.DaySummary{Day: "2026-12-27", Runs: store.RunCounts{Total: 3, Failed: 3}}
	page := render(t, snapshot(failed))
	requireAll(t, "failed runs", row(t, page, "o/r"), `3 runs · 0&nbsp;<span aria-hidden="true">✓</span><span class="sr-only">succeeded</span>`)
	requireAll(t, "repositories", page, `<h2 class="sr-only" id="repositories-title">Repositories</h2>`, `<span class="label">Today (UTC)</span>`)
	if strings.Contains(page, "Today is") {
		t.Error("the page still names the day above the rows")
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
		"Cost today (UTC) $30.78 measured in 6 of 7 repositories, 40 of 43 steps")

	for name, tc := range map[string]struct {
		cost fleet.CostSummary
		want costView
	}{
		"complete":   {fleet.CostSummary{Steps: store.Metric[float64]{Total: ptr(2.0), Measured: 1, Eligible: 1}, MeasuredRepositories: 1}, costView{"$2.00", "complete", "measured in 1 of 1 repository"}},
		"unmeasured": {fleet.CostSummary{Steps: store.Metric[float64]{Eligible: 3}, UnmeasuredRepositories: 2}, costView{"unknown", "unknown", "measured in 0 of 2 repositories"}},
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
	if got := plainText(tools); got != "All 5 Active 2 Needs attention 2 Stopped 1" {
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
	if got := plainText(block(t, page, `aria-label="Filter repositories">`, "</div>")); got != "All 1 Active 1 Needs attention 0 Stopped 0" {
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
		"antigravity Claude/GPT paused · next attempt 11:30 UTC", "codex paused · next attempt unknown")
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

func TestLimitsBlockStandsOnceAboveTheRepositories(t *testing.T) {
	window := func(percent float64) []store.LimitWindow {
		return []store.LimitWindow{{Kind: store.LimitWindow5h, UsedPercent: &percent, DurationSeconds: store.LimitWindow5hSeconds, ResetsAt: ptr(now.Add(4 * time.Hour))}}
	}
	snap := snapshot(activeRepository("o/a"), activeRepository("o/b"))
	snap.Limits = []store.ProviderLimits{
		{Provider: "claude", ObservedAt: now.Add(-30 * time.Minute), Windows: window(12)},
		{Provider: "codex", ObservedAt: now.Add(-30*time.Minute - time.Second), Windows: window(34)},
		{Provider: "empty", ObservedAt: now},
	}
	page := render(t, snap)
	if strings.Count(page, `id="limits"`) != 1 || strings.Index(page, `id="limits"`) > strings.Index(page, `id="totals"`) || strings.Index(page, `id="totals"`) > strings.Index(page, `id="repositories"`) {
		t.Fatal("want one limits block, then the totals and the repositories")
	}
	claude, codex := block(t, page, `data-provider="claude"`, "</li>"), block(t, page, `data-provider="codex"`, "</li>")
	requireAll(t, "claude", plainText(claude), "claude 5h 12%", "read at 09:30 UTC")
	requireAll(t, "codex", plainText(codex), "codex stale 5h 34%", "read at 09:29 UTC")
	if strings.Contains(claude, "stale") {
		t.Errorf("a reading of exactly 30 minutes is marked as stale: %s", claude)
	}
	if empty := block(t, page, `data-provider="empty"`, "</li>"); plainText(empty) != "> empty no data yet" || strings.Contains(empty, "0%") {
		t.Errorf("a reading without data shows usage: %s", empty)
	}
}

func TestNoReadingsAndNoRepositories(t *testing.T) {
	page := render(t, snapshot())
	limits := block(t, page, `<section id="limits"`, "</section>")
	requireAll(t, "limits", limits, "No data yet.")
	if strings.Contains(limits, "%") {
		t.Errorf("missing readings show usage: %s", limits)
	}
	requireAll(t, "page", page, "No factory of this user has stored its state on this machine yet.")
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
		if link != ` href="r/o/r/"` && link != ` href="statistics"` {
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
		"stopped":   {fleet.StateStopped, ptr(now.Add(-time.Hour)), "○ stopped since 10:00 UTC Slots"},
		"stopping":  {fleet.StateStopping, ptr(now.Add(-time.Hour)), "◐ stopping Slots"},
		"no signal": {fleet.StateNoSignal, ptr(now.Add(-time.Hour)), "⚠ no signal last report 0m ago, 10:00 UTC Slots"},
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
		".repo{position:relative;", ".repo:hover{background:var(--hover)}",
		`.repo-name>a::after{content:"";position:absolute;inset:0}`,
		".repo-name>a:focus-visible::after{outline:2px solid var(--info);",
		".repo-cost{align-items:flex-end;text-align:right}", ".repo-head>:last-child{text-align:right}")
	requireAll(t, "phone rules", block(t, css, "@media (max-width:700px){", "\n}"),
		".limit>.limit-note{display:none}",
		".repo{grid-template-columns:minmax(0,1fr) fit-content(48%)}",
		".repo-name{grid-column:1}", ".repo-state{grid-column:2;",
		".repo-runs,.repo-cost{display:none}")
	script, err := pageFiles.ReadFile("hub.js")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(script), "repo") {
		t.Error("a row must open its dashboard through its link alone")
	}
}

func TestPhoneLimitLineKeepsItsMarks(t *testing.T) {
	reading := func(provider string, observed time.Time, windows ...store.LimitWindow) store.ProviderLimits {
		return store.ProviderLimits{Provider: provider, ObservedAt: observed, Windows: windows}
	}
	five := func(percent *float64, reset time.Time) store.LimitWindow {
		return store.LimitWindow{Kind: store.LimitWindow5h, UsedPercent: percent, DurationSeconds: store.LimitWindow5hSeconds, ResetsAt: &reset}
	}
	weekly := func(percent *float64, reset time.Time) store.LimitWindow {
		return store.LimitWindow{Kind: store.LimitWindowWeekly, UsedPercent: percent, DurationSeconds: store.LimitWindowWeeklySeconds, ResetsAt: &reset}
	}
	snap := snapshot()
	snap.Limits = []store.ProviderLimits{
		reading("calm", now, five(ptr(5.0), now.Add(time.Hour)), weekly(ptr(5.0), now.Add(24*time.Hour))),
		reading("ahead", now, five(ptr(80.0), now.Add(4*time.Hour))),
		reading("ended", now, five(ptr(5.0), now.Add(time.Hour)), weekly(ptr(9.0), now.Add(-time.Hour))),
		reading("stale", now.Add(-time.Hour), five(ptr(5.0), now.Add(time.Hour))),
		reading("empty", now),
	}
	page := render(t, snap)
	for provider, tc := range map[string]struct{ head, line string }{
		"calm":  {"calm 5h 5% · wk 5%", `<p class="limit-short">5h resets 11:00 UTC</p>`},
		"ahead": {"ahead 5h 80%", `<p class="limit-short limit-short-ahead">5h resets 14:00 UTC · limit ~10:15 UTC at this pace</p>`},
		"ended": {"ended 5h 5% · wk 9% out of date", `<p class="limit-short">5h resets 11:00 UTC · wk window ended 09:00 UTC</p>`},
		"stale": {"stale stale 5h 5%", `<p class="limit-short">5h resets 11:00 UTC</p>`},
		"empty": {"empty no data yet", ""},
	} {
		markup := block(t, page, `data-provider="`+provider+`">`, "</li>")
		requireAll(t, provider, plainText(markup), tc.head)
		requireAll(t, provider, regexp.MustCompile(`</?time[^>]*>`).ReplaceAllString(markup, ""), tc.line)
		if tc.line == "" && strings.Contains(markup, "limit-short") {
			t.Errorf("%s: a reading without data has a short line: %s", provider, markup)
		}
	}
}
