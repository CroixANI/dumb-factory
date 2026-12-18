package store

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

const (
	// StateFileName is the factory heartbeat file in the repository
	// telemetry directory.
	StateFileName = "state.json"
	// StateSchemaVersion is the state.json format written by this build.
	StateSchemaVersion = 1
	// DefaultHeartbeatInterval is how often the writer refreshes state.json
	// while the factory runs.
	DefaultHeartbeatInterval = 10 * time.Second
)

// ProcessStatus is the lifecycle status of the factory process recorded in
// state.json.
type ProcessStatus string

// Process statuses published in state.json.
const (
	// ProcessRunning marks a factory that is running and refreshing its
	// heartbeat.
	ProcessRunning ProcessStatus = "running"
	// ProcessStopped marks a factory that shut down in an orderly way.
	ProcessStopped ProcessStatus = "stopped"
)

// SlotState describes the activity of one worker slot. Idle slots carry only
// the slot number.
type SlotState struct {
	Slot          int        `json:"slot"`
	Busy          bool       `json:"busy"`
	RunID         string     `json:"run_id,omitempty"`
	Kind          string     `json:"kind,omitempty"`
	IssueNumber   int        `json:"issue_number,omitempty"`
	ArchiveChange string     `json:"archive_change,omitempty"`
	Provider      string     `json:"provider,omitempty"`
	Stage         Stage      `json:"stage,omitempty"`
	StartedAt     *time.Time `json:"started_at,omitempty"`
	StageSince    *time.Time `json:"stage_since,omitempty"`
}

// FactoryState is the versioned content of state.json: the last observation
// of a factory process published by its telemetry writer.
type FactoryState struct {
	SchemaVersion int           `json:"schema_version"`
	Repository    string        `json:"repository"`
	PID           int           `json:"pid"`
	StartedAt     time.Time     `json:"started_at"`
	HeartbeatAt   time.Time     `json:"heartbeat_at"`
	Status        ProcessStatus `json:"status"`
	Slots         int           `json:"slots"`
	BusySlots     int           `json:"busy_slots"`
	SlotActivity  []SlotState   `json:"slot_activity"`
	DashboardAddr string        `json:"dashboard_addr,omitempty"`
}

// StatePath returns the path of state.json.
func (s *Store) StatePath() string { return filepath.Join(s.dir, StateFileName) }

// WriteState atomically replaces state.json with st, so readers always see a
// complete snapshot.
func (s *Store) WriteState(st FactoryState) error {
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return fmt.Errorf("encode factory state: %w", err)
	}
	return WriteFileAtomic(s.StatePath(), append(data, '\n'))
}

// ReadState reads and decodes state.json. A state without a schema version
// or written by a newer, unsupported schema version is rejected.
func (s *Store) ReadState() (FactoryState, error) {
	data, err := os.ReadFile(s.StatePath())
	if err != nil {
		return FactoryState{}, fmt.Errorf("read factory state: %w", err)
	}
	var st FactoryState
	if err := json.Unmarshal(data, &st); err != nil {
		return FactoryState{}, fmt.Errorf("decode factory state: %w", err)
	}
	if st.SchemaVersion < 1 || st.SchemaVersion > StateSchemaVersion {
		return FactoryState{}, fmt.Errorf("factory state: unsupported schema version %d", st.SchemaVersion)
	}
	return st, nil
}

// buildState derives the factory state from the active runs of a snapshot.
// Every slot in 1..slots is listed; active runs on other slot numbers extend
// the list so no busy run is hidden. On a shared slot the oldest run wins.
func buildState(info FactoryState, active []RunSummary, stageSince map[string]time.Time) FactoryState {
	st := info
	st.SchemaVersion = StateSchemaVersion
	if st.Slots < 0 {
		st.Slots = 0
	}
	bySlot := map[int]SlotState{}
	maxSlot := st.Slots
	for _, r := range active {
		if r.Slot < 0 {
			r.Slot = 0
		}
		if _, taken := bySlot[r.Slot]; taken {
			continue
		}
		ss := SlotState{
			Slot:          r.Slot,
			Busy:          true,
			RunID:         r.RunID,
			Kind:          r.Kind,
			IssueNumber:   r.IssueNumber,
			ArchiveChange: r.ArchiveChange,
			Provider:      lastProvider(r.Steps),
			Stage:         r.Stage,
		}
		if !r.StartedAt.IsZero() {
			started := r.StartedAt.UTC()
			ss.StartedAt = &started
		}
		if t, ok := stageSince[r.RunID]; ok && !t.IsZero() {
			u := t.UTC()
			ss.StageSince = &u
		}
		bySlot[r.Slot] = ss
		if r.Slot > maxSlot {
			maxSlot = r.Slot
		}
	}
	st.SlotActivity = make([]SlotState, 0, maxSlot)
	if s, ok := bySlot[0]; ok {
		// Runs without a slot number are still busy work worth showing.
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
