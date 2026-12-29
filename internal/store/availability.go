package store

import (
	"reflect"
	"slices"
	"sort"
	"strings"
	"time"

	"dumb-factory/internal/runner"
)

const (
	ProviderAvailable = "available"
	ProviderPaused    = "paused"
	ProviderProbing   = "probing"
	ProviderUnknown   = "unknown"
)

const (
	PauseReasonQuota          = "quota"
	PauseReasonRateLimit      = "rate_limit"
	PauseReasonAuthentication = "authentication"
	PauseReasonUnknown        = "unknown"
)

type ProviderAvailability struct {
	Provider    string     `json:"provider"`
	Groups      []string   `json:"groups,omitempty"`
	Status      string     `json:"status"`
	Reason      string     `json:"reason,omitempty"`
	ReasonCode  string     `json:"reason_code,omitempty"`
	ObservedAt  *time.Time `json:"observed_at,omitempty"`
	NextAttempt *time.Time `json:"next_attempt,omitempty"`
	ResetAt     *time.Time `json:"reset_at,omitempty"`
	Slots       []int      `json:"slots"`
	Cycles      []string   `json:"cycles"`
}

func PauseReasonCode(reason string) string {
	switch strings.ToLower(strings.TrimSpace(reason)) {
	case runner.QuotaReasonUsageLimit, "quota", "quota_exceeded", "insufficient_quota":
		return PauseReasonQuota
	case "rate_limit", "rate_limited", "too_many_requests":
		return PauseReasonRateLimit
	case "authentication", "auth", "unauthorized", "forbidden":
		return PauseReasonAuthentication
	default:
		return PauseReasonUnknown
	}
}

func confirmsAvailability(s Step) bool {
	if s.Provider == "" || s.FinishedAt == nil || s.WorkerID == WorkerHost {
		return false
	}
	switch s.Status {
	case "", StepStatusError, StepStatusQuota, StepStatusCanceled, StepStatusRunning, StepStatusInterrupted:
		return false
	}
	return true
}

func recordConfirmations(confirmed map[string]time.Time, r *RunSummary, since time.Time) {
	for _, s := range r.Steps {
		if !confirmsAvailability(s) || s.FinishedAt.Before(since) {
			continue
		}
		if at, ok := confirmed[s.Provider]; !ok || s.FinishedAt.After(at) {
			confirmed[s.Provider] = s.FinishedAt.UTC()
		}
	}
}

type providerTransitions map[string]ProviderEvent

func (latest providerTransitions) record(e ProviderEvent, receivedAt time.Time) {
	prev, ok := latest[e.Provider]
	if !ok || prev.Time.After(receivedAt) || !e.Time.Before(prev.Time) {
		latest[e.Provider] = e
	}
}

func buildAvailability(configured []string, latest providerTransitions, confirmed map[string]time.Time, active []RunSummary) []ProviderAvailability {
	byProvider := map[string]*ProviderAvailability{}
	entry := func(p string) *ProviderAvailability {
		a := byProvider[p]
		if a == nil {
			a = &ProviderAvailability{Provider: p, Status: ProviderUnknown, Slots: []int{}, Cycles: []string{}}
			byProvider[p] = a
		}
		return a
	}
	for _, p := range configured {
		if p = strings.TrimSpace(p); p != "" {
			entry(p)
		}
	}
	for p, e := range latest {
		switch e.Kind {
		case runner.PauseEventRecovered:
			a := entry(p)
			a.Status, a.ObservedAt = ProviderAvailable, utcPtr(&e.Time)
		case runner.PauseEventPaused, runner.PauseEventExtended, runner.PauseEventProbe:
			a := entry(p)
			a.Status = ProviderPaused
			if e.Kind == runner.PauseEventProbe {
				a.Status = ProviderProbing
			}
			a.Reason, a.ReasonCode = e.Reason, PauseReasonCode(e.Reason)
			a.ObservedAt, a.NextAttempt, a.ResetAt = utcPtr(&e.Time), utcPtr(e.NextAttempt), utcPtr(e.ResetAt)
			a.Slots, a.Cycles = PausedWork(active, e.Slots, e.Runs)
		}
	}
	for p, at := range confirmed {
		a := entry(p)
		switch {
		case a.Status == ProviderUnknown:
			a.Status, a.ObservedAt = ProviderAvailable, utcPtr(&at)
		case a.Status == ProviderAvailable && at.After(*a.ObservedAt):
			a.ObservedAt = utcPtr(&at)
		}
	}
	out := make([]ProviderAvailability, 0, len(byProvider))
	for _, a := range byProvider {
		out = append(out, *a)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Provider < out[j].Provider })
	return out
}

func PausedWork(active []RunSummary, observedSlots []int, observedRuns []string) ([]int, []string) {
	slots, cycles := []int{}, []string{}
	for i := range active {
		r := &active[i]
		slot := r.CurrentSlot()
		if r.Status != StatusRunning || slot <= 0 {
			continue
		}
		affected := slices.Contains(observedRuns, r.RunID)
		if len(observedRuns) == 0 {
			affected = slices.Contains(observedSlots, slot)
		}
		if !affected {
			continue
		}
		if !slices.Contains(slots, slot) {
			slots = append(slots, slot)
		}
		if r.CycleID != "" && !slices.Contains(cycles, r.CycleID) {
			cycles = append(cycles, r.CycleID)
		}
	}
	slices.Sort(slots)
	slices.Sort(cycles)
	return slots, cycles
}

func sameReleaseOutcomes(a, b *ReleaseOutcomes) bool {
	if a == nil || b == nil {
		return a == b
	}
	x, y := withoutPollTimes(*a), withoutPollTimes(*b)
	return reflect.DeepEqual(x, y)
}

func withoutPollTimes(o ReleaseOutcomes) ReleaseOutcomes {
	o.ObservedAt = time.Time{}
	for _, c := range []*SourceCoverage{&o.Coverage.Releases, &o.Coverage.Attempts, &o.Coverage.Milestones, &o.Coverage.PullRequests, &o.Coverage.Escalations} {
		c.CheckedAt, c.CompleteAt = nil, nil
	}
	return o
}

func cloneAvailability(in []ProviderAvailability) []ProviderAvailability {
	out := make([]ProviderAvailability, len(in))
	for i, a := range in {
		a.ObservedAt, a.NextAttempt, a.ResetAt = utcPtr(a.ObservedAt), utcPtr(a.NextAttempt), utcPtr(a.ResetAt)
		a.Groups = slices.Clone(a.Groups)
		a.Slots = append([]int{}, a.Slots...)
		a.Cycles = append([]string{}, a.Cycles...)
		out[i] = a
	}
	return out
}
