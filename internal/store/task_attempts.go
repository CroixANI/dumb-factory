package store

import (
	"slices"
	"time"
)

type RunAttempt struct {
	RunID        string        `json:"run_id"`
	Sequence     int           `json:"sequence,omitempty"`
	Kind         string        `json:"kind,omitempty"`
	Status       Status        `json:"status,omitempty"`
	Stage        Stage         `json:"stage,omitempty"`
	Slot         int           `json:"slot,omitempty"`
	Branch       string        `json:"branch,omitempty"`
	PRURL        string        `json:"pr_url,omitempty"`
	StartedAt    time.Time     `json:"started_at"`
	UpdatedAt    time.Time     `json:"updated_at"`
	FinishedAt   *time.Time    `json:"finished_at,omitempty"`
	DurationMS   int64         `json:"duration_ms,omitempty"`
	FailureCause string        `json:"failure_cause,omitempty"`
	FailureStage Stage         `json:"failure_stage,omitempty"`
	RetryCause   string        `json:"retry_cause,omitempty"`
	RetryStage   Stage         `json:"retry_stage,omitempty"`
	Usage        Usage         `json:"usage"`
	Steps        []StepAttempt `json:"steps"`
	Active       *StepAttempt  `json:"active,omitempty"`
}

type StepAttempt struct {
	ExecutionID  string         `json:"execution_id"`
	OccurrenceID string         `json:"occurrence_id,omitempty"`
	BlueprintID  string         `json:"blueprint_id,omitempty"`
	StageID      string         `json:"stage_id,omitempty"`
	Attempt      int            `json:"attempt,omitempty"`
	Round        int            `json:"round,omitempty"`
	Role         string         `json:"role,omitempty"`
	WorkerID     string         `json:"worker_id,omitempty"`
	Provider     string         `json:"provider,omitempty"`
	Model        string         `json:"model,omitempty"`
	Settings     *AgentSettings `json:"settings,omitempty"`
	Transport    string         `json:"transport,omitempty"`
	Slot         int            `json:"slot,omitempty"`
	Status       string         `json:"status,omitempty"`
	RetryCause   string         `json:"retry_cause,omitempty"`
	StartedAt    *time.Time     `json:"started_at,omitempty"`
	FinishedAt   *time.Time     `json:"finished_at,omitempty"`
	DurationMS   int64          `json:"duration_ms"`
	WaitMS       int64          `json:"wait_ms,omitempty"`
	NumTurns     *int           `json:"num_turns,omitempty"`
	LogFile      string         `json:"log_file,omitempty"`
	Usage        Usage          `json:"usage"`
}

func newRunAttempt(r *RunSummary) RunAttempt {
	return RunAttempt{
		RunID:        r.RunID,
		Sequence:     r.RunSequence,
		Kind:         r.Kind,
		Status:       r.Status,
		Stage:        r.Stage,
		Slot:         r.Slot,
		Branch:       r.Branch,
		PRURL:        r.PRURL,
		StartedAt:    r.StartedAt.UTC(),
		UpdatedAt:    r.UpdatedAt.UTC(),
		FinishedAt:   utcPtr(r.FinishedAt),
		DurationMS:   r.DurationMS,
		FailureCause: r.FailureCause,
		FailureStage: r.FailureStage,
		RetryCause:   r.RetryCause,
		RetryStage:   r.RetryStage,
		Steps:        []StepAttempt{},
	}
}

func (a *RunAttempt) addStep(executionID string, st *Step) {
	s := newStepAttempt(executionID, st)
	s.Usage.add(st)
	a.Usage.merge(s.Usage)
	a.Steps = append(a.Steps, s)
}

func (a *RunAttempt) setActive(executionID string, st *Step) {
	s := newStepAttempt(executionID, st)
	a.Active = &s
}

func cloneStepAttempt(s StepAttempt) StepAttempt {
	s.StartedAt = clonePtr(s.StartedAt)
	s.FinishedAt = clonePtr(s.FinishedAt)
	s.NumTurns = clonePtr(s.NumTurns)
	s.Settings = clonePtr(s.Settings)
	s.Usage = cloneUsage(s.Usage)
	return s
}

func newStepAttempt(executionID string, st *Step) StepAttempt {
	return StepAttempt{
		ExecutionID:  executionID,
		OccurrenceID: st.OccurrenceID,
		BlueprintID:  st.BlueprintID,
		StageID:      st.StageID,
		Attempt:      st.Attempt,
		Round:        st.Round,
		Role:         st.Role,
		WorkerID:     st.WorkerID,
		Provider:     st.Provider,
		Model:        st.Model,
		Settings:     clonePtr(st.Settings),
		Transport:    st.Transport,
		Slot:         st.Slot,
		Status:       st.Status,
		RetryCause:   st.RetryCause,
		StartedAt:    utcPtr(st.StartedAt),
		FinishedAt:   utcPtr(st.FinishedAt),
		DurationMS:   st.DurationMS,
		WaitMS:       st.WaitMS,
		NumTurns:     clonePtr(st.NumTurns),
		LogFile:      st.LogFile,
	}
}

func cloneRunAttempts(in []RunAttempt) []RunAttempt {
	if in == nil {
		return nil
	}
	out := make([]RunAttempt, len(in))
	for i, a := range in {
		a.FinishedAt = clonePtr(a.FinishedAt)
		a.Usage = cloneUsage(a.Usage)
		steps := slices.Clone(a.Steps)
		for j := range steps {
			steps[j] = cloneStepAttempt(steps[j])
		}
		a.Steps = steps
		if a.Active != nil {
			active := cloneStepAttempt(*a.Active)
			a.Active = &active
		}
		out[i] = a
	}
	return out
}

func cloneUsage(u Usage) Usage {
	u.InputTokens.Total = clonePtr(u.InputTokens.Total)
	u.OutputTokens.Total = clonePtr(u.OutputTokens.Total)
	u.CacheReadTokens.Total = clonePtr(u.CacheReadTokens.Total)
	u.CacheWriteTokens.Total = clonePtr(u.CacheWriteTokens.Total)
	u.ReasoningTokens.Total = clonePtr(u.ReasoningTokens.Total)
	u.CostUSD.Total = clonePtr(u.CostUSD.Total)
	return u
}
