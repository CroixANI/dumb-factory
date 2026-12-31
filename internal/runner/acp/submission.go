package acp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strconv"

	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
)

type turnGate interface {
	record(Attempt, toolCall) bool
	update(context.Context, toolUpdate) error
	finish(error) error
}

func outsideCheckout(dir, runtimeRoot string) error {
	if !filepath.IsAbs(dir) {
		return errors.New("invalid ACP checkout")
	}
	checkout, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return err
	}
	rel, err := filepath.Rel(checkout, runtimeRoot)
	if err == nil && (rel == "." || filepath.IsLocal(rel)) {
		return errors.New("ACP submission directory inside checkout")
	}
	return nil
}

func newSubmissionServer(runtimeRoot string, scope store.AttemptScope) (*store.Attempt, MCPServer, error) {
	executable, err := os.Executable()
	if err != nil {
		return nil, MCPServer{}, err
	}
	attempt, err := store.NewAttempt(runtimeRoot, scope)
	if err != nil {
		return nil, MCPServer{}, fmt.Errorf("allocate ACP submission: %w", err)
	}
	args := submissionArgs(scope)
	name := "review-"
	if scope.Edit {
		name = "coder-"
	}
	return attempt, MCPServer{
		Name: name + attempt.ID(), Command: executable, Env: []EnvVar{},
		Args: append(args, "--attempt", attempt.ID(), "--attempt-dir", attempt.Dir()),
	}, nil
}

func submissionArgs(scope store.AttemptScope) []string {
	args := []string{"mcp", "--repo", scope.Repository, "--issue", strconv.Itoa(scope.Issue), "--run", scope.Run, "--role", scope.Role}
	if scope.Edit {
		return append(args, "--edit")
	}
	return append(args, "--round", strconv.Itoa(scope.Round), "--base", scope.Base, "--head", scope.Head)
}

type submissionGate struct {
	attempt   *store.Attempt
	tool      runner.SubmissionTool
	expected  runner.Submission
	submitID  string
	confirmed bool
	rejected  error
}

func (g *submissionGate) authorize(call toolCall) bool {
	var input struct{ Arguments json.RawMessage }
	if g.submitID != "" || json.Unmarshal(call.RawInput, &input) != nil {
		return false
	}
	tool := g.tool
	if tool == runner.TurnSubmissionTool() {
		id, result, err := runner.TurnSubmission(input.Arguments)
		if err != nil || id != g.attempt.ID() {
			return false
		}
		input.Arguments, tool = result, runner.EditSubmissionTool()
	}
	sub, err := tool.Parse(tool.Name(), input.Arguments)
	if err != nil {
		g.rejected = err
		return false
	}
	if _, err := g.attempt.CheckPublished(); !errors.Is(err, os.ErrNotExist) {
		return false
	}
	g.submitID, g.expected = call.ToolCallID, sub
	return true
}

func (g *submissionGate) matches(sub runner.Submission) bool {
	return g.submitID != "" && reflect.DeepEqual(sub, g.expected)
}

func (g *submissionGate) complete(status string) error {
	if status == "failed" {
		return errors.New("ACP submission failed")
	}
	if g.confirmed {
		return errors.New("duplicate ACP submission completion")
	}
	sub, err := g.attempt.CheckPublished()
	if err != nil {
		return fmt.Errorf("missing or invalid submission at tool completion: %w", err)
	}
	if !g.matches(sub) {
		return errors.New("ACP submission does not match the authorized result")
	}
	g.confirmed = true
	return nil
}
