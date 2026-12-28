package dashboard

import (
	"slices"
	"sort"
	"time"

	"dumb-factory/internal/panel"
	"dumb-factory/internal/store"
)

type limitRowView struct {
	panel.LimitReading
	Status      pauseView
	Waiting     bool
	StatusAt    panel.Clock
	NextAttempt panel.Clock
	Deadline    string
	Short       *panel.LimitWindow
	ShortEnded  []panel.LimitWindow
}

func newLimitRows(limits []store.ProviderLimits, entries []providerEntry, at time.Time, live bool) []limitRowView {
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
			rows = append(rows, newLimitRow(l, groupEntry(provider, l.Group, entriesOf[provider]), at, live))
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

func newLimitRow(l store.ProviderLimits, e providerEntry, at time.Time, live bool) limitRowView {
	row := limitRowView{
		LimitReading: panel.NewLimitReading(l, at),
		Status:       newPause(e), Waiting: e.waiting(),
		StatusAt:    panel.NewClock(e.ObservedAt, at),
		NextAttempt: panel.NewClock(e.NextAttempt, at),
	}
	if !row.Waiting {
		row.Short = shortWindow(row.Windows)
	}
	row.ShortEnded = endedBeside(row.Windows, row.Short)
	row.Alert = row.Alert || row.Waiting
	if live && row.Waiting {
		row.Deadline = row.Status.NextAttempt.ISO
	}
	return row
}

func shortWindow(windows []panel.LimitWindow) *panel.LimitWindow {
	for _, matches := range []func(panel.LimitWindow) bool{
		func(w panel.LimitWindow) bool { return w.Ahead },
		func(w panel.LimitWindow) bool { return w.ResetsAt.ISO != "" },
		func(w panel.LimitWindow) bool { return w.Reported },
	} {
		if i := slices.IndexFunc(windows, matches); i >= 0 {
			return &windows[i]
		}
	}
	return nil
}

func endedBeside(windows []panel.LimitWindow, shown *panel.LimitWindow) []panel.LimitWindow {
	var ended []panel.LimitWindow
	for _, w := range windows {
		if w.Ended && (shown == nil || w.Label != shown.Label) {
			ended = append(ended, w)
		}
	}
	return ended
}
