package store

import (
	"slices"
	"strings"
	"time"
)

const MaxIssueTitleBytes = 256

func boundIssueTitle(title string) string {
	return truncateUTF8(strings.TrimSpace(title), MaxIssueTitleBytes)
}

func (s *Step) Running() bool {
	return s.Status == StepStatusRunning && s.FinishedAt == nil
}

func (s *Step) UsagePending() bool {
	return s.Running() && s.InputTokens == nil && s.OutputTokens == nil && s.CostUSD == nil &&
		s.CacheReadTokens == nil && s.CacheWriteTokens == nil && s.ReasoningTokens == nil
}

func settleActiveStep(prev, next *RunSummary) {
	if next.ActiveStep == nil && prev.ActiveStep != nil && !hasExecution(next.Steps, prev.ActiveStep.ExecutionID) {
		carried := cloneStep(*prev.ActiveStep)
		next.ActiveStep = &carried
	}
	a := next.ActiveStep
	if a == nil {
		return
	}
	if a.ExecutionID == "" {
		a.ExecutionID = executionID(next.RunID, len(next.Steps), *a)
	}
	if hasExecution(next.Steps, a.ExecutionID) {
		next.ActiveStep = nil
		return
	}
	if p := prev.ActiveStep; p != nil && p.ExecutionID == a.ExecutionID {
		carryActiveObservations(a, p)
	}
	if next.Finished() {
		next.closeActiveStep(StepStatusInterrupted, runEnd(next))
		return
	}
	a.Status, a.FinishedAt, a.DurationMS = StepStatusRunning, nil, 0
}

func carryActiveObservations(a, p *Step) {
	if a.Codex == nil {
		carryActiveUsage(a, p)
	}
	if a.StartedAt == nil {
		a.StartedAt = utcPtr(p.StartedAt)
	}
	if a.Provider == "" {
		a.Provider = p.Provider
	}
	if a.Model == "" {
		a.Model = p.Model
	}
	if a.Settings == nil {
		a.Settings = clonePtr(p.Settings)
	}
}

func carryActiveUsage(a, p *Step) {
	for _, pair := range []struct{ dst, src **int64 }{
		{&a.InputTokens, &p.InputTokens},
		{&a.OutputTokens, &p.OutputTokens},
		{&a.CacheReadTokens, &p.CacheReadTokens},
		{&a.CacheWriteTokens, &p.CacheWriteTokens},
		{&a.ReasoningTokens, &p.ReasoningTokens},
	} {
		if *pair.dst == nil {
			*pair.dst = clonePtr(*pair.src)
		}
	}
	if a.NumTurns == nil {
		a.NumTurns = clonePtr(p.NumTurns)
	}
	if a.CostUSD == nil {
		a.CostUSD = clonePtr(p.CostUSD)
	}
}

func startsExecution(prev, next *Step) bool {
	return next != nil && (prev == nil || prev.ExecutionID != next.ExecutionID)
}

func hasExecution(steps []Step, id string) bool {
	if id == "" {
		return false
	}
	return slices.ContainsFunc(steps, func(s Step) bool { return s.ExecutionID == id })
}

func runEnd(r *RunSummary) time.Time {
	if r.FinishedAt != nil {
		return r.FinishedAt.UTC()
	}
	return r.UpdatedAt.UTC()
}

func (r *RunSummary) closeActiveStep(status string, at time.Time) {
	a := r.ActiveStep
	if a == nil {
		return
	}
	r.ActiveStep = nil
	if hasExecution(r.Steps, a.ExecutionID) {
		return
	}
	step := cloneStep(*a)
	end := at.UTC()
	if step.StartedAt != nil {
		if end.Before(*step.StartedAt) {
			end = *step.StartedAt
		}
		step.DurationMS = end.Sub(*step.StartedAt).Milliseconds()
	}
	step.FinishedAt = &end
	step.Status = status
	r.Steps = append(r.Steps, step)
}

func assignActiveIdentity(r *RunSummary) {
	a := r.ActiveStep
	if a == nil {
		return
	}
	probe := *r
	probe.Steps = append(slices.Clip(r.Steps), *a)
	assignStepIdentities(&probe)
	assignStepRetryCauses(&probe)
	got := probe.Steps[len(probe.Steps)-1]
	a.ExecutionID, a.OccurrenceID, a.RetryCause = got.ExecutionID, got.OccurrenceID, got.RetryCause
}
