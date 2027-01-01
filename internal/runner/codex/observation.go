package codex

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"slices"
	"time"

	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
)

const (
	phaseLaunch     = "launch"
	phaseThread     = "thread"
	phaseInventory  = "inventory"
	phaseTurn       = "turn"
	phaseShutdown   = "shutdown"
	phaseSubmission = "submission"

	otherTool      = "other"
	declinedStatus = "declined"
	startedState   = "started"
	finishedState  = "finished"
	progressTurn   = 1
)

var (
	toolKinds = map[string]bool{
		"commandExecution": true, "fileChange": true, mcpToolCallItem: true, "dynamicToolCall": true,
		"collabAgentToolCall": true, "webSearch": true, "imageView": true,
	}
	nonToolItems = map[string]bool{
		"userMessage": true, "agentMessage": true, "reasoning": true, "plan": true,
		"contextCompaction": true, "enteredReviewMode": true, "exitedReviewMode": true,
	}
	settingLabel = regexp.MustCompile(`^[a-zA-Z0-9._:+-]{1,128}$`)
)

type Report struct {
	Attempt store.CodexAttempt
	Metrics runner.Metrics
	Model   string
}

type toolItemState struct {
	kind string
	done bool
}

type recorder struct {
	report   Report
	role     string
	progress runner.ProgressFunc
	items    map[string]*toolItemState
}

func newRecorder(a Attempt, prompt string) *recorder {
	return &recorder{
		report:   Report{Attempt: store.CodexAttempt{FailurePhase: phaseLaunch, PromptBytes: len(prompt)}},
		role:     a.Scope.Role,
		progress: a.OnProgress,
		items:    make(map[string]*toolItemState),
	}
}

func Run(ctx context.Context, a Attempt, prompt string) (Turn, Report, error) {
	rec := newRecorder(a, prompt)
	s, err := openRecordedSession(ctx, a, rec)
	if err != nil {
		return Turn{}, rec.finish(nil, err), err
	}
	turn, err := s.runTurn(ctx, prompt)
	return turn, rec.finish(s.usage, err), err
}

func (r *recorder) phase(phase string) {
	r.report.Attempt.FailurePhase = phase
}

func (r *recorder) launched(attemptID, version string) {
	r.report.Attempt.AttemptID = attemptID
	r.report.Attempt.Version = label(version)
}

func (r *recorder) threadStarted(t Thread) {
	r.report.Attempt.ThreadID = correlationID(t.ID)
	r.report.Attempt.Effort = label(t.Effort)
	r.report.Model = label(t.Model)
}

func (r *recorder) turnStarted(id string) {
	r.report.Attempt.TurnID = correlationID(id)
}

func (r *recorder) itemStarted(item itemInfo) {
	kind, ok := toolKind(item.Type)
	if !ok {
		return
	}
	if _, seen := r.items[item.ID]; seen {
		return
	}
	r.items[item.ID] = &toolItemState{kind: kind}
	r.tool(kind).Started++
	r.emit(kind, startedState)
}

func (r *recorder) itemCompleted(item itemInfo) {
	state, ok := r.items[item.ID]
	if !ok || state.done {
		return
	}
	state.done = true
	tool, outcome := r.tool(state.kind), finishedState
	switch item.Status {
	case completedStatus:
		tool.Completed++
		outcome = completedStatus
	case failedStatus:
		tool.Failed++
		outcome = failedStatus
	case declinedStatus:
		tool.Declined++
		outcome = declinedStatus
	}
	r.emit(state.kind, outcome)
}

func (r *recorder) tool(kind string) *store.CodexTool {
	tools := r.report.Attempt.Tools
	i := slices.IndexFunc(tools, func(t store.CodexTool) bool { return t.Kind == kind })
	if i < 0 {
		r.report.Attempt.Tools = append(tools, store.CodexTool{Kind: kind})
		i = len(tools)
	}
	return &r.report.Attempt.Tools[i]
}

func (r *recorder) emit(kind, state string) {
	if r.progress != nil {
		r.progress(runner.Progress{Role: r.role, Provider: runner.ProviderCodex, Label: kind + " " + state, Turn: progressTurn, At: time.Now()})
	}
}

func (r *recorder) finish(usage *usageMeter, err error) Report {
	if usage != nil {
		r.report.Metrics = usage.metrics()
		r.report.Attempt.TotalTokens = usage.totalTokens()
	}
	if err == nil {
		r.report.Attempt.FailurePhase = ""
	}
	report := r.report
	report.Attempt = *r.report.Attempt.Clone()
	return report
}

func toolKind(itemType string) (string, bool) {
	switch {
	case toolKinds[itemType]:
		return itemType, true
	case nonToolItems[itemType]:
		return "", false
	}
	return otherTool, true
}

func label(s string) string {
	if settingLabel.MatchString(s) {
		return s
	}
	return ""
}

func correlationID(s string) string {
	if s == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}
