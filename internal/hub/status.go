package hub

import (
	"time"

	"dumb-factory/internal/fleet"
	"dumb-factory/internal/store"
)

type overviewStatus struct {
	InstanceID     string                 `json:"instance_id"`
	Version        uint64                 `json:"version"`
	GeneratedAt    time.Time              `json:"generated_at"`
	Day            string                 `json:"day"`
	Summary        summaryStatus          `json:"summary"`
	Repositories   []repositoryStatus     `json:"repositories"`
	ProviderLimits []store.ProviderLimits `json:"provider_limits"`
}

type summaryStatus struct {
	Repositories   int        `json:"repositories"`
	Active         int        `json:"active"`
	BusySlots      int        `json:"busy_slots"`
	Capacity       int        `json:"capacity"`
	OutsideSlots   int        `json:"outside_slots"`
	NeedsAttention int        `json:"needs_attention"`
	Cost           costStatus `json:"cost"`
}

type costStatus struct {
	USD                    store.Metric[float64] `json:"usd"`
	MeasuredRepositories   int                   `json:"measured_repositories"`
	UnmeasuredRepositories int                   `json:"unmeasured_repositories"`
}

type repositoryStatus struct {
	Repository     string                 `json:"repository"`
	Folder         string                 `json:"folder,omitempty"`
	State          fleet.State            `json:"state"`
	HeartbeatAt    *time.Time             `json:"heartbeat_at,omitempty"`
	StartedAt      *time.Time             `json:"started_at,omitempty"`
	StoppingSince  *time.Time             `json:"stopping_since,omitempty"`
	Slots          slotCounts             `json:"slots"`
	OutsideSlots   []outsideStatus        `json:"outside_slots"`
	WaitingPRs     int                    `json:"waiting_prs"`
	OwnerPRs       int                    `json:"owner_prs"`
	Pauses         []pauseStatus          `json:"pauses"`
	Today          *store.DaySummary      `json:"today,omitempty"`
	AllTimeCostUSD *store.Metric[float64] `json:"all_time_cost_usd,omitempty"`
	NeedsAttention bool                   `json:"needs_attention"`
}

type slotCounts struct {
	Working int `json:"working"`
	Waiting int `json:"waiting"`
	Free    int `json:"free"`
}

type outsideStatus struct {
	Kind         string `json:"kind"`
	WaitingMerge bool   `json:"waiting_merge"`
}

type pauseStatus struct {
	Provider    string     `json:"provider"`
	Groups      []string   `json:"groups,omitempty"`
	NextAttempt *time.Time `json:"next_attempt,omitempty"`
}

func newStatus(snap *fleet.Snapshot, instanceID string, version uint64) overviewStatus {
	sum := snap.Summary
	st := overviewStatus{
		InstanceID: instanceID, Version: version, GeneratedAt: snap.GeneratedAt, Day: snap.Day,
		Summary: summaryStatus{
			Repositories: sum.Repositories, Active: sum.Active, BusySlots: sum.BusySlots,
			Capacity: sum.Capacity, OutsideSlots: len(sum.Outside), NeedsAttention: sum.NeedsAttention,
			Cost: costStatus{USD: sum.Cost.Steps, MeasuredRepositories: sum.Cost.MeasuredRepositories, UnmeasuredRepositories: sum.Cost.UnmeasuredRepositories},
		},
		Repositories:   make([]repositoryStatus, 0, len(snap.Repositories)),
		ProviderLimits: append([]store.ProviderLimits{}, snap.Limits...),
	}
	for _, repo := range snap.Repositories {
		st.Repositories = append(st.Repositories, newRepositoryStatus(repo))
	}
	return st
}

func newRepositoryStatus(repo fleet.Repository) repositoryStatus {
	st := repositoryStatus{
		Repository: repo.Name, Folder: repo.Folder, State: repo.State,
		Slots:      slotCounts{Working: repo.Slots.Working, Waiting: repo.Slots.Waiting, Free: repo.Slots.Free},
		WaitingPRs: repo.WaitingPRs, OwnerPRs: repo.OwnerPRs, Pauses: make([]pauseStatus, 0, len(repo.Pauses)),
		Today: repo.Today, AllTimeCostUSD: repo.AllTimeCostUSD,
		NeedsAttention: repo.NeedsAttention, StartedAt: repo.StartedAt, StoppingSince: repo.StoppingSince,
	}
	st.OutsideSlots = make([]outsideStatus, 0, len(repo.Outside))
	for _, work := range repo.Outside {
		st.OutsideSlots = append(st.OutsideSlots, outsideStatus(work))
	}
	if !repo.HeartbeatAt.IsZero() {
		st.HeartbeatAt = &repo.HeartbeatAt
	}
	for _, pause := range repo.Pauses {
		st.Pauses = append(st.Pauses, pauseStatus(pause))
	}
	return st
}
