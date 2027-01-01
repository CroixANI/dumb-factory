package hub

import (
	"embed"
	"fmt"
	"html/template"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"dumb-factory/internal/fleet"
	"dumb-factory/internal/panel"
	"dumb-factory/internal/store"
)

const (
	maxSquares     = 16
	maxLabelLength = 64
)

//go:embed overview.html hub.css hub.js statistics.html statistics.css
var pageFiles embed.FS

var pageTemplates = sync.OnceValue(func() *template.Template {
	return template.Must(panel.Templates().ParseFS(pageFiles, "*.html", "*.css", "*.js"))
})

var assetFingerprint = panel.AssetFingerprint(panel.Files, pageFiles)

type page struct {
	Favicon       template.URL
	InstanceID    string
	Version       uint64
	RefreshMS     int64
	Assets        string
	SignalSeconds int
	Totals        []totalView
	Filters       []filterView
	Rows          []rowView
}

type totalView struct {
	Key   string
	Label string
	Value string
	State string
	Sub   string
	Extra string
}

type filterView struct {
	Key   string
	Label string
}

type rowView struct {
	Name        string
	Folder      string
	Path        string
	Filters     []string
	State       stateView
	Slots       slotsView
	Runs        *runsView
	CostToday   costView
	CostAllTime costView
	Owner       string
	Pauses      []pauseView
	Limits      []limitAlertView
}

type runsView struct {
	Text      string
	Any       bool
	Succeeded int
}

type stateView struct {
	Word       string
	Glyph      string
	Class      string
	Note       string
	Title      string
	Since      panel.Clock
	ReportedAt panel.Clock
}

type slotsView struct {
	Squares     []fleet.SlotStatus
	Hidden      int
	Counts      string
	Outside     string
	LastKnown   bool
	ReleasedPRs int
}

type costView struct {
	Text  string
	State string
	Note  string
}

type limitAlertView struct {
	Name    string
	Percent string
	LimitAt panel.Clock
}

type pauseView struct {
	Name        string
	NextAttempt panel.Clock
}

func newPage(snap *fleet.Snapshot, home string) page {
	labels := panel.NewGroupLabels(withShortLabels(snap.Limits))
	p := page{
		Favicon:       panel.FaviconURL,
		SignalSeconds: int(fleet.SignalTimeout.Seconds()),
		Totals:        newTotals(snap.Summary),
		Filters:       overviewFilters,
	}
	for _, repo := range snap.Repositories {
		p.Rows = append(p.Rows, newRow(repo, labels, home, snap.GeneratedAt))
	}
	return p
}

func withShortLabels(limits []store.ProviderLimits) []store.ProviderLimits {
	short := slices.Clone(limits)
	for i := range short {
		short[i].Label = shorten(short[i].Label, maxLabelLength)
	}
	return short
}

func shorten(text string, limit int) string {
	if runes := []rune(text); len(runes) > limit {
		return string(runes[:limit]) + "…"
	}
	return text
}

func newTotals(sum fleet.Summary) []totalView {
	cost := newTotalCost(sum.Cost)
	return []totalView{
		{Key: "factories", Label: "Factories", Value: fmt.Sprintf("%d / %d", sum.Active, sum.Repositories), Sub: "active / all"},
		{Key: "slots", Label: "Slots busy", Value: fmt.Sprintf("%d / %d", sum.BusySlots, sum.Capacity), Sub: fmt.Sprintf("%d working · %d waiting", sum.WorkingSlots, sum.WaitingSlots), Extra: outsideText(sum.Outside)},
		{Key: "attention", Label: "Need attention", Value: strconv.Itoa(sum.NeedsAttention), State: attentionState(sum.NeedsAttention), Sub: plural(sum.NeedsAttention, "repository", "repositories")},
		{Key: "cost", Label: "Cost today", Value: cost.Text, State: cost.State, Sub: cost.Note},
	}
}

func attentionState(count int) string {
	if count > 0 {
		return "attention"
	}
	return ""
}

func newTotalCost(cost fleet.CostSummary) costView {
	repositories := cost.MeasuredRepositories + cost.UnmeasuredRepositories
	if repositories == 0 {
		return costView{Text: "no data", State: "nodata", Note: "no steps today"}
	}
	v := costView{Text: "unknown", State: "unknown", Note: fmt.Sprintf("%d of %s measured", cost.MeasuredRepositories, count(repositories, "repo", "repos"))}
	if cost.Steps.Known() {
		v.Text, v.State = panel.CompactCost(*cost.Steps.Total), "complete"
	}
	if cost.Steps.Partial() {
		v.State = "partial"
		v.Note += " · " + stepCoverage(cost.Steps)
	}
	return v
}

func newCost(cost *store.Metric[float64]) costView {
	switch {
	case cost == nil:
		return costView{Text: "unknown", State: "unknown"}
	case cost.Known():
		v := costView{Text: panel.CompactCost(*cost.Total), State: "complete"}
		if cost.Partial() {
			v.State, v.Note = "partial", stepCoverage(*cost)
		}
		return v
	case cost.Eligible == 0:
		return costView{Text: "no data", State: "nodata"}
	default:
		return costView{Text: "unknown", State: "unknown", Note: stepCoverage(*cost)}
	}
}

func stepCoverage(cost store.Metric[float64]) string {
	return fmt.Sprintf("%d of %s", cost.Measured, count(cost.Eligible, "step", "steps"))
}

func newRow(repo fleet.Repository, labels panel.GroupLabels, home string, at time.Time) rowView {
	row := rowView{
		Name:        repo.Name,
		Folder:      panel.ShortenHome(repo.Folder, home),
		Path:        repo.Folder,
		Filters:     rowFilters(repo),
		State:       newState(repo, at),
		Slots:       newSlots(repo),
		CostAllTime: newCost(repo.AllTimeCostUSD),
	}
	if repo.Today == nil {
		row.CostToday = newCost(nil)
	} else {
		row.CostToday = newCost(&repo.Today.CostUSD)
		row.Runs = &runsView{Text: "no runs"}
		if runs := repo.Today.Runs; runs.Total > 0 {
			row.Runs = &runsView{Text: count(runs.Total, "run", "runs"), Any: true, Succeeded: runs.Succeeded}
		}
	}
	if repo.OwnerPRs > 0 {
		row.Owner = count(repo.OwnerPRs, "PR needs you", "PRs need you")
	}
	for _, pause := range repo.Pauses {
		v := pauseView{Name: labels.Name(pause.Provider, pause.Groups)}
		if pause.NextAttempt != nil {
			v.NextAttempt = panel.NewClock(*pause.NextAttempt, at)
		}
		row.Pauses = append(row.Pauses, v)
	}
	for _, alert := range repo.LimitAlerts {
		v := limitAlertView{Name: labels.Name(alert.Provider, groupNames(alert.Group)) + " " + panel.LimitLabel(alert.Window), Percent: panel.UsedPercent(alert.UsedPercent)}
		if alert.LimitAt != nil {
			v.LimitAt = panel.NewClock(*alert.LimitAt, at)
		}
		row.Limits = append(row.Limits, v)
	}
	return row
}

func groupNames(group string) []string {
	if group == "" {
		return nil
	}
	return []string{group}
}

func newState(repo fleet.Repository, at time.Time) stateView {
	v := stateView{Word: string(repo.State)}
	switch repo.State {
	case fleet.StateActive:
		v.Glyph, v.Class = "●", "live"
		if repo.StartedAt != nil && !repo.StartedAt.After(at) {
			v.Note = "up " + elapsed(at.Sub(*repo.StartedAt))
		}
	case fleet.StateStopping:
		v.Glyph, v.Class = "◐", "stopping"
		if repo.StoppingSince != nil {
			v.Since = panel.NewClock(*repo.StoppingSince, at)
		}
	case fleet.StateStopped:
		v.Glyph, v.Class = "○", "offline"
		if !repo.HeartbeatAt.IsZero() {
			v.Note, v.Title = "stopped "+shortAge(repo.HeartbeatAt, at), panel.NewTime(repo.HeartbeatAt).Text
		}
	case fleet.StateNoSignal:
		v.Glyph, v.Class = "⚠", "lost"
		v.ReportedAt = panel.NewClock(repo.HeartbeatAt, at)
		switch {
		case repo.HeartbeatAt.IsZero():
		case repo.HeartbeatAt.After(at):
			v.Note = "last report in the future"
		default:
			v.Note = "no report for " + elapsed(at.Sub(repo.HeartbeatAt))
		}
	default:
		v.Glyph, v.Class, v.Note = "?", "unknown", "state file not readable"
	}
	return v
}

func shortAge(then, at time.Time) string {
	switch since := at.Sub(then); {
	case since < 0:
		return "in the future"
	case since < time.Hour:
		return strconv.Itoa(int(since.Minutes())) + "m ago"
	case since < 24*time.Hour:
		return strconv.Itoa(int(since.Hours())) + "h ago"
	case then.UTC().Year() != at.UTC().Year():
		return then.UTC().Format("Jan 2, 2006")
	default:
		return then.UTC().Format("Jan 2")
	}
}

func elapsed(d time.Duration) string {
	minutes := int(d.Minutes())
	switch {
	case minutes < 60:
		return fmt.Sprintf("%dm", minutes)
	case minutes < 24*60:
		return fmt.Sprintf("%dh %dm", minutes/60, minutes%60)
	default:
		return fmt.Sprintf("%dd %dh", minutes/(24*60), minutes/60%24)
	}
}

func newSlots(repo fleet.Repository) slotsView {
	slots := repo.Slots
	v := slotsView{ReleasedPRs: repo.WaitingPRs, Outside: outsideText(repo.Outside), LastKnown: !repo.State.Live()}
	if slots.Capacity() == 0 {
		return v
	}
	v.Counts = slotCountsText(repo)
	order := []fleet.SlotStatus{fleet.SlotWorking, fleet.SlotWaiting, fleet.SlotFree}
	v.Squares = slices.Clone(slots.Statuses)
	slices.SortStableFunc(v.Squares, func(a, b fleet.SlotStatus) int {
		return slices.Index(order, a) - slices.Index(order, b)
	})
	if len(v.Squares) > maxSquares {
		v.Hidden = len(v.Squares) - maxSquares + 1
		v.Squares = v.Squares[:maxSquares-1]
	}
	return v
}

func slotCountsText(repo fleet.Repository) string {
	slots := repo.Slots
	switch {
	case repo.State.Live():
		return fmt.Sprintf("%d working · %d waiting · %d free", slots.Working, slots.Waiting, slots.Free)
	case repo.State == fleet.StateStopped && slots.Busy() == 0:
		return count(slots.Capacity(), "slot", "slots") + ", idle"
	case slots.Waiting > 0:
		return fmt.Sprintf("last known: %d working, %d waiting of %d", slots.Working, slots.Waiting, slots.Capacity())
	default:
		return fmt.Sprintf("last known: %d working of %d", slots.Working, slots.Capacity())
	}
}

func outsideText(work []fleet.OutsideWork) string {
	if len(work) == 0 {
		return ""
	}
	var kinds []string
	for _, w := range work {
		kind := panel.NewOutsideWork(w.Kind).Noun
		if w.WaitingMerge {
			kind += " waiting for merge"
		}
		if !slices.Contains(kinds, kind) {
			kinds = append(kinds, kind)
		}
	}
	return fmt.Sprintf("+ %d outside slots: %s", len(work), strings.Join(kinds, ", "))
}

func rowFilters(repo fleet.Repository) []string {
	filters := []string{"all"}
	switch {
	case repo.State.Live():
		filters = append(filters, "active")
	case repo.State == fleet.StateStopped:
		filters = append(filters, "stopped")
	}
	if repo.NeedsAttention {
		filters = append(filters, "attention")
	}
	return filters
}

var overviewFilters = []filterView{
	{Key: "all", Label: "All"},
	{Key: "active", Label: "Active"},
	{Key: "attention", Label: "Needs attention"},
	{Key: "stopped", Label: "Stopped"},
}

func count(n int, one, many string) string {
	return strconv.Itoa(n) + " " + plural(n, one, many)
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}
