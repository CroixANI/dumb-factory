package codex

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"

	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
)

const mcpToolCallItem = "mcpToolCall"

var (
	errSubmission     = errors.New("unverified Codex App Server submission")
	errUnassignedTool = errors.New("Codex App Server tool call outside the attempt")
)

type toolCallResult struct {
	IsError *bool `json:"isError"`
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
	if item.Status != inProgressStatus {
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
	if item.Type != g.item.Type || item.Server != g.item.Server || item.Tool != g.item.Tool || !sameJSON(item.Arguments, g.item.Arguments) {
		return fmt.Errorf("%w: changed tool call", errSubmission)
	}
	if item.Status != completedStatus || !isNull(item.Error) || !successfulResult(item.Result) {
		return fmt.Errorf("%w: failed tool call", errSubmission)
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

func (g *submissionGate) finish() error {
	switch {
	case g.item == nil:
		return fmt.Errorf("%w: missing submission", errSubmission)
	case !g.confirmed:
		return fmt.Errorf("%w: unfinished submission", errSubmission)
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

func successfulResult(raw json.RawMessage) bool {
	var result toolCallResult
	return isObject(raw) && json.Unmarshal(raw, &result) == nil && (result.IsError == nil || !*result.IsError)
}

func isNull(raw json.RawMessage) bool {
	return len(raw) == 0 || string(raw) == "null"
}
