package panel

import (
	"math"
	"slices"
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

type LimitWindow struct {
	Label     string
	Name      string
	Percent   string
	NoData    bool
	Reported  bool
	Ended     bool
	OutOfDate bool
	Full      bool
	Ahead     bool
	ResetsAt  Clock
	LimitAt   Clock
}

type LimitBar struct {
	Label string
	Value string
	Text  string
	Fill  string
	Tick  string
}

type GroupLabels map[string]map[string]string

func NewGroupLabels(limits []store.ProviderLimits) GroupLabels {
	labels := GroupLabels{}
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

func (g GroupLabels) Name(provider string, groups []string) string {
	names := make([]string, 0, len(groups))
	for _, group := range groups {
		label := g[provider][group]
		if label == "" {
			label = group
		}
		names = append(names, label)
	}
	return strings.TrimSpace(provider + " " + strings.Join(names, ", "))
}

type LimitReading struct {
	Provider   string
	Group      string
	Name       string
	Alert      bool
	NoData     bool
	Reported   bool
	Stale      bool
	Windows    []LimitWindow
	Bar        LimitBar
	ObservedAt Clock
	Short      *LimitWindow
	ShortEnded []LimitWindow
}

func NewLimitReading(l store.ProviderLimits, at time.Time) LimitReading {
	r := LimitReading{Provider: l.Provider, Group: l.Group, Name: l.Provider, NoData: true, Stale: staleReading(l, at)}
	switch {
	case l.Group != "" && l.Label != "":
		r.Name += limitRowSeparator + l.Label
	case l.Group != "":
		r.Name += limitRowSeparator + l.Group
	}
	for i, kind := range shownLimitKinds(l.Windows) {
		window, pace := findWindow(l.Windows, kind.kind), store.LimitPace{}
		if window.UsedPercent != nil && !r.Stale {
			pace = window.Pace(l.ObservedAt, at)
		}
		v := newLimitWindow(window, pace, at)
		v.Label, v.Name = kind.label, kind.name
		v.Full = v.Full && !r.Stale
		if i == 0 {
			r.Bar = newLimitBar(r.Name, v, window, pace, r.Stale)
		}
		r.NoData = r.NoData && v.NoData
		r.Reported = r.Reported || v.Reported
		r.Alert = r.Alert || v.Full || v.Ahead
		r.Windows = append(r.Windows, v)
	}
	if r.Reported {
		r.ObservedAt = NewClock(l.ObservedAt, at)
	}
	r.Short = shortWindow(r.Windows)
	r.ShortEnded = EndedBeside(r.Windows, r.Short)
	return r
}

func shortWindow(windows []LimitWindow) *LimitWindow {
	for _, matches := range []func(LimitWindow) bool{
		func(w LimitWindow) bool { return w.Ahead },
		func(w LimitWindow) bool { return w.ResetsAt.ISO != "" },
		func(w LimitWindow) bool { return w.Reported },
	} {
		if i := slices.IndexFunc(windows, matches); i >= 0 {
			return &windows[i]
		}
	}
	return nil
}

func EndedBeside(windows []LimitWindow, shown *LimitWindow) []LimitWindow {
	var ended []LimitWindow
	for _, w := range windows {
		if w.Ended && (shown == nil || w.Label != shown.Label) {
			ended = append(ended, w)
		}
	}
	return ended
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

func newLimitWindow(w store.LimitWindow, pace store.LimitPace, at time.Time) LimitWindow {
	v := LimitWindow{Percent: UsedPercent(0), NoData: w.UsedPercent == nil, Reported: w.UsedPercent != nil || w.ResetsAt != nil}
	if w.ResetsAt != nil {
		v.ResetsAt = NewClock(*w.ResetsAt, at)
		v.Ended = !at.Before(*w.ResetsAt)
		v.OutOfDate = v.Ended && !v.NoData
	}
	if v.NoData {
		return v
	}
	v.Percent = UsedPercent(*w.UsedPercent)
	v.Full = !v.OutOfDate && *w.UsedPercent >= 100
	if pace.AheadOfPace && pace.LimitAt != nil {
		v.Ahead, v.LimitAt = true, NewClock(*pace.LimitAt, at)
	}
	return v
}

func LimitLabel(kind string) string {
	for _, window := range limitWindows {
		if window.kind == kind {
			return window.label
		}
	}
	return kind
}

func newLimitBar(name string, v LimitWindow, w store.LimitWindow, pace store.LimitPace, stale bool) LimitBar {
	bar := LimitBar{Label: name + " " + v.Name + " window", Value: "0", Fill: "0%"}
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
		bar.Text += ", " + UsedPercent(*pace.ElapsedPercent) + " of the window elapsed"
	}
	return bar
}

func UsedPercent(percent float64) string {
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
