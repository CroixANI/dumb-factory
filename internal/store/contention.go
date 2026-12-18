package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"
)

const (
	// RecentHeartbeat is the maximum heartbeat age, inclusive, at which a
	// duplicate launch reports the owner's snapshot as recent.
	RecentHeartbeat = 30 * time.Second

	// maxStateFileSize bounds how much of state.json a duplicate launch reads.
	maxStateFileSize = 1 << 20
	// maxReportedSlots bounds the per-slot lines printed for one snapshot.
	maxReportedSlots = 64
	// maxReportedText bounds every free-text field printed from a snapshot.
	maxReportedText = 120
)

// ContentionStatus classifies the last local observation of the factory that
// owns a repository lock.
type ContentionStatus int

// Contention status classifications.
const (
	// ContentionUnavailable means no usable snapshot describes the owner:
	// state.json is absent, unreadable, malformed, future-dated, stopped or
	// for another repository. Its details must not be shown.
	ContentionUnavailable ContentionStatus = iota
	// ContentionRecent means a running snapshot at most RecentHeartbeat old.
	ContentionRecent
	// ContentionStale means a running snapshot older than RecentHeartbeat.
	ContentionStale
)

// ContentionReport is the read-only status shown when a repository lock is
// already held. It never grants or denies ownership; only the OS lock does.
type ContentionReport struct {
	// Repository is the normalized owner/repo of the launch.
	Repository string
	// Status classifies State.
	Status ContentionStatus
	// Reason explains why the status is unavailable.
	Reason string
	// Age is the heartbeat age at observation time (Recent or Stale only).
	Age time.Duration
	// State is the validated snapshot (Recent or Stale only).
	State FactoryState
}

// ObserveContention reads state.json for owner/repo under stateRoot once,
// without creating, locking or modifying any file, and classifies it against
// now. A heartbeat age in [0, RecentHeartbeat] is recent.
func ObserveContention(stateRoot, owner, repo string, now time.Time) ContentionReport {
	o, oerr := normalizeOwner(owner)
	r, rerr := normalizeRepo(repo)
	rep := ContentionReport{Repository: strings.ToLower(strings.TrimSpace(owner)) + "/" + strings.ToLower(strings.TrimSpace(repo))}
	if oerr != nil || rerr != nil {
		rep.Reason = "invalid repository"
		return rep
	}
	rep.Repository = o + "/" + r
	dir, err := RepoDir(stateRoot, owner, repo)
	if err != nil {
		rep.Reason = "state directory unavailable"
		return rep
	}
	st, err := readStateFile(filepath.Join(dir, StateFileName))
	switch {
	case errors.Is(err, os.ErrNotExist):
		rep.Reason = "no status snapshot"
		return rep
	case err != nil:
		rep.Reason = "status snapshot is unreadable or malformed"
		return rep
	}
	if !strings.EqualFold(strings.TrimSpace(st.Repository), rep.Repository) {
		rep.Reason = "status snapshot belongs to another repository"
		return rep
	}
	if st.Status != ProcessRunning {
		rep.Reason = "status snapshot is not from a running factory"
		return rep
	}
	if st.HeartbeatAt.IsZero() {
		rep.Reason = "status snapshot has no heartbeat"
		return rep
	}
	age := now.Sub(st.HeartbeatAt)
	if age < 0 {
		rep.Reason = "status snapshot is dated in the future"
		return rep
	}
	rep.Age = age
	rep.State = st
	rep.Status = ContentionRecent
	if age > RecentHeartbeat {
		rep.Status = ContentionStale
	}
	return rep
}

// readStateFile decodes at most maxStateFileSize bytes of a state.json
// without touching anything else.
func readStateFile(path string) (FactoryState, error) {
	f, err := os.Open(path) //nolint:gosec // path is built from validated components
	if err != nil {
		return FactoryState{}, fmt.Errorf("open factory state: %w", err)
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, maxStateFileSize+1))
	if err != nil {
		return FactoryState{}, fmt.Errorf("read factory state: %w", err)
	}
	if len(data) > maxStateFileSize {
		return FactoryState{}, errors.New("factory state exceeds size limit")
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

// WriteContentionReport prints a concise, terminal-safe description of rep.
// It shows only known fields, strips control characters and never dumps raw
// snapshot content. Times are relative to the snapshot's own heartbeat, so the
// report reads as the last observation of the owner.
func WriteContentionReport(w io.Writer, rep ContentionReport) error {
	var b strings.Builder
	fmt.Fprintf(&b, "dumb-factory: repository %s is already owned by another local dumb-factory process; exiting.\n", safeText(rep.Repository))
	if rep.Status == ContentionUnavailable {
		fmt.Fprintf(&b, "Status unavailable: %s.\n", safeText(rep.Reason))
		_, err := io.WriteString(w, b.String())
		return err
	}
	st := rep.State
	if rep.Status == ContentionStale {
		fmt.Fprintf(&b, "Warning: the last status is %s old (more than %s); it may be stale. The owner keeps running.\n",
			fmtDuration(rep.Age), fmtDuration(RecentHeartbeat))
	}
	fmt.Fprintf(&b, "Last observation %s ago: pid %d", fmtDuration(rep.Age), st.PID)
	if !st.StartedAt.IsZero() && !st.StartedAt.After(st.HeartbeatAt) {
		fmt.Fprintf(&b, ", uptime %s", fmtDuration(st.HeartbeatAt.Sub(st.StartedAt)))
	}
	fmt.Fprintf(&b, ", slots %d/%d busy\n", st.BusySlots, st.Slots)
	for i, s := range st.SlotActivity {
		if i == maxReportedSlots {
			fmt.Fprintf(&b, "  ... %d more slots\n", len(st.SlotActivity)-i)
			break
		}
		b.WriteString(slotLine(s, st.HeartbeatAt))
	}
	if addr := safeText(st.DashboardAddr); addr != "" {
		fmt.Fprintf(&b, "Dashboard: %s\n", addr)
	}
	_, err := io.WriteString(w, b.String())
	return err
}

// slotLine formats one slot relative to the heartbeat time at.
func slotLine(s SlotState, at time.Time) string {
	if !s.Busy {
		return fmt.Sprintf("  slot %d: idle\n", s.Slot)
	}
	parts := []string{fmt.Sprintf("  slot %d:", s.Slot)}
	switch {
	case s.IssueNumber > 0:
		parts = append(parts, "issue #"+strconv.Itoa(s.IssueNumber))
	case s.ArchiveChange != "":
		parts = append(parts, "archive "+safeText(s.ArchiveChange))
	case s.Kind != "":
		parts = append(parts, safeText(s.Kind))
	default:
		parts = append(parts, "busy")
	}
	if p := safeText(s.Provider); p != "" {
		parts = append(parts, "provider "+p)
	}
	if stage := safeText(string(s.Stage)); stage != "" {
		parts = append(parts, "stage "+stage)
	}
	if s.StageSince != nil && !s.StageSince.After(at) {
		parts = append(parts, "for "+fmtDuration(at.Sub(*s.StageSince)))
	} else if s.StartedAt != nil && !s.StartedAt.After(at) {
		parts = append(parts, "for "+fmtDuration(at.Sub(*s.StartedAt)))
	}
	return strings.Join(parts, " ") + "\n"
}

// safeText drops control and other non-printable characters (including
// escape sequences' introducers and bidi overrides) and bounds the length.
func safeText(s string) string {
	var b strings.Builder
	n := 0
	for _, r := range s {
		if !unicode.IsPrint(r) {
			continue
		}
		if n == maxReportedText {
			b.WriteString("...")
			break
		}
		b.WriteRune(r)
		n++
	}
	return strings.TrimSpace(b.String())
}

// fmtDuration rounds d to whole seconds for display.
func fmtDuration(d time.Duration) string {
	return d.Round(time.Second).String()
}
