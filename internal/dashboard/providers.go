package dashboard

import (
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"dumb-factory/internal/panel"
	"dumb-factory/internal/store"
)

const providerRecovered = "recovered"

type ProviderPause struct {
	Provider    string
	Groups      []string
	Paused      bool
	Probing     bool
	Reason      string
	ObservedAt  time.Time
	NextAttempt time.Time
	ResetAt     time.Time
	Slots       []int
	Runs        []string
}

type providerEntry struct {
	Provider    string
	Groups      []string
	Status      string
	Reason      string
	ReasonCode  string
	ObservedAt  time.Time
	NextAttempt time.Time
	ResetAt     time.Time
	Slots       []int
	Cycles      []string

	WaitingSlots []int
}

func (e providerEntry) waiting() bool {
	return e.Status == store.ProviderPaused || e.Status == store.ProviderProbing
}

func providerEntries(in Input) []providerEntry {
	var active []store.RunSummary
	var availability []store.ProviderAvailability
	if in.Snapshot != nil {
		active, availability = in.Snapshot.Active, in.Snapshot.Availability
	}
	var out []providerEntry
	live := map[string]bool{}
	for _, p := range in.Providers {
		live[p.Provider] = true
		e := providerEntry{
			Provider:   p.Provider,
			Groups:     slices.Clone(p.Groups),
			Status:     store.ProviderPaused,
			Reason:     p.Reason,
			ObservedAt: p.ObservedAt,
			ResetAt:    p.ResetAt,
			Slots:      append([]int{}, p.Slots...),
			Cycles:     []string{},
		}
		switch {
		case !p.Paused:
			e.Status = providerRecovered
		case p.Probing:
			e.Status = store.ProviderProbing
		}
		if e.waiting() {
			e.ReasonCode = store.PauseReasonCode(p.Reason)
			e.NextAttempt = p.NextAttempt
			e.WaitingSlots, e.Cycles = store.PausedWork(active, p.Slots, p.Runs)
		}
		out = append(out, e)
	}
	for _, a := range availability {
		if live[a.Provider] {
			continue
		}
		out = append(out, providerEntry{
			Provider:    a.Provider,
			Groups:      slices.Clone(a.Groups),
			Status:      a.Status,
			Reason:      a.Reason,
			ReasonCode:  a.ReasonCode,
			ObservedAt:  deref(a.ObservedAt),
			NextAttempt: deref(a.NextAttempt),
			ResetAt:     deref(a.ResetAt),
			Slots:       append([]int{}, a.Slots...),
			Cycles:      append([]string{}, a.Cycles...),

			WaitingSlots: slices.Clone(a.Slots),
		})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Provider < out[j].Provider })
	return out
}

func deref(t *time.Time) time.Time {
	if t == nil {
		return time.Time{}
	}
	return *t
}

func lastDataChange(in Input) time.Time {
	var latest time.Time
	if in.Snapshot != nil {
		latest = in.Snapshot.UpdatedAt
	}
	for _, p := range in.Providers {
		if p.ObservedAt.After(latest) {
			latest = p.ObservedAt
		}
	}
	return latest
}

func newProviderStatus(e providerEntry) ProviderStatus {
	ps := ProviderStatus{
		Provider:    e.Provider,
		Groups:      slices.Clone(e.Groups),
		Status:      e.Status,
		Reason:      e.Reason,
		ReasonCode:  e.ReasonCode,
		ObservedAt:  timePtr(e.ObservedAt),
		NextAttempt: timePtr(e.NextAttempt),
		ResetAt:     timePtr(e.ResetAt),
		Slots:       append([]int{}, e.Slots...),
		Cycles:      append([]string{}, e.Cycles...),
	}
	if !e.waiting() {
		ps.NextAttempt = nil
	}
	return ps
}

var providerGlyphs = map[string]string{
	store.ProviderAvailable: "✓",
	providerRecovered:       "✓",
	store.ProviderPaused:    "‖",
	store.ProviderProbing:   "↻",
	store.ProviderUnknown:   "?",
}

var pauseReasonLabels = map[string]string{
	store.PauseReasonQuota:          "Quota exhausted",
	store.PauseReasonRateLimit:      "Rate limited",
	store.PauseReasonAuthentication: "Authentication required",
}

type pauseView struct {
	Provider    string
	Status      string
	Glyph       string
	Reason      string
	ReasonCode  string
	ReasonLabel string
	Observed    panel.Time
	NextAttempt panel.Time
	ResetAt     panel.Time
	Slots       string
	Cycles      string
}

func newPause(e providerEntry) pauseView {
	slots := slices.Clone(e.Slots)
	slices.Sort(slots)
	slots = slices.Compact(slots)
	parts := make([]string, 0, len(slots))
	for _, s := range slots {
		parts = append(parts, strconv.Itoa(s))
	}
	glyph, ok := providerGlyphs[e.Status]
	if !ok {
		glyph = providerGlyphs[store.ProviderUnknown]
	}
	label, ok := pauseReasonLabels[e.ReasonCode]
	if !ok {
		label = "Cause unknown"
	}
	return pauseView{
		Provider:    e.Provider,
		Status:      e.Status,
		Glyph:       glyph,
		Reason:      e.Reason,
		ReasonCode:  e.ReasonCode,
		ReasonLabel: label,
		Observed:    panel.NewTime(e.ObservedAt),
		NextAttempt: panel.NewTime(e.NextAttempt),
		ResetAt:     panel.NewTime(e.ResetAt),
		Slots:       strings.Join(parts, ", "),
		Cycles:      strings.Join(e.Cycles, ", "),
	}
}

func copyProviders(p []ProviderPause) []ProviderPause {
	cp := make([]ProviderPause, len(p))
	for i := range p {
		cp[i] = p[i]
		cp[i].Groups = slices.Clone(p[i].Groups)
		cp[i].Slots = append([]int(nil), p[i].Slots...)
		cp[i].Runs = append([]string(nil), p[i].Runs...)
	}
	return cp
}
