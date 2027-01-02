package codex

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"strings"

	"dumb-factory/internal/mcp"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
)

const (
	mcpToolCallItem     = "mcpToolCall"
	summaryView         = "summary"
	approvalRefusalText = "requires approval"
)

var (
	errSubmission     = errors.New("unverified Codex App Server submission")
	errUnassignedTool = errors.New("tool call outside the Codex App Server attempt")

	mcpErrorCode = regexp.MustCompile(`Mcp error: (-[0-9]{1,10}):`)
)

type toolCallContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type toolCallError struct {
	Message string `json:"message"`
}

type toolCallResult struct {
	Content []toolCallContent `json:"content"`
	IsError *bool             `json:"isError"`
}

type submissionGate struct {
	attempt   *store.Attempt
	server    string
	tool      runner.SubmissionTool
	item      *itemInfo
	expected  runner.Submission
	confirmed bool
}

func newSubmissionGate(attempt *store.Attempt) *submissionGate {
	return &submissionGate{attempt: attempt, server: serverName(attempt), tool: attempt.Tool()}
}

func (g *submissionGate) start(item itemInfo) error {
	if item.Type != mcpToolCallItem {
		return nil
	}
	if item.Server != g.server || item.Tool != g.tool.Name() {
		return errUnassignedTool
	}
	if g.item != nil {
		return fmt.Errorf("%w: repeated submission", errSubmission)
	}
	if item.Status != inProgressStatus || !isNull(item.Error) || !isNull(item.Result) {
		return fmt.Errorf("%w: submission start", errSubmission)
	}
	expected, err := g.tool.Parse(g.tool.Name(), item.Arguments)
	if err != nil {
		return fmt.Errorf("%w: invalid arguments", errSubmission)
	}
	g.item, g.expected = &item, expected
	return nil
}

func (g *submissionGate) complete(item itemInfo) error {
	if g.item == nil || item.ID != g.item.ID {
		if item.Type == mcpToolCallItem {
			return fmt.Errorf("%w: unmatched tool call", errSubmission)
		}
		return nil
	}
	if err := g.verify(item); err != nil {
		return err
	}
	published, err := g.attempt.CheckPublished()
	if err != nil {
		return fmt.Errorf("%w: missing or invalid published result: %w", errSubmission, err)
	}
	if !reflect.DeepEqual(published, g.expected) {
		return fmt.Errorf("%w: published result differs from the tool call", errSubmission)
	}
	g.confirmed = true
	return nil
}

func (g *submissionGate) verify(item itemInfo) error {
	if item.Type != g.item.Type || item.Server != g.item.Server || item.Tool != g.item.Tool || !sameJSON(item.Arguments, g.item.Arguments) {
		return fmt.Errorf("%w: changed tool call", errSubmission)
	}
	if problem := toolCallProblem(item); problem != "" {
		return fmt.Errorf("%w: failed tool call: %s", errSubmission, problem)
	}
	return nil
}

func toolCallProblem(item itemInfo) string {
	var result toolCallResult
	readable := isObject(item.Result) && json.Unmarshal(item.Result, &result) == nil
	switch {
	case !isNull(item.Error):
		return callErrorCategory(item.Error)
	case item.Status == failedStatus && readable && result.says(mcp.SubmissionRejected):
		return "submission rejected by the MCP server"
	case item.Status != completedStatus:
		return "no successful completion status"
	case !readable || result.failed() || !result.says(mcp.SubmissionAccepted):
		return "unexpected acknowledgement"
	}
	return ""
}

func (r toolCallResult) failed() bool {
	return r.IsError != nil && *r.IsError
}

func (r toolCallResult) says(text string) bool {
	return len(r.Content) == 1 && r.Content[0] == toolCallContent{Type: mcp.TextContent, Text: text}
}

func callErrorCategory(raw json.RawMessage) string {
	var failure toolCallError
	if json.Unmarshal(raw, &failure) != nil {
		return "unclassified call error"
	}
	if strings.Contains(failure.Message, approvalRefusalText) {
		return "approval required"
	}
	if match := mcpErrorCode.FindStringSubmatch(failure.Message); match != nil {
		return "MCP error " + match[1]
	}
	return "unclassified call error"
}

func (g *submissionGate) finish(turn turnInfo) error {
	switch {
	case g.item == nil:
		return fmt.Errorf("%w: missing submission", errSubmission)
	case !g.confirmed:
		return fmt.Errorf("%w: unfinished submission", errSubmission)
	}
	return g.reconcile(turn)
}

func (g *submissionGate) reconcile(turn turnInfo) error {
	var items []itemInfo
	if json.Unmarshal(turn.Items, &items) != nil {
		return errMalformed
	}
	reported := false
	for _, item := range items {
		switch {
		case !item.hasIdentity():
			return errMalformed
		case item.ID == g.item.ID && reported:
			return fmt.Errorf("%w: repeated submission in the completed turn", errSubmission)
		case item.ID == g.item.ID:
			if err := g.verify(item); err != nil {
				return err
			}
			reported = true
		case item.Type == mcpToolCallItem:
			return fmt.Errorf("%w: additional tool call in the completed turn", errSubmission)
		}
	}
	if len(items) > 0 && !reported && turn.ItemsView != summaryView {
		return fmt.Errorf("%w: completed turn omits the submission", errSubmission)
	}
	return nil
}

func (g *submissionGate) consume() (runner.Submission, error) {
	submission, err := g.attempt.Consume()
	if err != nil {
		return runner.Submission{}, fmt.Errorf("consume Codex submission: %w", err)
	}
	if !g.confirmed || !reflect.DeepEqual(submission, g.expected) {
		return runner.Submission{}, fmt.Errorf("%w: changed after the turn", errSubmission)
	}
	return submission, nil
}

func isNull(raw json.RawMessage) bool {
	return len(raw) == 0 || string(raw) == "null"
}
