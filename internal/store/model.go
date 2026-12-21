package store

import "time"

// SchemaVersion is the run summary format written by this build. Summaries
// without a schema_version (or with a lower one) are read as legacy records:
// fields they do not carry stay at their zero value and are never invented.
const SchemaVersion = 1

// Built-in blueprint identifiers used before configurable workflows exist.
const (
	// BlueprintIssue identifies the built-in issue implementation workflow.
	BlueprintIssue = "builtin-issue"
	// BlueprintArchive identifies the built-in OpenSpec archive workflow.
	BlueprintArchive = "builtin-archive"
)

// Run kinds stored in RunSummary.Kind.
const (
	// KindIssue marks a run that implements a GitHub issue.
	KindIssue = "issue"
	// KindArchive marks a run that archives an OpenSpec change.
	KindArchive = "archive"
	// KindResume marks a run that continues a PR after explicit admission.
	KindResume = "resume"
)

// Stage is the lifecycle stage of a run.
type Stage string

// Lifecycle stages recorded for a run.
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

// Status is the outcome of a run.
type Status string

// Run statuses. Every status except StatusRunning is terminal.
const (
	StatusRunning     Status = "running"
	StatusSucceeded   Status = "succeeded"
	StatusFailed      Status = "failed"
	StatusEscalated   Status = "escalated"
	StatusInterrupted Status = "interrupted"
)

// Event types written to events.jsonl.
const (
	// EventStage records a lifecycle stage transition.
	EventStage = "stage"
	// EventProgress records live progress from a streaming harness.
	EventProgress = "progress"
	// EventStep records a finished coder, reviewer or host step.
	EventStep = "step"
	// EventInterrupted records that recovery flagged an unfinished run.
	EventInterrupted = "interrupted"
	// EventResumeAccepted records the local reservation of a requested resume.
	EventResumeAccepted = "resume_accepted"
	// EventResumeOutcome records the outcome of the review continuation.
	EventResumeOutcome = "resume_outcome"
)

// WorkerHost is the worker ID of steps performed by the factory itself, such
// as waiting for a merge, rather than by a harness invocation.
const WorkerHost = "host"

// ACPAttempt records bounded transport details for a single reviewer step.
type ACPAttempt struct {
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

// Step is the summary of one coder, reviewer or host coordinator invocation.
// Metrics a provider did not report stay nil so aggregates can distinguish
// unknown values from a measured zero.
type Step struct {
	BlueprintID string     `json:"blueprint_id,omitempty"`
	StageID     string     `json:"stage_id,omitempty"`
	WorkerID    string     `json:"worker_id,omitempty"`
	Attempt     int        `json:"attempt,omitempty"`
	Role        string     `json:"role,omitempty"`
	Provider    string     `json:"provider,omitempty"`
	Model       string     `json:"model,omitempty"`
	Round       int        `json:"round,omitempty"`
	StartedAt   *time.Time `json:"started_at,omitempty"`
	FinishedAt  *time.Time `json:"finished_at,omitempty"`
	DurationMS  int64      `json:"duration_ms"`
	// WaitMS is the time spent waiting for a paused provider before this
	// invocation started. It is kept apart from DurationMS, the active
	// execution time.
	WaitMS       int64    `json:"wait_ms,omitempty"`
	NumTurns     *int     `json:"num_turns,omitempty"`
	InputTokens  *int64   `json:"input_tokens,omitempty"`
	OutputTokens *int64   `json:"output_tokens,omitempty"`
	CostUSD      *float64 `json:"cost_usd,omitempty"`
	Status       string   `json:"status,omitempty"`
	// LogFile is the path of the raw transcript. Transcript content is never
	// copied into telemetry.
	LogFile string `json:"log_file,omitempty"`
	Summary string `json:"summary,omitempty"`

	Transport string      `json:"transport,omitempty"`
	ACP       *ACPAttempt `json:"acp,omitempty"`
}

// RunSummary is the versioned content of runs/<run-id>/run.json.
type RunSummary struct {
	SchemaVersion int        `json:"schema_version"`
	RunID         string     `json:"run_id"`
	Repository    string     `json:"repository,omitempty"`
	Kind          string     `json:"kind,omitempty"`
	IssueNumber   int        `json:"issue_number,omitempty"`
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
}

// Finished reports whether the run reached a terminal status. A legacy
// summary without a status counts as finished only if it has a finish time.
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

// NextAttempt returns the one-based attempt number for the next step with the
// given stage ID within this run. Steps without a stage ID are not counted.
func (r *RunSummary) NextAttempt(stageID string) int {
	next := 1
	for _, s := range r.Steps {
		if stageID != "" && s.StageID == stageID && s.Attempt >= next {
			next = s.Attempt + 1
		}
	}
	return next
}

// Event is one line of runs/<run-id>/events.jsonl.
type Event struct {
	Time        time.Time    `json:"ts"`
	RunID       string       `json:"run_id"`
	Type        string       `json:"type"`
	Stage       Stage        `json:"stage,omitempty"`
	Status      Status       `json:"status,omitempty"`
	BlueprintID string       `json:"blueprint_id,omitempty"`
	StageID     string       `json:"stage_id,omitempty"`
	WorkerID    string       `json:"worker_id,omitempty"`
	Attempt     int          `json:"attempt,omitempty"`
	Note        string       `json:"note,omitempty"`
	Turn        int          `json:"turn,omitempty"`
	Step        *Step        `json:"step,omitempty"`
	Resume      *ResumeEvent `json:"resume,omitempty"`
}

// ResumeEvent carries only validated identities and scheduler or executor
// codes. It contains no review evidence, filesystem paths or command output.
type ResumeEvent struct {
	RequestID string `json:"request_id"`
	PR        int    `json:"pr"`
	HeadSHA   string `json:"head_sha"`
	Step      string `json:"step"`
	Round     int    `json:"round"`
	Reason    string `json:"reason"`
}
