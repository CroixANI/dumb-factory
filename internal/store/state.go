package store

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"time"
)

const (
	StateFileName            = "state.json"
	StateSchemaVersion       = 1
	DefaultHeartbeatInterval = 10 * time.Second
)

type ProcessStatus string

const (
	ProcessRunning ProcessStatus = "running"
	ProcessStopped ProcessStatus = "stopped"
)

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
	SchemaVersion int                    `json:"schema_version"`
	Repository    string                 `json:"repository"`
	PID           int                    `json:"pid"`
	StartedAt     time.Time              `json:"started_at"`
	HeartbeatAt   time.Time              `json:"heartbeat_at"`
	UpdatedAt     *time.Time             `json:"updated_at,omitempty"`
	Status        ProcessStatus          `json:"status"`
	Slots         int                    `json:"slots"`
	BusySlots     int                    `json:"busy_slots"`
	SlotActivity  []SlotState            `json:"slot_activity"`
	Waiting       []WaitingPR            `json:"waiting,omitempty"`
	Providers     []ProviderAvailability `json:"providers,omitempty"`
	DashboardAddr string                 `json:"dashboard_addr,omitempty"`
}

func (s *Store) StatePath() string { return filepath.Join(s.dir, StateFileName) }

func (s *Store) WriteState(st FactoryState) error {
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return fmt.Errorf("encode factory state: %w", err)
	}
	return WriteFileAtomic(s.StatePath(), append(data, '\n'))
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
	pausedBy := map[int]string{}
	for _, a := range snap.Availability {
		if a.Status != ProviderPaused && a.Status != ProviderProbing {
			continue
		}
		for _, slot := range a.Slots {
			if _, seen := pausedBy[slot]; !seen {
				pausedBy[slot] = a.Provider
			}
		}
	}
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
