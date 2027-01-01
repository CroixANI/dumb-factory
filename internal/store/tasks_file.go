package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

const (
	TasksFileName      = "tasks.json"
	TasksSchemaVersion = 1
	MaxTasksFileSize   = 16 << 20
)

var ErrNewerTasksFile = errors.New("unsupported task records schema version")

type TasksFile struct {
	SchemaVersion        int          `json:"schema_version"`
	FirstRunAt           *time.Time   `json:"first_run_at,omitempty"`
	CommandTimeStartedAt time.Time    `json:"command_time_started_at"`
	ChangeSizeStartedAt  time.Time    `json:"change_size_started_at"`
	TestDataStartedAt    *time.Time   `json:"test_data_started_at,omitempty"`
	PhasesStartedAt      *time.Time   `json:"phases_started_at,omitempty"`
	Tasks                []TaskRecord `json:"tasks"`
}

func (s *Store) TasksPath() string { return filepath.Join(s.dir, TasksFileName) }

func (s *Store) writeTaskData(data []byte) error {
	return writeSharedFileAtomic(s.TasksPath(), data)
}

func ReadTasks(path string) (TasksFile, error) {
	data, err := ReadSharedFileUpTo(path, MaxTasksFileSize)
	if err != nil {
		return TasksFile{}, fmt.Errorf("read task records: %w", err)
	}
	return DecodeTasks(data)
}

func DecodeTasks(data []byte) (TasksFile, error) {
	var header struct {
		SchemaVersion int `json:"schema_version"`
	}
	if err := json.Unmarshal(data, &header); err != nil {
		return TasksFile{}, fmt.Errorf("decode task records: %w", err)
	}
	if header.SchemaVersion > TasksSchemaVersion {
		return TasksFile{}, fmt.Errorf("%w %d", ErrNewerTasksFile, header.SchemaVersion)
	}
	var file TasksFile
	if err := json.Unmarshal(data, &file); err != nil {
		return TasksFile{}, fmt.Errorf("decode task records: %w", err)
	}
	if file.SchemaVersion != TasksSchemaVersion || file.Tasks == nil {
		return TasksFile{}, errors.New("invalid task records")
	}
	seen := make(map[string]bool, len(file.Tasks))
	for i := range file.Tasks {
		r := &file.Tasks[i]
		if r.CycleID == "" || seen[r.CycleID] || r.EndedAt.IsZero() || r.Status == TaskWaiting || r.Status == TaskRunning || r.Status == "" {
			return TasksFile{}, errors.New("invalid task record")
		}
		seen[r.CycleID] = true
	}
	return file, nil
}

type taskHistory struct {
	history       []CycleOutcome
	firstRun      *time.Time
	commandStart  time.Time
	sizeStart     time.Time
	testDataStart time.Time
	phaseStart    time.Time
	day           time.Time
	dirty         bool
	loaded        bool
	failed        bool
	previous      []byte
	pending       []byte
	encodeErr     error
}

func (h *taskHistory) observeStart(at time.Time) {
	if !at.IsZero() && (h.firstRun == nil || at.Before(*h.firstRun)) {
		h.firstRun = utcPtr(&at)
		h.dirty = true
	}
}

func (w *Writer) loadTasks() error {
	h := &w.taskRecords
	data, err := ReadSharedFileUpTo(w.st.TasksPath(), MaxTasksFileSize)
	switch {
	case errors.Is(err, os.ErrNotExist):
	case errors.Is(err, ErrSharedFileTooLarge):
		w.warn(fmt.Errorf("telemetry tasks.json: %w", err))
	case err != nil:
		return err
	default:
		file, err := DecodeTasks(data)
		if errors.Is(err, ErrNewerTasksFile) {
			return err
		}
		if err != nil {
			w.warn(fmt.Errorf("telemetry tasks.json: %w", err))
		} else {
			h.commandStart, h.sizeStart = file.CommandTimeStartedAt, file.ChangeSizeStartedAt
			if file.TestDataStartedAt != nil {
				h.testDataStart = file.TestDataStartedAt.UTC()
			}
			if file.PhasesStartedAt != nil {
				h.phaseStart = file.PhasesStartedAt.UTC()
			}
		}
	}
	if h.commandStart.IsZero() {
		h.commandStart = w.startedAt
	}
	if h.testDataStart.IsZero() {
		h.testDataStart = w.startedAt
	}
	if h.phaseStart.IsZero() {
		h.phaseStart = w.startedAt
	}
	if h.sizeStart.IsZero() {
		h.sizeStart = w.startedAt
	}
	for _, rs := range w.runs {
		r := &rs.sum
		if r.StartedAt.IsZero() {
			continue
		}
		if r.Phases != nil && r.StartedAt.Before(h.phaseStart) {
			h.phaseStart = r.StartedAt.UTC()
		}
		if len(r.ChangeSizes) > 0 && r.StartedAt.Before(h.sizeStart) {
			h.sizeStart = r.StartedAt.UTC()
		}
		for i := range r.Steps {
			if r.Steps[i].CommandTime != nil && r.StartedAt.Before(h.commandStart) {
				h.commandStart = r.StartedAt.UTC()
			}
		}
	}
	h.loaded = true
	h.dirty = true
	return nil
}

func (w *Writer) buildTasks(day time.Time) TasksFile {
	h := &w.taskRecords
	file := TasksFile{
		SchemaVersion: TasksSchemaVersion, FirstRunAt: h.firstRun,
		CommandTimeStartedAt: h.commandStart, ChangeSizeStartedAt: h.sizeStart,
		TestDataStartedAt: &h.testDataStart, PhasesStartedAt: &h.phaseStart,
		Tasks: make([]TaskRecord, 0, min(len(h.history), 1024)),
	}
	start := day.AddDate(0, 0, 1-dailyDays)
	end := day.AddDate(0, 0, 1)
	for i := range h.history {
		c := &h.history[i]
		if c.EffectiveAt.Before(start) {
			break
		}
		if c.Kind == KindArchive || !c.EffectiveAt.Before(end) {
			continue
		}
		file.Tasks = append(file.Tasks, taskRecord(c, w.runs, i < len(w.tasks.History)))
	}
	return file
}

func encodeTasks(file TasksFile) ([]byte, error) {
	data, err := json.Marshal(file)
	if err != nil {
		return nil, fmt.Errorf("encode task records: %w", err)
	}
	if len(data)+1 > MaxTasksFileSize {
		return nil, errors.New("task records exceed size limit")
	}
	return append(data, '\n'), nil
}

func (w *Writer) flushTasks(now time.Time) error {
	h := &w.taskRecords
	if !h.loaded {
		if err := w.loadTasks(); err != nil {
			return err
		}
	}
	day := utcMidnight(now)
	if h.dirty || !day.Equal(h.day) {
		h.dirty, h.day = false, day
		h.pending, h.encodeErr = encodeTasks(w.buildTasks(day))
		if !h.failed && bytes.Equal(h.previous, h.pending) {
			h.pending = nil
		}
	}
	if h.encodeErr != nil {
		return h.encodeErr
	}
	if h.pending == nil {
		return nil
	}
	if err := w.be.writeTaskData(h.pending); err != nil {
		return err
	}
	h.previous, h.pending = h.pending, nil
	return nil
}

func (w *Writer) writeTasks(now time.Time) {
	h := &w.taskRecords
	if err := w.flushTasks(now); err != nil {
		w.storageErrors++
		w.lastErr = err.Error()
		if !h.failed {
			w.warn(fmt.Errorf("telemetry tasks.json write failed, continuing without it: %w", err))
		}
		h.failed = true
		w.publish()
		return
	}
	if h.failed {
		w.warn(errors.New("telemetry tasks.json writes recovered"))
	}
	h.failed = false
}
