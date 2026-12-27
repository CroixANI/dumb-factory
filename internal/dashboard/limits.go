package dashboard

import (
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"dumb-factory/internal/store"
)

const (
	limitRowSeparator = " · "
	staleLimitAge     = 30 * time.Minute
)

type limitKind struct{ kind, label, name string }

var limitWindows = []limitKind{
	{store.LimitWindow5h, "5h", "5-hour"},
	{store.LimitWindowWeekly, "wk", "weekly"},
}

type limitWindowView struct {
	Label     string
	Name      string
	Percent   string
	NoData    bool
	Reported  bool
	Ended     bool
	OutOfDate bool
	Full      bool
	Ahead     bool
	ResetsAt  clockView
	LimitAt   clockView
}

type limitBarView struct {
	Label string
	Value string
	Text  string
	Fill  string
	Tick  string
}

type limitRowView struct {
	Provider   string
	Group      string
	Name       string
	Status     pauseView
	Waiting    bool
	StatusAt   clockView
	Deadline   string
	Alert      bool
	NoData     bool
	Reported   bool
	Stale      bool
	Windows    []limitWindowView
	Bar        limitBarView
	ObservedAt clockView
}

type groupLabels map[string]map[string]string

func newGroupLabels(limits []store.ProviderLimits) groupLabels {
	labels := groupLabels{}
	for _, l := range limits {
		if l.Group == "" || l.Label == "" {
			continue
		}
		if labels[l.Provider] == nil {
			labels[l.Provider] = map[string]string{}
		}
		labels[l.Provider][l.Group] = l.Label
	}
	return labels
}

func (g groupLabels) name(provider, group string) string {
	if label := g[provider][group]; label != "" {
		return label
	}
	return group
}

func (g groupLabels) paused(e providerEntry) string {
	names := make([]string, 0, len(e.Groups))
	for _, group := range e.Groups {
		names = append(names, g.name(e.Provider, group))
	}
	return strings.TrimSpace(e.Provider + " " + strings.Join(names, ", "))
}

func newLimitRows(limits []store.ProviderLimits, entries []providerEntry, labels groupLabels, at time.Time, live bool) []limitRowView {
	byProvider := map[string][]store.ProviderLimits{}
	for _, l := range limits {
		byProvider[l.Provider] = append(byProvider[l.Provider], l)
	}
	entriesOf := map[string][]providerEntry{}
	for _, e := range entries {
		entriesOf[e.Provider] = append(entriesOf[e.Provider], e)
	}
	var rows []limitRowView
	for _, provider := range limitProviders(limits, entries) {
		for _, l := range withPausedGroups(provider, byProvider[provider], entriesOf[provider]) {
			rows = append(rows, newLimitRow(l, groupEntry(provider, l.Group, entriesOf[provider]), labels, at, live))
		}
	}
	return rows
}

func limitProviders(limits []store.ProviderLimits, entries []providerEntry) []string {
	var names []string
	for _, e := range entries {
		names = append(names, e.Provider)
	}
	for _, l := range limits {
		names = append(names, l.Provider)
	}
	sort.Strings(names)
	return slices.Compact(names)
}

func withPausedGroups(provider string, limits []store.ProviderLimits, entries []providerEntry) []store.ProviderLimits {
	rows := slices.Clone(limits)
	hasGroup := func(group string) bool {
		return slices.ContainsFunc(rows, func(l store.ProviderLimits) bool { return l.Group == group })
	}
	wholeProvider := false
	for _, e := range entries {
		wholeProvider = wholeProvider || len(e.Groups) == 0
		for _, group := range e.Groups {
			if !hasGroup(group) {
				rows = append(rows, store.ProviderLimits{Provider: provider, Group: group})
			}
		}
	}
	if len(limits) == 0 && wholeProvider && !hasGroup("") {
		rows = slices.Insert(rows, 0, store.ProviderLimits{Provider: provider})
	}
	return rows
}

func groupEntry(provider, group string, entries []providerEntry) providerEntry {
	best, bestRank := providerEntry{Provider: provider, Status: store.ProviderUnknown}, 0
	for _, e := range entries {
		rank := 0
		switch {
		case slices.Contains(e.Groups, group):
			rank = 2
		case len(e.Groups) == 0:
			rank = 1
		default:
			continue
		}
		if e.waiting() {
			rank += 2
		}
		if rank > bestRank {
			best, bestRank = e, rank
		}
	}
	return best
}

func newLimitRow(l store.ProviderLimits, e providerEntry, labels groupLabels, at time.Time, live bool) limitRowView {
	row := limitRowView{
		Provider: l.Provider, Group: l.Group, Name: l.Provider,
		Status: newPause(e), Waiting: e.waiting(), Alert: e.waiting(), NoData: true,
		StatusAt: newClock(e.ObservedAt, at),
	}
	if l.Group != "" {
		row.Name += limitRowSeparator + labels.name(l.Provider, l.Group)
	}
	if live && row.Waiting {
		row.Deadline = row.Status.NextAttempt.ISO
	}
	row.Stale = staleReading(l, at)
	for i, kind := range shownLimitKinds(l.Windows) {
		window, pace := findWindow(l.Windows, kind.kind), store.LimitPace{}
		if window.UsedPercent != nil && !row.Stale {
			pace = window.Pace(l.ObservedAt, at)
		}
		v := newLimitWindow(window, pace, at)
		v.Label, v.Name = kind.label, kind.name
		v.Full = v.Full && !row.Stale
		if i == 0 {
			row.Bar = newLimitBar(row.Name, v, window, pace, row.Stale)
		}
		row.NoData = row.NoData && v.NoData
		row.Reported = row.Reported || v.Reported
		row.Alert = row.Alert || v.Full || v.Ahead
		row.Windows = append(row.Windows, v)
	}
	if row.Reported {
		row.ObservedAt = newClock(l.ObservedAt, at)
	}
	return row
}

func shownLimitKinds(windows []store.LimitWindow) []limitKind {
	var shown []limitKind
	for _, kind := range limitWindows {
		if slices.ContainsFunc(windows, func(w store.LimitWindow) bool { return w.Kind == kind.kind }) {
			shown = append(shown, kind)
		}
	}
	if len(shown) == 0 {
		return limitWindows
	}
	return shown
}

func staleReading(l store.ProviderLimits, at time.Time) bool {
	if at.Sub(l.ObservedAt) <= staleLimitAge {
		return false
	}
	for _, kind := range limitWindows {
		if findWindow(l.Windows, kind.kind).UsedPercent != nil {
			return true
		}
	}
	return false
}

func findWindow(windows []store.LimitWindow, kind string) store.LimitWindow {
	for _, w := range windows {
		if w.Kind == kind {
			return w
		}
	}
	return store.LimitWindow{Kind: kind}
}

func newLimitWindow(w store.LimitWindow, pace store.LimitPace, at time.Time) limitWindowView {
	v := limitWindowView{Percent: usedPercent(0), NoData: w.UsedPercent == nil, Reported: w.UsedPercent != nil || w.ResetsAt != nil}
	if w.ResetsAt != nil {
		v.ResetsAt = newClock(*w.ResetsAt, at)
		v.Ended = !at.Before(*w.ResetsAt)
		v.OutOfDate = v.Ended && !v.NoData
	}
	if v.NoData {
		return v
	}
	v.Percent = usedPercent(*w.UsedPercent)
	v.Full = !v.OutOfDate && *w.UsedPercent >= 100
	if pace.AheadOfPace && pace.LimitAt != nil {
		v.Ahead, v.LimitAt = true, newClock(*pace.LimitAt, at)
	}
	return v
}

func newLimitBar(name string, v limitWindowView, w store.LimitWindow, pace store.LimitPace, stale bool) limitBarView {
	bar := limitBarView{Label: name + " " + v.Name + " window", Value: "0", Fill: "0%"}
	if v.NoData {
		return bar
	}
	bar.Value = strconv.FormatFloat(*w.UsedPercent, 'f', -1, 64)
	bar.Fill = bar.Value + "%"
	bar.Text = v.Percent + " used"
	switch {
	case v.OutOfDate:
		bar.Text += ", out of date"
	case stale:
		bar.Text += ", stale"
	case pace.ElapsedPercent != nil:
		bar.Tick = strconv.FormatFloat(*pace.ElapsedPercent, 'f', 2, 64) + "%"
		bar.Text += ", " + usedPercent(*pace.ElapsedPercent) + " of the window elapsed"
	}
	return bar
}

func usedPercent(percent float64) string {
	rounded := math.Round(percent)
	switch {
	case percent > 0 && rounded == 0:
		return "<1%"
	case percent < 100 && rounded >= 100:
		return "99%"
	default:
		return strconv.FormatFloat(rounded, 'f', 0, 64) + "%"
	}
}
