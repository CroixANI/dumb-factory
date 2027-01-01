package store

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"
)

const (
	DailyFileName      = "daily.json"
	DailySchemaVersion = 1
	MaxDailyFileSize   = 4 << 20
	dailyDays          = 90
	dailyInterval      = time.Minute
	DailyStaleAfter    = 5 * time.Minute
	maxDailyPending    = 4096
)

var ErrNewerDailyFile = errors.New("unsupported daily records schema version")

type DailyFile struct {
	SchemaVersion     int                `json:"schema_version"`
	WrittenAt         time.Time          `json:"written_at"`
	TasksWritten      bool               `json:"tasks_written"`
	LimitUseStartedAt time.Time          `json:"limit_use_started_at"`
	SlotTimeStartedAt *time.Time         `json:"slot_time_started_at,omitempty"`
	Days              []DailyRecord      `json:"days"`
	LimitWindows      []dailyLimitWindow `json:"limit_windows,omitempty"`
}

type DailyRecord struct {
	Day        string            `json:"day"`
	Incomplete bool              `json:"incomplete,omitempty"`
	AgentUsage []DailyAgentUsage `json:"agent_usage,omitempty"`
	LimitUse   []DailyLimitUse   `json:"limit_use,omitempty"`
	Hours      []DailyHour       `json:"hours,omitempty"`
}

type DailyAgentUsage struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
	Role     string `json:"role"`
	Usage    Usage  `json:"usage"`
}

type DailyLimitUse struct {
	LimitKey
	Readings int      `json:"readings"`
	Points   *float64 `json:"points"`
}

func (s *Store) DailyPath() string { return filepath.Join(s.dir, DailyFileName) }

func (s *Store) WriteDaily(file DailyFile) error {
	data, err := json.Marshal(file)
	if err != nil {
		return fmt.Errorf("encode daily records: %w", err)
	}
	if len(data)+1 > MaxDailyFileSize {
		return errors.New("daily records exceed size limit")
	}
	return writeSharedFileAtomic(s.DailyPath(), append(data, '\n'))
}

func ReadDaily(path string) (DailyFile, error) {
	data, err := ReadSharedFileUpTo(path, MaxDailyFileSize)
	if err != nil {
		return DailyFile{}, fmt.Errorf("read daily records: %w", err)
	}
	return DecodeDaily(data)
}

func DecodeDaily(data []byte) (DailyFile, error) {
	var header struct {
		SchemaVersion int `json:"schema_version"`
	}
	if err := json.Unmarshal(data, &header); err != nil {
		return DailyFile{}, fmt.Errorf("decode daily records: %w", err)
	}
	if header.SchemaVersion > DailySchemaVersion {
		return DailyFile{}, fmt.Errorf("%w %d", ErrNewerDailyFile, header.SchemaVersion)
	}
	var file DailyFile
	if err := json.Unmarshal(data, &file); err != nil {
		return DailyFile{}, fmt.Errorf("decode daily records: %w", err)
	}
	if file.SchemaVersion != DailySchemaVersion || file.WrittenAt.IsZero() || len(file.Days) > dailyDays {
		return DailyFile{}, errors.New("invalid daily records")
	}
	for i, day := range file.Days {
		if _, err := time.Parse(DayLayout, day.Day); err != nil || i > 0 && file.Days[i-1].Day >= day.Day {
			return DailyFile{}, errors.New("invalid daily record date")
		}
		for j, hour := range day.Hours {
			if hour.Hour < 0 || hour.Hour >= 24 || j > 0 && day.Hours[j-1].Hour >= hour.Hour {
				return DailyFile{}, errors.New("invalid daily record hour")
			}
		}
	}
	return file, nil
}

type dailyHistory struct {
	startedAt         time.Time
	slotTimeStartedAt *time.Time
	writtenAt         time.Time
	previousHeartbeat time.Time
	days              map[string]*DailyRecord
	slotDays          map[string]*[24]DailyHour
	windows           map[LimitKey]dailyLimitWindow
	pending           []pendingLimitReading
	skippedFrom       time.Time
	skippedThrough    time.Time
	loaded            bool
	readFailed        bool
	disabled          bool
	failed            bool
}

func (w *Writer) initDaily() {
	w.daily = dailyHistory{
		startedAt: w.startedAt,
		days:      map[string]*DailyRecord{},
		slotDays:  map[string]*[24]DailyHour{},
		windows:   map[LimitKey]dailyLimitWindow{},
	}
	if w.opts.Continuous {
		w.daily.slotTimeStartedAt = utcPtr(&w.slotAt)
	}
	if prev, err := w.st.ReadState(); err == nil {
		w.daily.previousHeartbeat = prev.HeartbeatAt
	}
}

func (w *Writer) loadDaily() {
	data, err := ReadSharedFileUpTo(w.st.DailyPath(), MaxDailyFileSize)
	switch {
	case errors.Is(err, ErrSharedFileTooLarge):
		w.warn(fmt.Errorf("telemetry daily.json: %w", err))
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		if !w.daily.readFailed {
			w.warn(fmt.Errorf("telemetry daily.json read failed, will retry: %w", err))
		}
		w.daily.readFailed = true
		return
	default:
		file, decodeErr := DecodeDaily(data)
		if decodeErr == nil {
			w.daily.restore(file)
		} else {
			w.daily.disabled = errors.Is(decodeErr, ErrNewerDailyFile)
			w.warn(fmt.Errorf("telemetry daily.json: %w", decodeErr))
		}
	}
	w.daily.loaded = true
	for _, reading := range w.daily.pending {
		w.daily.recordLimits(reading)
	}
	w.daily.pending = nil
	if !w.daily.disabled && !w.daily.skippedFrom.IsZero() {
		w.daily.markIncomplete(w.daily.skippedFrom, w.daily.skippedThrough)
		for key, window := range w.daily.windows {
			window.ResetSeenOn = ""
			w.daily.windows[key] = window
		}
	}
}

func (h *dailyHistory) restore(file DailyFile) {
	if !file.LimitUseStartedAt.IsZero() {
		h.startedAt = file.LimitUseStartedAt
	}
	if file.SlotTimeStartedAt != nil {
		h.slotTimeStartedAt = file.SlotTimeStartedAt
	}
	for _, record := range file.Days {
		for _, hour := range record.Hours {
			h.slotHour(record.Day, hour.Hour).add(hour)
		}
		if record.Incomplete || len(record.LimitUse) > 0 {
			day := record
			day.AgentUsage = nil
			day.Hours = nil
			h.days[day.Day] = &day
		}
	}
	for _, window := range file.LimitWindows {
		h.windows[window.LimitKey] = window
	}
	if h.previousHeartbeat.Sub(file.WrittenAt) > DailyStaleAfter {
		h.markIncomplete(file.WrittenAt, h.previousHeartbeat)
	}
}

func (h *dailyHistory) day(day string) *DailyRecord {
	record := h.days[day]
	if record == nil {
		record = &DailyRecord{Day: day}
		h.days[day] = record
	}
	return record
}

func (h *dailyHistory) markIncomplete(from, to time.Time) {
	last := utcMidnight(to)
	first := laterOf(utcMidnight(from), last.AddDate(0, 0, 1-dailyDays))
	for day := first; !day.After(last); day = day.AddDate(0, 0, 1) {
		h.day(day.Format(DayLayout)).Incomplete = true
	}
}

func utcMidnight(t time.Time) time.Time {
	y, m, d := t.UTC().Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

func (h *dailyHistory) due(now time.Time) bool {
	now = now.Round(0)
	return !h.disabled && (h.failed || now.Sub(h.writtenAt) >= dailyInterval || now.Before(h.writtenAt))
}

func (w *Writer) writeDaily(now time.Time, force bool) {
	if w.daily.disabled || !force && !w.daily.due(now) {
		return
	}
	if !w.daily.loaded {
		w.loadDaily()
		if !w.daily.loaded || w.daily.disabled {
			return
		}
	}
	file := w.daily.build(now, w.runs)
	file.TasksWritten = !w.taskRecords.failed
	if err := w.be.WriteDaily(file); err != nil {
		w.storageErrors++
		w.lastErr = err.Error()
		if !w.daily.failed {
			w.warn(fmt.Errorf("telemetry daily.json write failed, continuing without it: %w", err))
		}
		w.daily.failed = true
		w.publish()
		return
	}
	if w.daily.failed {
		w.warn(errors.New("telemetry daily.json writes recovered"))
	}
	w.daily.failed = false
	w.daily.writtenAt = file.WrittenAt
}

func (h *dailyHistory) build(now time.Time, runs map[string]*runState) DailyFile {
	usage := dailyAgentUsage(runs)
	days := make(map[string]DailyRecord, len(h.days)+len(usage))
	for key, day := range h.days {
		days[key] = *day
	}
	for key, hours := range h.slotDays {
		day := days[key]
		day.Day, day.Hours = key, recordedSlotHours(hours)
		days[key] = day
	}
	for key, group := range usage {
		day := days[key]
		day.Day, day.AgentUsage = key, group
		days[key] = day
	}
	keys := make([]string, 0, len(days))
	for key := range days {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	if len(keys) > dailyDays {
		cut := len(keys) - dailyDays
		for _, key := range keys[:cut] {
			delete(h.days, key)
			delete(h.slotDays, key)
		}
		keys = keys[cut:]
	}
	file := DailyFile{
		SchemaVersion: DailySchemaVersion, WrittenAt: now.UTC(), LimitUseStartedAt: h.startedAt,
		SlotTimeStartedAt: h.slotTimeStartedAt,
		Days:              make([]DailyRecord, 0, len(keys)),
	}
	for _, key := range keys {
		day := days[key]
		day.LimitUse = slices.Clone(day.LimitUse)
		slices.SortFunc(day.LimitUse, func(a, b DailyLimitUse) int { return a.compare(b.LimitKey) })
		file.Days = append(file.Days, day)
	}
	for _, window := range h.windows {
		file.LimitWindows = append(file.LimitWindows, window)
	}
	slices.SortFunc(file.LimitWindows, func(a, b dailyLimitWindow) int {
		return a.compare(b.LimitKey)
	})
	return file
}

type dailyAgentKey struct{ day, provider, model, role string }

func dailyAgentUsage(runs map[string]*runState) map[string][]DailyAgentUsage {
	groups := map[dailyAgentKey]*Usage{}
	ids := make([]string, 0, len(runs))
	for id := range runs {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		r := &runs[id].sum
		seen := make(map[string]bool, len(r.Steps))
		for i := range r.Steps {
			step := &r.Steps[i]
			at := stepTime(r, step)
			if step.WorkerID == WorkerHost || step.Running() || at.IsZero() {
				continue
			}
			execution := executionKey(r.RunID, i, step)
			if seen[execution] {
				continue
			}
			seen[execution] = true
			key := dailyAgentKey{at.UTC().Format(DayLayout), step.Provider, step.Model, step.Role}
			getUsage(groups, key).add(step)
		}
	}
	days := map[string][]DailyAgentUsage{}
	for key, usage := range groups {
		days[key.day] = append(days[key.day], DailyAgentUsage{key.provider, key.model, key.role, *usage})
	}
	for _, agents := range days {
		slices.SortFunc(agents, func(a, b DailyAgentUsage) int {
			if a.Provider != b.Provider {
				return cmp.Compare(a.Provider, b.Provider)
			}
			if a.Model != b.Model {
				return cmp.Compare(a.Model, b.Model)
			}
			return cmp.Compare(a.Role, b.Role)
		})
	}
	return days
}
