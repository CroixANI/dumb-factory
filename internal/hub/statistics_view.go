package hub

import (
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
)

type statisticsPage struct {
	Favicon       template.URL
	InstanceID    string
	Version       string
	RefreshMS     int64
	Assets        string
	Selected      selection
	Periods       []periodView
	AllHref       string
	Dates         string
	PreviousDates string
	Zone          string
	QuietHours    string
	Repositories  int
	Counted       int
	Total         int
	Tiles         []tileView
	Outcomes      tableView
	Phases        tableView
	Slots         tableView
	SlotBar       []barPart
	SlotTime      []string
	Compared      tableView
	Work          tableView
	Limits        tableView
	Tests         tableView
	Changes       tableView
	ChangeBar     []barPart
	Tasks         []tableView

	Signals          []signalView
	SignalsAvailable bool
}

type periodView struct {
	Days     int
	Href     string
	Selected bool
}

type tileView struct {
	Key     string
	Label   string
	Figures []figureView
}

type tableView struct {
	Key  string
	Name string
	Head []string
	Rows []rowCells
}

func (t tableView) Adjusted() bool {
	return slices.ContainsFunc(t.Rows, func(row rowCells) bool {
		return slices.ContainsFunc(row.Cells, func(cell cellView) bool { return hasAdjusted(cell.Figures) })
	})
}

func (p statisticsPage) TilesAdjusted() bool {
	return slices.ContainsFunc(p.Tiles, func(tile tileView) bool { return hasAdjusted(tile.Figures) })
}

func hasAdjusted(figures []figureView) bool {
	return slices.ContainsFunc(figures, func(figure figureView) bool { return figure.Label == adjustedLabel })
}

type rowCells struct {
	Key      string
	Name     string
	Sub      string
	Href     string
	Nested   bool
	Swatch   string
	Bar      string
	Links    []linkView
	Excluded *exclusionView
	Cells    []cellView
}

type cellView struct {
	Label   string
	Absent  bool
	Figures []figureView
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
	p := statisticsPage{
		Favicon: panel.FaviconURL, Selected: selected, AllHref: statisticsHref(selected.Days, ""),
		Zone: schedule.zoneText(at), QuietHours: schedule.quietHours, Repositories: len(snapshot.repositories),
	}
	for _, days := range statisticsPeriods {
		p.Periods = append(p.Periods, periodView{Days: days, Href: statisticsHref(days, selected.Repository), Selected: days == selected.Days})
	}
	if selected.Unusable() {
		return p
	}
	report := snapshot.report
	if selected.Days != defaultPeriod || selected.Repository != "" {
		query := snapshot.query
		query.Days, query.Repository = selected.Days, selected.Repository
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
	p.Tiles = b.tiles(current, previous)
	p.SignalsAvailable = report.SignalsAvailable
	for _, signal := range report.Signals {
		p.Signals = append(p.Signals, b.signal(signal))
	}
	p.Outcomes = b.outcomes(current, previous)
	p.Phases = b.phases(current, previous)
	p.Slots, p.SlotBar = b.slots(current.Slots, previous.Slots)
	p.SlotTime = slotTimeNotes(current.Slots)
	p.Work, p.Limits = b.work(current.Work), b.limits(current.Limits)
	p.Tests = b.tests(current, previous)
	p.Changes, p.ChangeBar = b.changes(current.Changes, previous.Changes)
	p.Tasks = []tableView{b.tasks("expensive", "Most expensive", current.MostExpensive), b.tasks("slowest", "Slowest", current.Slowest)}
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
	return p.Start.Format("Jan 2") + " – " + p.End.AddDate(0, 0, -1).Format("Jan 2, 2006")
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
	figures := []figureView{unit(secondsText).distribution(current.Elapsed, previous.Elapsed, tasksSample)}
	if b.quiet && coversEnoughAdjusted(current.Adjusted.Median.Coverage) {
		adjusted := unit(secondsText).distribution(current.Adjusted, previous.Adjusted, tasksSample)
		adjusted.Label = adjustedLabel
		figures = append(figures, adjusted)
	}
	return figures
}

func (b statisticsBuilder) tiles(current, previous stats.Period) []tileView {
	return []tileView{
		{"cost", "Cost per task", []figureView{unit(costText).distribution(current.CostUSD, previous.CostUSD, tasksSample)}},
		{"delivery", "Delivery time", b.times(current.Seconds[stats.Delivery], previous.Seconds[stats.Delivery])},
		{"approvals", "First-round approvals", []figureView{unit(shareText).figure(current.FirstApproval, previous.FirstApproval, reviewedSample)}},
		{"rounds", "Review rounds per reviewed task", []figureView{unit(roundsText).figure(current.ReviewRounds, previous.ReviewRounds, reviewedSample)}},
		{"working", "Working share of slot time", []figureView{unit(shareText).figure(current.Slots.Working, previous.Slots.Working, hoursSample)}},
	}
}

func (b statisticsBuilder) outcomes(current, previous stats.Period) tableView {
	t := tableView{Key: "outcomes", Name: "Outcome", Head: []string{"Tasks", "Reported cost", "Tokens", "Tokens per task"}}
	add := func(key, name string, totals stats.TaskTotals, perTask figureView) {
		t.add(rowCells{Key: key, Name: name}, []figureView{countFigure(totals.Count)},
			[]figureView{metricFigure(costText, totals.CostUSD, tasksSample)}, []figureView{metricFigure(tokensText, totals.Tokens, tasksSample)}, []figureView{perTask})
	}
	add("delivered", "Delivered", current.Delivered, unit(tokensText).distribution(current.Tokens, previous.Tokens, tasksSample))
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
	{stats.CI, "CI in the last wait", true, false},
	{stats.Merge, "Merge in the last wait", true, true},
	{stats.Other, "Other", false, false},
	{stats.HumanWait, "Human wait within these phases", false, true},
}

func (b statisticsBuilder) phases(current, previous stats.Period) tableView {
	t := tableView{Key: "phases", Name: "Phase", Head: []string{"Median per task"}}
	if b.quiet {
		t.Head = append(t.Head, "Adjusted median")
	}
	var longest float64
	for _, row := range phaseRows {
		if median := current.Seconds[row.phase].Elapsed.Median.Value; median != nil {
			longest = max(longest, *median)
		}
	}
	for _, row := range phaseRows {
		now, before := current.Seconds[row.phase], previous.Seconds[row.phase]
		cells := [][]figureView{{unit(secondsText).distribution(now.Elapsed, before.Elapsed, tasksSample)}}
		if b.quiet {
			adjusted := absentFigure()
			if row.human {
				adjusted = unit(secondsText).distribution(now.Adjusted, before.Adjusted, tasksSample)
			}
			cells = append(cells, []figureView{adjusted})
		}
		cellsRow := rowCells{Key: string(row.phase), Name: row.name, Nested: row.nested}
		if median := now.Elapsed.Median.Value; median != nil && *median > 0 {
			cellsRow.Bar = svgPercent(*median / longest)
		}
		t.add(cellsRow, cells...)
	}
	return t
}

func svgPercent(share float64) string {
	return strconv.FormatFloat(math.Round(share*1e4)/100, 'f', -1, 64) + "%"
}

var freeReasons = []struct{ key, name string }{
	{"paused", "The coder's provider is paused"},
	{"pr_limit", "Limit of open pull requests"},
	{"blocked_by_merge", "Blocked by merges"},
	{"unknown", "Reason unknown"},
	{"blocked", "Blocked by open issues"},
	{"no_tasks", "No eligible tasks"},
}

func (b statisticsBuilder) slots(current, previous stats.SlotUse) (tableView, []barPart) {
	t := tableView{Key: "slots", Name: "Slots", Head: []string{"Share of slot time"}}
	states := []struct {
		key, name   string
		now, before stats.Figure
	}{
		{"working", "Working", current.Working, previous.Working},
		{"waiting", "Waiting for merge", current.Waiting, previous.Waiting},
		{"paused", "Paused", current.Paused, previous.Paused},
		{"free", "Free", current.Free, previous.Free},
	}
	shares := make([]namedShare, 0, len(states))
	for _, state := range states {
		figure := unit(shareText).figure(state.now, state.before, hoursSample)
		if state.key == "waiting" {
			figure.Notes = b.slotTime(current.Elapsed.Waiting, current.Outside.Waiting, current.Outside.Estimated)
		}
		t.add(rowCells{Key: state.key, Name: state.name, Swatch: state.key}, []figureView{figure})
		shares = append(shares, namedShare{state.key, state.now.Value})
	}
	reason := func(key, name string) {
		figure := unit(shareText).figure(current.FreeByReason[key], previous.FreeByReason[key], hoursSample)
		if key == "blocked_by_merge" {
			figure.Notes = b.slotTime(current.Elapsed.BlockedByMerge, current.Outside.BlockedByMerge, current.Outside.Estimated)
		}
		figure.Coverage = ""
		t.add(rowCells{Key: "free-" + key, Name: name, Nested: true}, []figureView{figure})
	}
	if len(current.FreeByReason) == 0 {
		return t, nil
	}
	known := make(map[string]bool, len(freeReasons))
	for _, r := range freeReasons {
		known[r.key] = true
		reason(r.key, r.name)
	}
	var others []string
	for key := range current.FreeByReason {
		if !known[key] {
			others = append(others, key)
		}
	}
	slices.Sort(others)
	for _, key := range others {
		reason(key, shorten(key, maxLabelLength))
	}
	return t, stackedBar(shares)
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

func slotTimeNotes(s stats.SlotUse) []string {
	var notes []string
	if s.Elapsed.Running != nil && s.Elapsed.Total != nil {
		notes = append(notes, "Factories ran for "+secondsText(s.Elapsed.Running.Seconds())+" with "+secondsText(s.Elapsed.Total.Seconds())+" of slot time.")
	}
	if len(s.IncompleteDays) > 0 {
		notes = append(notes, "Incomplete records on "+strings.Join(s.IncompleteDays, ", ")+".")
	}
	return notes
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
	t := tableView{Key: "repositories", Name: "Repository", Head: []string{"Delivered tasks", "Cost per task", "Delivery time", "First-round approvals", "Review rounds", "Working share"}}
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
				tile.Figures[i].Notes = nil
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

var roleNames = map[string]string{"implementation": "coding", "fix": "fix", "conflict": "conflict repair", "archive": "release archive", "review": "review"}

func (b statisticsBuilder) work(work []stats.AgentWork) tableView {
	t := tableView{Key: "work", Name: "Agent", Head: []string{"Steps", "Tokens", "Reported cost"}}
	for i, a := range work {
		steps := figureView{Value: "unknown", State: "unknown"}
		if a.Steps != nil {
			steps = countFigure(*a.Steps)
		}
		in, out := metricFigure(tokensText, a.InputTokens, stepsSample), metricFigure(tokensText, a.OutputTokens, stepsSample)
		in.Label, out.Label = "in", "out"
		row := rowCells{
			Key:  strconv.Itoa(i),
			Name: shorten(firstText(a.Provider, "unknown provider"), maxLabelLength) + " · " + shorten(firstText(a.Model, "unknown model"), maxLabelLength),
			Sub:  shorten(firstText(roleNames[a.Role], a.Role, "unknown role"), maxLabelLength),
		}
		t.add(row, []figureView{steps}, []figureView{in, out}, []figureView{metricFigure(costText, a.CostUSD, stepsSample)})
	}
	return t
}

func (b statisticsBuilder) limits(limits []stats.WeeklyLimit) tableView {
	t := tableView{Key: "limits", Name: "Weekly limit", Head: []string{"Observed use"}}
	for i, limit := range limits {
		figure := figureView{Value: "unknown", State: "unknown", Coverage: daysSample.coverage(limit.Days)}
		if limit.Points != nil {
			figure.Value, figure.State = observedPointsText(*limit.Points), "complete"
		}
		name := shorten(firstText(limit.Provider, "unknown provider"), maxLabelLength)
		if limit.Group != "" {
			name += " · " + shorten(limit.Group, maxLabelLength)
		}
		t.add(rowCells{Key: strconv.Itoa(i), Name: name}, []figureView{figure})
	}
	return t
}

func (b statisticsBuilder) tests(current, previous stats.Period) tableView {
	t := tableView{Key: "tests", Name: "Commands", Head: []string{"Share of coding and fix time"}}
	figure := unit(shareText).figure(current.TestTime, previous.TestTime, commandsSample)
	figure.Notes = append(figure.Notes, "in "+strconv.Itoa(current.TestTasks.Counted)+" of "+tasksSample.count(current.TestTasks.Total))
	t.add(rowCells{Key: "tests", Name: "Tests"}, []figureView{figure})
	return t
}

func (b statisticsBuilder) changes(current, previous stats.ChangeMix) (tableView, []barPart) {
	t := tableView{Key: "changes", Name: "Changed lines", Head: []string{"Share of lines"}}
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
		t.add(rowCells{Key: group.key, Name: group.name, Swatch: group.key}, []figureView{unit(shareText).figure(group.now, group.before, tasksSample)})
		shares = append(shares, namedShare{group.key, group.now.Value})
	}
	return t, stackedBar(shares)
}

func (b statisticsBuilder) tasks(key, name string, tasks []stats.Task) tableView {
	t := tableView{Key: key, Name: name, Head: []string{"Reported cost", "Delivery time"}}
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
		row := rowCells{Key: key + "-" + strconv.Itoa(i+1), Name: firstText(title, "Untitled task"), Sub: task.Repository, Links: taskLinks(key, task)}
		t.add(row, cost, seconds)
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
