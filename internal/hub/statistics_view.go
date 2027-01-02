package hub

import (
	"cmp"
	"fmt"
	"html/template"
	"math"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"dumb-factory/internal/fleet"
	"dumb-factory/internal/panel"
	"dumb-factory/internal/stats"
	"dumb-factory/internal/store"
)

const (
	maxTitleLength = 160
	adjustedLabel  = "adjusted"
	outsideLabel   = "outside quiet hours"

	minAdjustedShare = 0.5
	minReasonScale   = 0.5
)

type statisticsPage struct {
	Favicon       template.URL
	InstanceID    string
	Version       string
	RefreshMS     int64
	Assets        string
	Selected      selection
	Periods       []periodView
	Choices       []choiceView
	AllHref       string
	Dates         string
	PreviousDates string
	Schedule      string
	Quiet         bool
	Counted       int
	Total         int
	Delivered     int
	Signals       signalsView
	Tiles         []tileView
	Phases        phasesView
	Slots         slotsUseView
	Compared      tableView
	Details       []foldView
	Sessions      sessionsView
}

type choiceView struct {
	Name     string
	Value    string
	Selected bool
}

type phasesView struct {
	Rows  []phaseView
	Scale string
}

type phaseView struct {
	Key, Name    string
	Nested       bool
	Fired        bool
	Bar, Whisker string
	Over         bool
	Median       figureView
	P90          string
	Adjusted     *figureView
}

type slotsUseView struct {
	Recorded  string
	Running   string
	Notes     []string
	Bar       []barPart
	States    []slotShare
	FreeShare string
	Reasons   []freeReason
}

type slotShare struct {
	Key, Name string
	Figure    figureView
}

type freeReason struct {
	Key, Name string
	Fired     bool
	Figure    figureView
	Bar, Mark string
	Note      string
}

type foldView struct {
	Key     string
	Title   string
	Summary string
	Tone    string
	Bar     []barPart
	Table   tableView
	Empty   string
	Notes   []string
}

type periodView struct {
	Days     int
	Href     string
	Selected bool
}

type tileView struct {
	Key     string
	Label   string
	Rule    string
	Figures []figureView
}

type tableView struct {
	Key  string
	Name string
	Head []string
	Rows []rowCells
}

type rowCells struct {
	Key      string
	Name     string
	Sub      string
	Labels   []string
	Href     string
	Nested   bool
	Swatch   string
	Excluded *exclusionView
	Cells    []cellView
}

type cellView struct {
	Label   string
	Absent  bool
	Figures []figureView
	Links   []linkView
}

type linkView struct {
	ID       string
	Text     string
	Context  string
	Href     string
	External bool
}

type exclusionView struct {
	Text  string
	Until *panel.Clock
}

type barPart struct {
	Key   string
	Start string
	Width string
}

func newStatisticsPage(snapshot *statisticsSnapshot, selected selection, schedule Schedule) statisticsPage {
	at := snapshot.query.Now
	p := statisticsPage{Favicon: panel.FaviconURL, Selected: selected, AllHref: statisticsHref(selected.Days, ""), Schedule: "quiet hours off"}
	if schedule.quietHours != "" {
		p.Quiet = true
		p.Schedule = "quiet hours " + schedule.quietHours + " · " + schedule.zoneText(at)
	}
	for _, days := range statisticsPeriods {
		p.Periods = append(p.Periods, periodView{Days: days, Href: statisticsHref(days, selected.Repository), Selected: days == selected.Days})
	}
	p.Choices = []choiceView{{Name: fmt.Sprintf("All (%d)", len(snapshot.repositories)), Selected: selected.Repository == "" && !selected.Unusable()}}
	for _, r := range snapshot.repositories {
		p.Choices = append(p.Choices, choiceView{Name: r.Name, Value: r.Name, Selected: r.Name == selected.Repository && !selected.Unusable()})
	}
	if selected.Unusable() {
		return p
	}
	query := snapshot.query
	query.Days, query.Repository = selected.Days, selected.Repository
	p.Sessions = newSessionsView(snapshot.sessions, query)
	report := snapshot.report
	if selected.Days != defaultPeriod || selected.Repository != "" {
		report = stats.Calculate(snapshot.repositories, query)
	}
	p.Dates, p.PreviousDates = datesText(report.Current), datesText(report.Previous)
	p.Counted, p.Total = report.Counted, report.Total
	b := statisticsBuilder{quiet: schedule.quietHours != "", days: selected.Days, at: at}
	p.Compared = b.repositories(report.Repositories)
	if report.Counted == 0 {
		return p
	}
	current, previous := report.Current, report.Previous
	p.Delivered = current.Delivered.Count
	p.Signals = b.signals(report)
	p.Tiles = b.tiles(current, previous)
	p.Phases = b.phases(current, previous, report.Signals)
	p.Slots = b.slots(current.Slots, previous.Slots, report.Checks)
	p.Details = b.details(current, previous)
	return p
}

func statisticsHref(days int, repository string) string {
	query := url.Values{"days": {strconv.Itoa(days)}}
	if repository != "" {
		query.Set("repository", repository)
	}
	return "statistics?" + query.Encode()
}

func datesText(p stats.Period) string {
	return p.Start.Format("Jan 2") + " – " + p.End.AddDate(0, 0, -1).Format("Jan 2")
}

type statisticsBuilder struct {
	quiet bool
	days  int
	at    time.Time
}

func coversEnoughAdjusted(c stats.Coverage) bool {
	return c.Total > 0 && float64(c.Counted) >= minAdjustedShare*float64(c.Total)
}

func (b statisticsBuilder) times(current, previous stats.TimeStats) []figureView {
	figures := []figureView{unit(secondsText).distribution(current.Elapsed, previous.Elapsed, tasksSample).toned(true)}
	if b.quiet && coversEnoughAdjusted(current.Adjusted.Median.Coverage) {
		adjusted := unit(secondsText).distribution(current.Adjusted, previous.Adjusted, tasksSample).toned(true)
		adjusted.Label = adjustedLabel
		figures = append(figures, adjusted)
	}
	return figures
}

func (b statisticsBuilder) tiles(current, previous stats.Period) []tileView {
	return []tileView{
		{"cost", "Cost per task", "", []figureView{costPerTaskFigure(current, previous)}},
		{"delivery", "Delivery time", "", b.times(current.Seconds[stats.Delivery], previous.Seconds[stats.Delivery])},
		{"approvals", "First-round approvals", "signal below " + shareText(stats.ApprovalFloor), []figureView{unit(shareText).figure(current.FirstApproval, previous.FirstApproval, reviewedSample).toned(false)}},
		{"rounds", "Review rounds", "", []figureView{unit(roundsText).figure(current.ReviewRounds, previous.ReviewRounds, reviewedSample).toned(true).noted("per reviewed task")}},
		{"working", "Working share", "", []figureView{unit(shareText).figure(current.Slots.Working, previous.Slots.Working, hoursSample).toned(false).noted("of slot time")}},
	}
}

func costPerTaskFigure(current, previous stats.Period) figureView {
	if partial := current.PartialCostUSD; current.CostUSD.Median.Value == nil && partial.Value != nil {
		return partialCostFigure(*partial.Value, partial.Coverage).noted("· partial")
	}
	return unit(costText).distribution(current.CostUSD, previous.CostUSD, tasksSample).toned(true)
}

func reportedCostFigure(totals stats.TaskTotals) figureView {
	if partial := totals.PartialCostUSD; totals.CostUSD.Measured == 0 && partial.Total != nil {
		return partialCostFigure(*partial.Total, stats.Coverage{Counted: partial.Measured, Total: partial.Eligible})
	}
	return metricFigure(costText, totals.CostUSD, tasksSample)
}

func (b statisticsBuilder) outcomes(current, previous stats.Period) tableView {
	t := tableView{Key: "outcomes", Name: "Outcome", Head: []string{"Tasks", "Reported cost", "Tokens", "Tokens per task"}}
	add := func(key, name string, totals stats.TaskTotals, perTask figureView) {
		t.add(rowCells{Key: key, Name: name}, []figureView{countFigure(totals.Count)},
			[]figureView{reportedCostFigure(totals)}, []figureView{metricFigure(tokensText, totals.Tokens, tasksSample)}, []figureView{perTask})
	}
	add("delivered", "Delivered", current.Delivered, unit(tokensText).distribution(current.Tokens, previous.Tokens, tasksSample).toned(true))
	add("unmerged", "Ended without a merge", current.Unmerged, absentFigure())
	return t
}

func (t *tableView) add(row rowCells, cells ...[]figureView) {
	for i, figures := range cells {
		row.Cells = append(row.Cells, cellView{Label: t.Head[i], Absent: len(figures) == 1 && figures[0].State == "absent", Figures: figures})
	}
	t.Rows = append(t.Rows, row)
}

var phaseRows = []struct {
	phase  stats.Phase
	name   string
	nested bool
	human  bool
}{
	{stats.Delivery, "Delivery time", false, true},
	{stats.Coding, "Coding", false, false},
	{stats.Review, "Review", false, false},
	{stats.Fix, "Fix", false, false},
	{stats.ConflictRepair, "Conflict repair", false, false},
	{stats.LimitPause, "Limit pause", false, false},
	{stats.AfterReady, "After Ready", false, true},
	{stats.CI, "CI in last wait", true, false},
	{stats.Merge, "Merge in last wait", true, true},
	{stats.Other, "Other", false, false},
	{stats.HumanWait, "Human wait", false, true},
}

var phaseScales = []time.Duration{
	5 * time.Minute, 15 * time.Minute, 30 * time.Minute, time.Hour, 2 * time.Hour, 4 * time.Hour, 8 * time.Hour, 12 * time.Hour,
	24 * time.Hour, 2 * 24 * time.Hour, 7 * 24 * time.Hour, 14 * 24 * time.Hour, 30 * 24 * time.Hour,
}

func phaseScale(longest float64) time.Duration {
	for _, scale := range phaseScales {
		if longest <= scale.Seconds() {
			return scale
		}
	}
	return time.Duration(math.Ceil(longest)) * time.Second
}

func scaleText(scale time.Duration) string {
	switch {
	case scale < time.Hour:
		return strconv.Itoa(int(scale.Minutes())) + "m"
	case scale < 24*time.Hour:
		return strconv.Itoa(int(scale.Hours())) + "h"
	default:
		return strconv.Itoa(int(scale.Hours()/24)) + "d"
	}
}

func (b statisticsBuilder) phases(current, previous stats.Period, fired []stats.Signal) phasesView {
	var longest float64
	for _, row := range phaseRows {
		if median := current.Seconds[row.phase].Elapsed.Median.Value; median != nil {
			longest = max(longest, *median)
		}
	}
	scale := phaseScale(longest)
	v := phasesView{Scale: scaleText(scale)}
	for _, row := range phaseRows {
		now, before := current.Seconds[row.phase], previous.Seconds[row.phase]
		line := phaseView{Key: string(row.phase), Name: row.name, Nested: row.nested, Median: unit(secondsText).figure(now.Elapsed.Median, before.Elapsed.Median, tasksSample).toned(true)}
		if row.phase == stats.HumanWait {
			line.Name += " (overlaps)"
		}
		line.Fired = slices.ContainsFunc(fired, func(s stats.Signal) bool { return s.Kind == stats.PhaseTime && s.Phase == row.phase })
		if median := now.Elapsed.Median.Value; median != nil && *median > 0 {
			line.Bar = svgPercent(max(*median/scale.Seconds(), 0.01))
		}
		if p90 := now.Elapsed.P90; p90 != nil {
			line.P90 = secondsText(*p90)
			line.Over = *p90 > scale.Seconds()
			if *p90 > 0 {
				line.Whisker = svgPercent(min(*p90/scale.Seconds(), 1))
			}
		}
		if b.quiet && row.human {
			adjusted := unit(secondsText).distribution(now.Adjusted, before.Adjusted, tasksSample).toned(true)
			line.Adjusted = &adjusted
		}
		v.Rows = append(v.Rows, line)
	}
	return v
}

func svgPercent(share float64) string {
	return strconv.FormatFloat(math.Round(share*1e4)/100, 'f', -1, 64) + "%"
}

var freeReasons = []struct{ key, name string }{
	{"no_tasks", "No eligible tasks"},
	{"blocked", "Blocked by open issues"},
	{"blocked_by_merge", "Blocked by merges"},
	{"unknown", "Reason unknown"},
	{"paused", "Coder provider paused"},
	{"pr_limit", "Open PR limit"},
}

func (b statisticsBuilder) slots(current, previous stats.SlotUse, checks []stats.Signal) slotsUseView {
	v := slotsUseView{Recorded: hoursSample.coverage(current.Hours), Notes: incompleteNotes(current)}
	if current.Elapsed.Running != nil {
		v.Running = secondsText(current.Elapsed.Running.Seconds())
	}
	var working []string
	if total := current.Elapsed.Total; total != nil && current.Working.Value != nil {
		working = []string{secondsText(*current.Working.Value*total.Seconds()) + " of slot time"}
	}
	var shares []namedShare
	for _, state := range []struct {
		key, name   string
		now, before stats.Figure
		notes       []string
	}{
		{"working", "Working", current.Working, previous.Working, working},
		{"waiting", "Waiting for merge", current.Waiting, previous.Waiting, b.slotTime(current.Elapsed.Waiting, current.Outside.Waiting, current.Outside.Estimated)},
		{"paused", "Paused", current.Paused, previous.Paused, []string{"provider pauses"}},
		{"free", "Free", current.Free, previous.Free, []string{"see below"}},
	} {
		v.States = append(v.States, slotShare{state.key, state.name, unit(shareText).figure(state.now, state.before, hoursSample).noted(state.notes...)})
		shares = append(shares, namedShare{state.key, state.now.Value})
	}
	if len(current.FreeByReason) == 0 {
		return v
	}
	v.Bar, v.FreeShare = stackedBar(shares), figureText(shareText, current.Free)
	v.Reasons = b.freeReasons(current, previous, checks)
	return v
}

func (b statisticsBuilder) freeReasons(current, previous stats.SlotUse, checks []stats.Signal) []freeReason {
	reasons := slices.Clone(freeReasons)
	known := make(map[string]bool, len(reasons))
	for _, reason := range reasons {
		known[reason.key] = true
	}
	var others []string
	for key := range current.FreeByReason {
		if !known[key] {
			others = append(others, key)
		}
	}
	slices.Sort(others)
	for _, key := range others {
		reasons = append(reasons, struct{ key, name string }{key, shorten(key, maxLabelLength)})
	}
	share := func(key string) float64 {
		if value := current.FreeByReason[key].Value; value != nil {
			return *value
		}
		return 0
	}
	slices.SortStableFunc(reasons, func(x, y struct{ key, name string }) int { return cmp.Compare(share(y.key), share(x.key)) })
	scale := max(minReasonScale, share(reasons[0].key))
	var rows []freeReason
	for _, reason := range reasons {
		row := freeReason{Key: reason.key, Name: reason.name, Figure: unit(shareText).figure(current.FreeByReason[reason.key], previous.FreeByReason[reason.key], hoursSample)}
		row.Bar = svgPercent(share(reason.key) / scale)
		var notes []string
		switch reason.key {
		case "no_tasks":
			b.markReason(&row, &notes, stats.NoEligibleTasks, stats.MinNoTasks, scale, checks)
		case "blocked_by_merge":
			notes = b.slotTime(current.Elapsed.BlockedByMerge, current.Outside.BlockedByMerge, current.Outside.Estimated)
			b.markReason(&row, &notes, stats.BlockedByMerges, stats.MinBlocked, scale, checks)
		}
		row.Note = strings.Join(notes, " · ")
		rows = append(rows, row)
	}
	return rows
}

func (b statisticsBuilder) markReason(row *freeReason, notes *[]string, kind stats.SignalKind, threshold, scale float64, checks []stats.Signal) {
	row.Mark = svgPercent(threshold / scale)
	rule := "signal at ≥" + shareText(threshold)
	if kind == stats.BlockedByMerges && b.quiet {
		rule += " " + outsideLabel
	}
	var repositories, short int
	var running *time.Duration
	for _, check := range checks {
		if check.Kind != kind {
			continue
		}
		repositories++
		row.Fired = row.Fired || check.State == stats.SignalFired
		if check.State == stats.SignalInsufficient {
			short++
			running = check.Slots.Running
		}
	}
	if repositories > 1 {
		rule += " in one repository"
	}
	*notes = append(*notes, rule)
	switch {
	case row.Fired:
		*notes = append(*notes, "signal")
	case short == 1 && repositories == 1:
		*notes = append(*notes, "not enough data: "+runningNeed(running))
	case short == repositories:
		*notes = append(*notes, "not enough data")
	}
}

func (b statisticsBuilder) slotTime(elapsed, outside *time.Duration, estimated bool) []string {
	if elapsed == nil {
		return nil
	}
	notes := []string{secondsText(elapsed.Seconds()) + " of slot time"}
	if !b.quiet || outside == nil {
		return notes
	}
	note := secondsText(outside.Seconds()) + " " + outsideLabel
	if estimated {
		note += ", estimated"
	}
	return append(notes, note)
}

func incompleteNotes(s stats.SlotUse) []string {
	if len(s.IncompleteDays) == 0 {
		return nil
	}
	return []string{"Incomplete records on " + strings.Join(s.IncompleteDays, ", ") + "."}
}

type namedShare struct {
	key   string
	value *float64
}

func stackedBar(shares []namedShare) []barPart {
	var parts []barPart
	var start float64
	for _, share := range shares {
		if share.value == nil {
			return nil
		}
		if *share.value > 0 {
			parts = append(parts, barPart{Key: share.key, Start: svgPercent(start), Width: svgPercent(*share.value)})
		}
		start += *share.value
	}
	return parts
}

func (b statisticsBuilder) repositories(repositories []stats.Repository) tableView {
	t := tableView{Key: "repositories", Name: "Repository", Head: []string{"Delivered", "Cost / task", "Delivery", "1st-round ok", "Rounds", "Working"}}
	for _, r := range repositories {
		row := rowCells{Key: r.Name, Name: r.Name, Href: statisticsHref(b.days, r.Name)}
		if r.Excluded != "" {
			row.Excluded = b.exclusion(r)
			t.add(row)
			continue
		}
		cells := [][]figureView{{countFigure(r.Current.Delivered.Count)}}
		for _, tile := range b.tiles(r.Current, r.Previous) {
			for i := range tile.Figures {
				tile.Figures[i].Notes, tile.Figures[i].Compact = nil, true
			}
			cells = append(cells, tile.Figures)
		}
		t.add(row, cells...)
	}
	return t
}

func (b statisticsBuilder) exclusion(r stats.Repository) *exclusionView {
	if r.Excluded == fleet.StatisticsOutdated {
		until := panel.NewClock(r.RecordedUntil, b.at)
		return &exclusionView{Text: "recorded until", Until: &until}
	}
	file := firstText(r.File, "its data")
	texts := map[fleet.StatisticsExclusion]string{
		fleet.StatisticsNoData:      "no data yet",
		fleet.StatisticsTasksFailed: "the last write of its task records failed",
		fleet.StatisticsMissing:     file + " is missing",
		fleet.StatisticsUnreadable:  file + " cannot be read",
		fleet.StatisticsTooLarge:    file + " is too large",
		fleet.StatisticsDamaged:     file + " is damaged",
		fleet.StatisticsUnsupported: file + " comes from a newer version",
	}
	return &exclusionView{Text: firstText(texts[r.Excluded], file+" cannot be used")}
}

var roleNames = map[string]string{"implementation": "coding", "fix": "fixing", "conflict": "conflict repair", "archive": "archiving", "review": "reviewing"}

func (b statisticsBuilder) work(work []stats.AgentWork) tableView {
	t := tableView{Key: "work", Name: "Agent · role", Head: []string{"Steps", "Input", "Output", "Cost"}}
	for i, a := range work {
		steps := figureView{Value: "unknown", State: "unknown"}
		if a.Steps != nil {
			steps = countFigure(*a.Steps)
		}
		in, out := metricFigure(tokensText, a.InputTokens, stepsSample), metricFigure(tokensText, a.OutputTokens, stepsSample)
		row := rowCells{
			Key:  strconv.Itoa(i),
			Name: shorten(firstText(a.Provider, "unknown provider"), maxLabelLength) + " · " + shorten(firstText(a.Model, "unknown model"), maxLabelLength) + " · " + shorten(firstText(roleNames[a.Role], a.Role, "unknown role"), maxLabelLength),
		}
		t.add(row, []figureView{steps}, []figureView{in}, []figureView{out}, []figureView{metricFigure(costText, a.CostUSD, stepsSample)})
	}
	return t
}

func (b statisticsBuilder) limits(limits []stats.WeeklyLimit) tableView {
	t := tableView{Key: "limits", Name: "Provider · group", Head: []string{"Observed use", "Coverage"}}
	for i, limit := range byObservedUse(limits) {
		figure := figureView{Value: "unknown", State: "unknown"}
		if limit.Points != nil {
			figure.Value, figure.State = observedPointsText(*limit.Points), "complete"
		}
		t.add(rowCells{Key: strconv.Itoa(i), Name: limitName(limit)}, []figureView{figure}, []figureView{coverageFigure(daysSample.coverage(limit.Days))})
	}
	return t
}

func byObservedUse(limits []stats.WeeklyLimit) []stats.WeeklyLimit {
	sorted := slices.Clone(limits)
	points := func(limit stats.WeeklyLimit) float64 {
		if limit.Points == nil {
			return -1
		}
		return *limit.Points
	}
	slices.SortStableFunc(sorted, func(x, y stats.WeeklyLimit) int { return cmp.Compare(points(y), points(x)) })
	return sorted
}

func limitName(limit stats.WeeklyLimit) string {
	name := shorten(firstText(limit.Provider, "unknown provider"), maxLabelLength)
	if limit.Group != "" {
		name += " · " + shorten(limit.Group, maxLabelLength)
	}
	return name
}

func (b statisticsBuilder) tests(current, previous stats.Period) tableView {
	t := tableView{Key: "tests", Name: "Commands", Head: []string{"Share of coding and fix time", "Coverage"}}
	figure := unit(shareText).figure(current.TestTime, previous.TestTime, commandsSample)
	coverage := figure.Coverage + " in " + strconv.Itoa(current.TestTasks.Counted) + " of " + tasksSample.count(current.TestTasks.Total)
	figure.Short = ""
	t.add(rowCells{Key: "tests", Name: "Tests"}, []figureView{figure}, []figureView{coverageFigure(coverage)})
	return t
}

func (b statisticsBuilder) changes(current, previous stats.ChangeMix) (tableView, []barPart) {
	t := tableView{Key: "changes", Name: "Kind", Head: []string{"Share of lines", "Coverage"}}
	var shares []namedShare
	for _, group := range []struct {
		key, name   string
		now, before stats.Figure
	}{
		{"code", "Code", current.Code, previous.Code},
		{"tests", "Tests", current.Tests, previous.Tests},
		{"test-data", "Test data", current.TestData, previous.TestData},
		{"documentation", "Documentation", current.Documentation, previous.Documentation},
		{"other", "Other files", current.Other, previous.Other},
	} {
		figure := unit(shareText).figure(group.now, group.before, tasksSample)
		figure.Short = ""
		t.add(rowCells{Key: group.key, Name: group.name, Swatch: group.key}, []figureView{figure}, []figureView{coverageFigure(figure.Coverage)})
		shares = append(shares, namedShare{group.key, group.now.Value})
	}
	return t, stackedBar(shares)
}

func (b statisticsBuilder) tasks(key, name string, tasks []stats.Task) tableView {
	t := tableView{Key: key, Name: name, Head: []string{"Cost", "Delivery", "PR"}}
	for i, task := range tasks {
		cost, seconds := []figureView{valueFigure(costText, task.CostUSD)}, []figureView{valueFigure(secondsText, durationSeconds(task.Elapsed))}
		if b.quiet {
			adjusted := valueFigure(secondsText, durationSeconds(task.Adjusted))
			adjusted.Label = adjustedLabel
			seconds = append(seconds, adjusted)
		}
		title := shorten(panel.TaskTitle(task.Title), maxTitleLength)
		if task.IssueNumber > 0 {
			title = strings.TrimSpace("#" + strconv.Itoa(task.IssueNumber) + " " + title)
		}
		row := rowCells{Key: key + "-" + strconv.Itoa(i+1), Name: firstText(title, "Untitled task"), Sub: task.Repository}
		t.add(row, cost, seconds, nil)
		cells := t.Rows[len(t.Rows)-1].Cells
		cells[len(cells)-1].Links = taskLinks(key, task)
	}
	return t
}

func taskLinks(list string, task stats.Task) []linkView {
	var links []linkView
	cycle := url.PathEscape(task.CycleID)
	id := list + "-" + task.Repository + "/" + cycle
	context := "of " + task.Repository
	if task.IssueNumber > 0 {
		context = "for #" + strconv.Itoa(task.IssueNumber) + " " + context
	}
	if href := store.SafeLink(task.PRURL); href != "" {
		text := "Pull request"
		if number := store.PRNumber(href); number > 0 {
			text = "PR #" + strconv.Itoa(number)
		}
		links = append(links, linkView{ID: id + "-pr", Text: text, Context: context, Href: href, External: true})
	}
	if task.Listed {
		links = append(links, linkView{ID: id + "-page", Text: "Task page", Context: context, Href: strings.TrimPrefix(repositoryPrefix, "/") + task.Repository + "/#task=" + cycle})
	}
	return links
}

func durationSeconds(d *time.Duration) *float64 {
	if d == nil {
		return nil
	}
	seconds := d.Seconds()
	return &seconds
}

func valueFigure(u unit, value *float64) figureView {
	if value == nil {
		return figureView{Value: "unknown", State: "unknown"}
	}
	return figureView{Value: u(*value), State: "complete"}
}

func firstText(texts ...string) string {
	for _, text := range texts {
		if text != "" {
			return text
		}
	}
	return ""
}
