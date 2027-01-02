package store

import (
	"math"
	"slices"
	"time"

	"dumb-factory/internal/runner"
)

const SchemaVersion = 1

const (
	BlueprintIssue   = "builtin-issue"
	BlueprintArchive = "builtin-archive"
)

const (
	KindIssue   = "issue"
	KindArchive = "archive"
	KindResume  = "resume"
)

type Stage string

const (
	StagePreparingWorktree Stage = "preparing_worktree"
	StageCoding            Stage = "coding"
	StagePublishingPR      Stage = "publishing_pr"
	StageReviewing         Stage = "reviewing"
	StageFixing            Stage = "fixing"
	StageWaitingMerge      Stage = "waiting_merge"
	StageArchiving         Stage = "archiving"
	StageCompleted         Stage = "completed"
	StageEscalated         Stage = "escalated"
	StageFailed            Stage = "failed"
)

type Status string

const (
	StatusRunning     Status = "running"
	StatusSucceeded   Status = "succeeded"
	StatusFailed      Status = "failed"
	StatusEscalated   Status = "escalated"
	StatusInterrupted Status = "interrupted"
)

const (
	EventStage          = "stage"
	EventProgress       = "progress"
	EventStep           = "step"
	EventInterrupted    = "interrupted"
	EventSlotReleased   = "slot_released"
	EventSlotAssigned   = "slot_assigned"
	EventRepairAssigned = "repair_assigned"
	EventResumeAccepted = "resume_accepted"
	EventResumeOutcome  = "resume_outcome"
	EventMilestone      = "delivery_milestone"
	EventDelivery       = "delivery"
	EventCI             = "ci_observation"
	EventChangeSize     = "change_size"
	EventReviewRound    = "review_round"
)

const WorkerHost = "host"

type ACPAttempt struct {
	Continuation      string `json:"continuation,omitempty"`
	AttemptID         string `json:"attempt_id,omitempty"`
	SessionID         string `json:"session_id,omitempty"`
	TurnID            string `json:"turn_id,omitempty"`
	Version           string `json:"version,omitempty"`
	Effort            string `json:"effort,omitempty"`
	SkillDigest       string `json:"skill_digest,omitempty"`
	PromptBytes       int    `json:"prompt_bytes"`
	Allowed           int    `json:"permissions_allowed"`
	Denied            int    `json:"permissions_denied"`
	ToolsCompleted    int    `json:"tools_completed"`
	ToolsFailed       int    `json:"tools_failed"`
	FailurePhase      string `json:"failure_phase,omitempty"`
	CachedReadTokens  *int64 `json:"cached_read_tokens,omitempty"`
	CachedWriteTokens *int64 `json:"cached_write_tokens,omitempty"`
	ThoughtTokens     *int64 `json:"thought_tokens,omitempty"`
	TotalTokens       *int64 `json:"total_tokens,omitempty"`
}

type CodexAttempt struct {
	AttemptID    string      `json:"attempt_id,omitempty"`
	ThreadID     string      `json:"thread_id,omitempty"`
	TurnID       string      `json:"turn_id,omitempty"`
	Version      string      `json:"version,omitempty"`
	Effort       string      `json:"effort,omitempty"`
	SkillDigest  string      `json:"skill_digest,omitempty"`
	PromptBytes  int         `json:"prompt_bytes"`
	FailurePhase string      `json:"failure_phase,omitempty"`
	Tools        []CodexTool `json:"tools,omitempty"`
	TotalTokens  *int64      `json:"total_tokens,omitempty"`
}

type CodexTool struct {
	Kind           string `json:"kind"`
	Started        int    `json:"started"`
	Completed      int    `json:"completed"`
	Failed         int    `json:"failed"`
	Declined       int    `json:"declined"`
	UnknownOutcome int    `json:"unknown_outcome,omitempty"`
}

func (a *CodexAttempt) Clone() *CodexAttempt {
	if a == nil {
		return nil
	}
	c := *a
	c.Tools = slices.Clone(a.Tools)
	c.TotalTokens = clonePtr(a.TotalTokens)
	return &c
}

type Step struct {
	Slot         int        `json:"slot,omitempty"`
	BlueprintID  string     `json:"blueprint_id,omitempty"`
	StageID      string     `json:"stage_id,omitempty"`
	WorkerID     string     `json:"worker_id,omitempty"`
	Attempt      int        `json:"attempt,omitempty"`
	Role         string     `json:"role,omitempty"`
	Provider     string     `json:"provider,omitempty"`
	Model        string     `json:"model,omitempty"`
	Round        int        `json:"round,omitempty"`
	StartedAt    *time.Time `json:"started_at,omitempty"`
	FinishedAt   *time.Time `json:"finished_at,omitempty"`
	DurationMS   int64      `json:"duration_ms"`
	WaitMS       int64      `json:"wait_ms,omitempty"`
	NumTurns     *int       `json:"num_turns,omitempty"`
	InputTokens  *int64     `json:"input_tokens,omitempty"`
	OutputTokens *int64     `json:"output_tokens,omitempty"`
	CostUSD      *float64   `json:"cost_usd,omitempty"`
	Status       string     `json:"status,omitempty"`
	LogFile      string     `json:"log_file,omitempty"`
	Summary      string     `json:"summary,omitempty"`

	CacheReadTokens  *int64 `json:"cache_read_tokens,omitempty"`
	CacheWriteTokens *int64 `json:"cache_write_tokens,omitempty"`
	ReasoningTokens  *int64 `json:"reasoning_tokens,omitempty"`

	CommandTime *runner.CommandTime `json:"command_time,omitempty"`

	OccurrenceID string `json:"occurrence_id,omitempty"`
	ExecutionID  string `json:"execution_id,omitempty"`
	RetryCause   string `json:"retry_cause,omitempty"`

	Transport string        `json:"transport,omitempty"`
	ACP       *ACPAttempt   `json:"acp,omitempty"`
	Codex     *CodexAttempt `json:"codex,omitempty"`

	Settings *AgentSettings `json:"settings,omitempty"`
}

type AgentSettings struct {
	Model  string `json:"model,omitempty"`
	Effort string `json:"effort,omitempty"`
}

func (s *AgentSettings) Clone() *AgentSettings {
	return clonePtr(s)
}

type SlotTransition struct {
	Time time.Time `json:"ts"`
	Slot int       `json:"slot"`
}

type RunSummary struct {
	SchemaVersion int        `json:"schema_version"`
	RunID         string     `json:"run_id"`
	Repository    string     `json:"repository,omitempty"`
	Kind          string     `json:"kind,omitempty"`
	IssueNumber   int        `json:"issue_number,omitempty"`
	IssueTitle    string     `json:"issue_title,omitempty"`
	ArchiveChange string     `json:"archive_change,omitempty"`
	Milestone     string     `json:"milestone,omitempty"`
	Slot          int        `json:"slot,omitempty"`
	BlueprintID   string     `json:"blueprint_id,omitempty"`
	Branch        string     `json:"branch,omitempty"`
	PRURL         string     `json:"pr_url,omitempty"`
	Stage         Stage      `json:"stage,omitempty"`
	Status        Status     `json:"status,omitempty"`
	StartedAt     time.Time  `json:"started_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
	FinishedAt    *time.Time `json:"finished_at,omitempty"`
	DurationMS    int64      `json:"duration_ms,omitempty"`
	Summary       string     `json:"summary,omitempty"`
	ProgressNote  string     `json:"progress_note,omitempty"`
	CurrentTurn   int        `json:"current_turn,omitempty"`
	Steps         []Step     `json:"steps,omitempty"`
	ActiveStep    *Step      `json:"active_step,omitempty"`

	SlotTransitions []SlotTransition `json:"slot_transitions,omitempty"`

	CycleID         string   `json:"cycle_id,omitempty"`
	RunSequence     int      `json:"run_sequence,omitempty"`
	Revision        uint64   `json:"revision,omitempty"`
	MilestoneNumber int      `json:"milestone_number,omitempty"`
	FeatureNumber   int      `json:"feature_number,omitempty"`
	ArchiveChanges  []string `json:"archive_changes,omitempty"`

	FailureCause       string              `json:"failure_cause,omitempty"`
	FailureStage       Stage               `json:"failure_stage,omitempty"`
	RetryCause         string              `json:"retry_cause,omitempty"`
	RetryStage         Stage               `json:"retry_stage,omitempty"`
	DeliveryMilestones []DeliveryMilestone `json:"delivery_milestones,omitempty"`
	Phases             *RunPhases          `json:"phases,omitempty"`

	StageTransitions []StageTransition `json:"stage_transitions,omitempty"`
	CIObservations   []CIObservation   `json:"ci_observations,omitempty"`
	ChangeSizes      []ChangeSize      `json:"change_sizes,omitempty"`
	ReviewRounds     []ReviewRound     `json:"review_rounds,omitempty"`

	Delivery  *DeliveryEvidence `json:"delivery,omitempty"`
	PRClosure *DeliveryEvidence `json:"pr_closure,omitempty"`

	ArchiveComparison *ArchiveComparison `json:"archive_comparison,omitempty"`
}

func nextRevision(stored, proposed uint64) uint64 {
	base := max(stored, proposed)
	if base == math.MaxUint64 {
		return base
	}
	return base + 1
}

func (r *RunSummary) CurrentSlot() int {
	if len(r.SlotTransitions) == 0 {
		return r.Slot
	}
	return r.SlotTransitions[len(r.SlotTransitions)-1].Slot
}

func (r *RunSummary) SlotReleased() bool {
	return len(r.SlotTransitions) > 0 && r.CurrentSlot() == 0
}

func (r *RunSummary) WaitingSince() time.Time {
	if !r.SlotReleased() {
		return time.Time{}
	}
	return r.SlotTransitions[len(r.SlotTransitions)-1].Time
}

func (r *RunSummary) Finished() bool {
	switch r.Status {
	case StatusRunning:
		return false
	case "":
		return r.FinishedAt != nil
	default:
		return true
	}
}

func (r *RunSummary) NextAttempt(stageID string) int {
	next := 1
	steps := r.Steps
	if r.ActiveStep != nil {
		steps = append(slices.Clip(steps), *r.ActiveStep)
	}
	for _, s := range steps {
		if stageID != "" && s.StageID == stageID && s.Attempt >= next {
			next = s.Attempt + 1
		}
	}
	return next
}

type Event struct {
	Time        time.Time         `json:"ts"`
	RunID       string            `json:"run_id"`
	Type        string            `json:"type"`
	Slot        int               `json:"slot,omitempty"`
	Stage       Stage             `json:"stage,omitempty"`
	Status      Status            `json:"status,omitempty"`
	BlueprintID string            `json:"blueprint_id,omitempty"`
	StageID     string            `json:"stage_id,omitempty"`
	WorkerID    string            `json:"worker_id,omitempty"`
	Attempt     int               `json:"attempt,omitempty"`
	Note        string            `json:"note,omitempty"`
	Turn        int               `json:"turn,omitempty"`
	Step        *Step             `json:"step,omitempty"`
	Resume      *ResumeEvent      `json:"resume,omitempty"`
	Delivery    *DeliveryEvidence `json:"delivery,omitempty"`

	Milestone  *DeliveryMilestone `json:"milestone,omitempty"`
	CI         *CIObservation     `json:"ci,omitempty"`
	ChangeSize *ChangeSize        `json:"change_size,omitempty"`

	ReviewRound *ReviewRound `json:"review_round,omitempty"`
}

type ResumeEvent struct {
	RequestID string `json:"request_id"`
	PR        int    `json:"pr"`
	HeadSHA   string `json:"head_sha"`
	Step      string `json:"step"`
	Round     int    `json:"round"`
	Reason    string `json:"reason"`
}
