package store

import (
	"fmt"
	"os"
	"sort"
	"time"
)

type Recovery struct {
	Runs        []RunSummary
	Interrupted []string
	Warnings    []error
}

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

func (s *Store) interrupt(r RunSummary, now time.Time, rec *Recovery) RunSummary {
	if r.ActiveStep != nil {
		r.closeActiveStep(StepStatusInterrupted, r.UpdatedAt)
		assignStepIdentities(&r)
	}
	if r.FailureCause == "" {
		r.FailureCause, r.FailureStage = FailureAttribution(&r, StatusInterrupted)
	}
	r.Status = StatusInterrupted
	if len(r.StageTransitions) > 0 {
		r.RecordTransition(StageTransition{Time: now, Stage: r.Stage, Outcome: StatusInterrupted, Reason: RetryCauseInterruption})
	}
	r.UpdatedAt = now
	r.Revision = nextRevision(r.Revision, 0)
	rec.Interrupted = append(rec.Interrupted, r.RunID)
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
