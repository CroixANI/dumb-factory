package codex

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"slices"
	"strings"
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

	otherTool            = "other"
	commandExecutionItem = "commandExecution"
	declinedStatus       = "declined"
	startedState         = "started"
	finishedState        = "finished"
	progressTurn         = 1
)

var (
	toolKinds = map[string]bool{
		commandExecutionItem: true, "fileChange": true, mcpToolCallItem: true, "dynamicToolCall": true,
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
	kind     string
	typeHash [sha256.Size]byte
	done     bool
}

type recorder struct {
	report   Report
	role     string
	progress runner.ProgressFunc
	observer func(Report)
	items    map[string]*toolItemState
	usage    *usageMeter
	now      func() time.Time
	commands *runner.CommandTimer
}

func newRecorder(a Attempt, prompt string) *recorder {
	return &recorder{
		report:   Report{Attempt: store.CodexAttempt{FailurePhase: phaseLaunch, SkillDigest: label(a.SkillDigest), PromptBytes: len(prompt)}},
		role:     a.Scope.Role,
		progress: a.OnProgress,
		observer: a.OnReport,
		items:    make(map[string]*toolItemState),
		now:      time.Now,
	}
}

func Run(ctx context.Context, a Attempt, prompt string) (Turn, Report, error) {
	rec := newRecorder(a, prompt)
	s, err := openRecordedSession(ctx, a, rec)
	if err != nil {
		return Turn{}, rec.finish(err), err
	}
	turn, err := s.runTurn(ctx, prompt)
	return turn, rec.finish(err), err
}

func (r *recorder) phase(phase string) {
	r.report.Attempt.FailurePhase = phase
	r.publish()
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
	r.commands = runner.NewCommandTimer()
	r.publish()
}

func (r *recorder) itemStarted(item itemInfo, at time.Time) {
	kind, ok := toolKind(item.Type)
	if !ok {
		return
	}
	if _, seen := r.items[item.ID]; seen {
		r.rejectedItem(&item)
		return
	}
	r.items[item.ID] = &toolItemState{kind: kind, typeHash: sha256.Sum256([]byte(item.Type))}
	if kind == commandExecutionItem && r.commands != nil {
		r.commands.Start(item.ID, jsonString(item.Command), at)
	}
	r.tool(kind).Started++
	r.emit(kind, startedState, at)
}

func (r *recorder) itemCompleted(item itemInfo, at time.Time) {
	state, ok := r.items[item.ID]
	if !ok || state.done {
		r.rejectedItem(&item)
		return
	}
	if state.typeHash != sha256.Sum256([]byte(item.Type)) {
		if state.kind == commandExecutionItem || item.Type == commandExecutionItem {
			r.rejectedItem(nil)
		}
		return
	}
	state.done = true
	if state.kind == commandExecutionItem && r.commands != nil {
		r.commands.End(item.ID, at)
	}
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
	default:
		tool.UnknownOutcome++
	}
	r.emit(state.kind, outcome, at)
}

func (r *recorder) rejectedItem(item *itemInfo) {
	if r.commands == nil {
		return
	}
	if item != nil && strings.TrimSpace(item.Type) != "" && item.Type != commandExecutionItem {
		return
	}
	r.commands.MarkPartial()
	r.publish()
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

func (r *recorder) emit(kind, state string, at time.Time) {
	if r.progress != nil {
		r.progress(runner.Progress{Role: r.role, Provider: runner.ProviderCodex, Label: kind + " " + state, Turn: progressTurn, At: at})
	}
	r.publish()
}

func (r *recorder) publish() {
	if r.observer != nil {
		r.observer(r.snapshot())
	}
}

func (r *recorder) snapshot() Report {
	report := r.report
	if r.usage != nil {
		report.Metrics = r.usage.metrics()
		report.Attempt.TotalTokens = r.usage.totalTokens()
	}
	if r.commands != nil {
		report.Metrics.CommandTime = r.commands.Measured()
	}
	report.Attempt = *report.Attempt.Clone()
	return report
}

func (r *recorder) finish(err error) Report {
	if err == nil {
		r.report.Attempt.FailurePhase = ""
	}
	return r.snapshot()
}

func jsonString(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return ""
	}
	return s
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
