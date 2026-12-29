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

	"dumb-factory/internal/repoid"
)

const (
	RecentHeartbeat = 30 * time.Second

	maxSharedFileSize = 1 << 20
	maxReportedSlots  = 64
	maxReportedText   = 120
)

var errSharedFileTooLarge = errors.New("file exceeds size limit")

type ContentionStatus int

const (
	ContentionUnavailable ContentionStatus = iota
	ContentionRecent
	ContentionStale
)

type ContentionReport struct {
	Repository string
	Status     ContentionStatus
	Reason     string
	Age        time.Duration
	State      FactoryState
}

func ObserveContention(stateRoot, owner, repo string, now time.Time) ContentionReport {
	rep := ContentionReport{Repository: normalizedRepository(owner, repo)}
	if !repoid.Valid(rep.Repository) {
		rep.Reason = "invalid repository"
		return rep
	}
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
	if !st.Status.Live() {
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

func readStateFile(path string) (FactoryState, error) {
	data, err := ReadSharedFile(path)
	if err != nil {
		return FactoryState{}, fmt.Errorf("read factory state: %w", err)
	}
	st, err := DecodeState(data)
	if err != nil {
		return FactoryState{}, err
	}
	return st, nil
}

func ReadSharedFile(path string) ([]byte, error) {
	return ReadSharedFileUpTo(path, maxSharedFileSize)
}

func ReadSharedFileUpTo(path string, limit int64) ([]byte, error) {
	f, err := openResumeFile(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s: not a regular file", path)
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%s: %w", path, errSharedFileTooLarge)
	}
	return data, nil
}

func DecodeState(data []byte) (FactoryState, error) {
	var header struct {
		SchemaVersion int    `json:"schema_version"`
		Repository    string `json:"repository"`
	}
	err := json.Unmarshal(data, &header)
	identity := FactoryState{SchemaVersion: header.SchemaVersion, Repository: header.Repository}
	if err != nil {
		return identity, fmt.Errorf("decode factory state: %w", err)
	}
	if header.SchemaVersion < 1 || header.SchemaVersion > StateSchemaVersion {
		return identity, fmt.Errorf("factory state: unsupported schema version %d", header.SchemaVersion)
	}
	var st FactoryState
	if err := json.Unmarshal(data, &st); err != nil {
		return identity, fmt.Errorf("decode factory state: %w", err)
	}
	return st, nil
}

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
	if st.Status == ProcessDraining {
		b.WriteString(drainingLine(st))
	}
	for i, s := range st.SlotActivity {
		if i == maxReportedSlots {
			fmt.Fprintf(&b, "  ... %d more slots\n", len(st.SlotActivity)-i)
			break
		}
		b.WriteString(slotLine(s, st.HeartbeatAt))
	}
	for i, pr := range st.Waiting {
		if i == maxReportedSlots {
			fmt.Fprintf(&b, "  ... %d more waiting PRs\n", len(st.Waiting)-i)
			break
		}
		fmt.Fprintf(&b, "  waiting PR for issue #%d: %s\n", pr.IssueNumber, safeText(pr.PRURL))
	}
	if addr := safeText(st.DashboardAddr); addr != "" {
		fmt.Fprintf(&b, "Dashboard: %s\n", addr)
	}
	_, err := io.WriteString(w, b.String())
	return err
}

func drainingLine(st FactoryState) string {
	if st.DrainingSince == nil || st.DrainingSince.After(st.HeartbeatAt) {
		return "The owner is stopping: it drains its running work and exits when that work finishes.\n"
	}
	return fmt.Sprintf("The owner is stopping since %s (%s before the last observation): it drains its running work and exits when that work finishes.\n",
		st.DrainingSince.UTC().Format(time.RFC3339), fmtDuration(st.HeartbeatAt.Sub(*st.DrainingSince)))
}

func slotLine(s SlotState, at time.Time) string {
	line := "  " + s.Describe()
	if !s.Busy {
		return line + "\n"
	}
	if s.StageSince != nil && !s.StageSince.After(at) {
		line += " for " + fmtDuration(at.Sub(*s.StageSince))
	} else if s.StartedAt != nil && !s.StartedAt.After(at) {
		line += " for " + fmtDuration(at.Sub(*s.StartedAt))
	}
	return line + "\n"
}

func (s SlotState) Describe() string {
	if !s.Busy {
		return fmt.Sprintf("slot %d: idle", s.Slot)
	}
	parts := []string{fmt.Sprintf("slot %d:", s.Slot)}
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
	return strings.Join(parts, " ")
}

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

func fmtDuration(d time.Duration) string {
	return d.Round(time.Second).String()
}
