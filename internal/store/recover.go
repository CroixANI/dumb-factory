package store

import (
	"fmt"
	"os"
	"sort"
	"time"
)

// Recovery is the result of scanning stored runs after a restart.
type Recovery struct {
	// Runs holds every readable summary, oldest first, after recovery
	// updates. Statistics are rebuilt from these summaries only; events are
	// never replayed into totals.
	Runs []RunSummary
	// Interrupted lists the IDs of runs that were unfinished and are now
	// flagged as interrupted.
	Interrupted []string
	// Warnings describe unreadable summaries, unexpected entries and
	// failures to persist recovery updates.
	Warnings []error
}

// Recover loads every run summary and flags unfinished runs as interrupted:
// their status becomes StatusInterrupted, the last lifecycle stage is kept
// and an EventInterrupted event is appended. Missing or malformed summaries
// produce warnings and are skipped. Legacy summaries keep their schema
// version and absent identifiers. Recover returns an error only if the runs
// directory itself cannot be listed.
func (s *Store) Recover(now time.Time) (Recovery, error) {
	var rec Recovery
	entries, err := os.ReadDir(s.runsDir)
	if err != nil {
		return rec, fmt.Errorf("list runs: %w", err)
	}
	for _, ent := range entries {
		name := ent.Name()
		if !ent.IsDir() {
			continue
		}
		if err := ValidateRunID(name); err != nil {
			rec.Warnings = append(rec.Warnings, fmt.Errorf("skip run directory: %w", err))
			continue
		}
		r, err := s.ReadSummary(name)
		if err != nil {
			rec.Warnings = append(rec.Warnings, fmt.Errorf("skip unreadable summary: %w", err))
			continue
		}
		if !r.Finished() {
			r = s.interrupt(r, now, &rec)
		}
		rec.Runs = append(rec.Runs, r)
	}
	sort.SliceStable(rec.Runs, func(i, j int) bool {
		a, b := rec.Runs[i], rec.Runs[j]
		if !a.StartedAt.Equal(b.StartedAt) {
			return a.StartedAt.Before(b.StartedAt)
		}
		return a.RunID < b.RunID
	})
	return rec, nil
}

// interrupt marks r interrupted, persists the change and records an event.
// Persistence failures are reported as warnings; the in-memory result is
// still interrupted so the run is never shown as active.
func (s *Store) interrupt(r RunSummary, now time.Time, rec *Recovery) RunSummary {
	r.Status = StatusInterrupted
	r.UpdatedAt = now
	rec.Interrupted = append(rec.Interrupted, r.RunID)
	// WriteSummary keeps the schema version as read, so a legacy record is
	// not presented as carrying fields it lacks.
	if err := s.WriteSummary(r); err != nil {
		rec.Warnings = append(rec.Warnings, fmt.Errorf("persist interrupted run %s: %w", r.RunID, err))
	}
	ev := Event{
		Time:   now,
		Type:   EventInterrupted,
		Stage:  r.Stage,
		Status: StatusInterrupted,
		Note:   "factory restarted before the run finished",
	}
	if err := s.AppendEvent(r.RunID, ev); err != nil {
		rec.Warnings = append(rec.Warnings, fmt.Errorf("record interruption of run %s: %w", r.RunID, err))
	}
	return s.normalized(r)
}
