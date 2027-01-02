package store

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"time"
)

const (
	StateFileName            = "state.json"
	ReportFileName           = "dashboard.html"
	StateSchemaVersion       = 1
	DefaultHeartbeatInterval = 10 * time.Second
)

type ProcessStatus string

const (
	ProcessRunning  ProcessStatus = "running"
	ProcessDraining ProcessStatus = "draining"
	ProcessStopped  ProcessStatus = "stopped"
)

func (s ProcessStatus) Live() bool { return s == ProcessRunning || s == ProcessDraining }

type SlotState struct {
	Slot          int        `json:"slot"`
	Busy          bool       `json:"busy"`
	RunID         string     `json:"run_id,omitempty"`
	CycleID       string     `json:"cycle_id,omitempty"`
	Kind          string     `json:"kind,omitempty"`
	IssueNumber   int        `json:"issue_number,omitempty"`
	ArchiveChange string     `json:"archive_change,omitempty"`
	Provider      string     `json:"provider,omitempty"`
	Stage         Stage      `json:"stage,omitempty"`
	StartedAt     *time.Time `json:"started_at,omitempty"`
	StageSince    *time.Time `json:"stage_since,omitempty"`
	PausedBy      string     `json:"paused_by,omitempty"`
}

type WaitingPR struct {
	RunID        string    `json:"run_id"`
	CycleID      string    `json:"cycle_id,omitempty"`
	IssueNumber  int       `json:"issue_number"`
	PRURL        string    `json:"pr_url"`
	Stage        Stage     `json:"stage"`
	WaitingSince time.Time `json:"waiting_since"`
}

type FactoryState struct {
	SchemaVersion  int                    `json:"schema_version"`
	Repository     string                 `json:"repository"`
	Folder         string                 `json:"folder,omitempty"`
	PID            int                    `json:"pid"`
	StartedAt      time.Time              `json:"started_at"`
	HeartbeatAt    time.Time              `json:"heartbeat_at"`
	UpdatedAt      *time.Time             `json:"updated_at,omitempty"`
	Status         ProcessStatus          `json:"status"`
	DrainingSince  *time.Time             `json:"draining_since,omitempty"`
	Slots          int                    `json:"slots"`
	BusySlots      int                    `json:"busy_slots"`
	SlotActivity   []SlotState            `json:"slot_activity"`
	Waiting        []WaitingPR            `json:"waiting,omitempty"`
	OwnerPRs       *OwnerPRs              `json:"owner_prs,omitempty"`
	Providers      []ProviderAvailability `json:"providers,omitempty"`
	DashboardAddr  string                 `json:"dashboard_addr,omitempty"`
	ToolVersions   []ToolVersion          `json:"tool_versions,omitempty"`
	Today          *DaySummary            `json:"today,omitempty"`
	AllTimeCostUSD *Metric[float64]       `json:"all_time_cost_usd,omitempty"`
}

type ToolVersion struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

type DaySummary struct {
	Day     string          `json:"day"`
	Runs    RunCounts       `json:"runs"`
	CostUSD Metric[float64] `json:"cost_usd"`
}

func summarizeDay(days []DayUsage, at time.Time) *DaySummary {
	summary := &DaySummary{Day: at.UTC().Format(DayLayout)}
	for _, d := range days {
		if d.Day == summary.Day {
			summary.Runs = d.Runs
			summary.CostUSD = d.Usage.CostUSD
			summary.CostUSD.Total = clonePtr(d.Usage.CostUSD.Total)
			break
		}
	}
	return summary
}

func cloneDaySummary(d *DaySummary) *DaySummary {
	if d == nil {
		return nil
	}
	out := *d
	out.CostUSD.Total = clonePtr(d.CostUSD.Total)
	return &out
}

func (s *Store) StatePath() string { return filepath.Join(s.dir, StateFileName) }

func (s *Store) WriteState(st FactoryState) error {
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return fmt.Errorf("encode factory state: %w", err)
	}
	return WriteSharedFileAtomic(s.StatePath(), append(data, '\n'))
}

func (s *Store) ReadState() (FactoryState, error) {
	return readStateFile(s.StatePath())
}

func buildState(info FactoryState, snap *Snapshot, stageSince map[string]time.Time) FactoryState {
	st := info
	st.SchemaVersion = StateSchemaVersion
	if st.Slots < 0 {
		st.Slots = 0
	}
	if !snap.UpdatedAt.IsZero() {
		st.UpdatedAt = utcPtr(&snap.UpdatedAt)
	}
	if len(snap.Availability) > 0 {
		st.Providers = cloneAvailability(snap.Availability)
	}
	st.OwnerPRs = snap.OwnerPRs.Clone()
	pausedBy := pausedSlots(snap.Availability)
	bySlot := map[int]SlotState{}
	maxSlot := st.Slots
	for _, r := range snap.Waiting {
		st.Waiting = append(st.Waiting, WaitingPR{
			RunID: r.RunID, CycleID: r.CycleID, IssueNumber: r.IssueNumber, PRURL: r.PRURL,
			Stage: r.Stage, WaitingSince: r.WaitingSince(),
		})
	}
	for _, r := range snap.Active {
		slot := max(r.CurrentSlot(), 0)
		if _, taken := bySlot[slot]; taken {
			continue
		}
		ss := SlotState{
			Slot:          slot,
			Busy:          true,
			RunID:         r.RunID,
			CycleID:       r.CycleID,
			Kind:          r.Kind,
			IssueNumber:   r.IssueNumber,
			ArchiveChange: r.ArchiveChange,
			Provider:      lastProvider(r.Steps),
			Stage:         r.Stage,
			PausedBy:      pausedBy[slot],
		}
		if !r.StartedAt.IsZero() {
			started := r.StartedAt.UTC()
			ss.StartedAt = &started
		}
		if t, ok := stageSince[r.RunID]; ok && !t.IsZero() {
			u := t.UTC()
			ss.StageSince = &u
		}
		bySlot[slot] = ss
		if slot > maxSlot {
			maxSlot = slot
		}
	}
	st.SlotActivity = make([]SlotState, 0, maxSlot)
	if s, ok := bySlot[0]; ok {
		st.SlotActivity = append(st.SlotActivity, s)
	}
	for i := 1; i <= maxSlot; i++ {
		s, ok := bySlot[i]
		if !ok {
			s = SlotState{Slot: i}
		}
		st.SlotActivity = append(st.SlotActivity, s)
	}
	st.BusySlots = len(bySlot)
	return st
}

func lastProvider(steps []Step) string {
	for i := len(steps) - 1; i >= 0; i-- {
		if steps[i].Provider != "" {
			return steps[i].Provider
		}
	}
	return ""
}
