package store

import (
	"strings"
	"time"

	"dumb-factory/internal/runner"
)

type TaskRecord struct {
	CycleID        string            `json:"cycle_id"`
	Repository     string            `json:"repository,omitempty"`
	IssueNumber    int               `json:"issue_number,omitempty"`
	Title          string            `json:"title,omitempty"`
	PRURL          string            `json:"pr_url,omitempty"`
	Status         TaskStatus        `json:"status"`
	Reason         DeliveryKind      `json:"reason,omitempty"`
	Inferred       bool              `json:"inferred,omitempty"`
	StartedAt      time.Time         `json:"started_at"`
	EndedAt        time.Time         `json:"ended_at"`
	Phases         *TaskPhases       `json:"phases,omitempty"`
	Usage          Usage             `json:"usage"`
	ReviewRounds   int               `json:"review_rounds"`
	FirstVerdict   string            `json:"first_verdict,omitempty"`
	ConflictRepair bool              `json:"conflict_repair"`
	CIAfterReady   []string          `json:"ci_after_ready,omitempty"`
	Escalations    int               `json:"escalations"`
	Commands       []TaskCommandStep `json:"commands,omitempty"`
	ChangeSize     *ChangeSize       `json:"change_size,omitempty"`
	Listed         bool              `json:"listed"`
}

type TaskCommandStep struct {
	StageID     string              `json:"stage_id"`
	DurationMS  *int64              `json:"duration_ms,omitempty"`
	CommandTime *runner.CommandTime `json:"command_time,omitempty"`
}

func taskRecord(c *CycleOutcome, runs map[string]*runState, listed bool) TaskRecord {
	groups := GroupReviewRounds(*c)
	record := TaskRecord{
		CycleID: c.CycleID, Repository: c.Repository, IssueNumber: c.IssueNumber, Title: c.Title, PRURL: c.PRURL,
		Status: c.Status, Reason: c.Reason, Inferred: c.Inferred, StartedAt: c.StartedAt, EndedAt: c.EffectiveAt,
		Usage: c.Usage, ReviewRounds: groups.Total, FirstVerdict: groups.FirstVerdict,
		Escalations: c.Runs.Escalated, Listed: listed,
	}
	ordered := make([]*RunSummary, 0, len(c.RunIDs))
	ready := map[string]time.Time{}
	seen := map[string]bool{}
	for _, id := range c.RunIDs {
		r := &runs[id].sum
		ordered = append(ordered, r)
		for _, t := range r.StageTransitions {
			if t.StageID == StageIDConflictRepair || t.Stage == StageFixing && t.Reason == RetryCauseConflict {
				record.ConflictRepair = true
			}
		}
		record.addCI(r, ready)
		record.addCommands(r, seen)
		if c.mergedHead != "" {
			for i := range r.ChangeSizes {
				size := &r.ChangeSizes[i]
				if strings.EqualFold(size.HeadSHA, c.mergedHead) {
					record.ChangeSize = size
				}
			}
		}
	}
	record.Phases = taskPhases(c, ordered)
	return record
}

func (record *TaskRecord) addCI(r *RunSummary, ready map[string]time.Time) {
	for _, m := range r.DeliveryMilestones {
		if m.Kind == MilestoneReady {
			pr := canonicalPRURL(firstNonEmpty(m.PRURL, r.PRURL))
			if ready[pr].IsZero() || m.Time.Before(ready[pr]) {
				ready[pr] = m.Time
			}
		}
	}
	if r.Phases != nil {
		pr := canonicalPRURL(r.PRURL)
		for _, e := range r.Phases.Events {
			if e.Kind == ReadyConfirmed && (ready[pr].IsZero() || e.Time.Before(ready[pr])) {
				ready[pr] = e.Time
			}
		}
	}
	for _, ci := range r.CIObservations {
		start := ready[canonicalPRURL(firstNonEmpty(ci.PRURL, r.PRURL))]
		if !start.IsZero() && !ci.Time.Before(start) && knownCIConclusion(ci.Conclusion) {
			record.CIAfterReady = append(record.CIAfterReady, ci.Conclusion)
		}
	}
}

func (record *TaskRecord) addCommands(r *RunSummary, seen map[string]bool) {
	for i := range r.Steps {
		step := &r.Steps[i]
		key := executionKey(r.RunID, i, step)
		if seen[key] {
			continue
		}
		seen[key] = true
		if step.WorkerID == WorkerHost {
			continue
		}
		stage := stepStageID(step)
		if stage == StageIDConflictRepair {
			record.ConflictRepair = true
		}
		command := TaskCommandStep{StageID: stage, CommandTime: step.CommandTime}
		if step.DurationMS > 0 || step.StartedAt != nil && step.FinishedAt != nil {
			command.DurationMS = &step.DurationMS
		}
		record.Commands = append(record.Commands, command)
	}
}
