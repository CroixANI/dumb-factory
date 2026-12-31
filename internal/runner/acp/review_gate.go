package acp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"dumb-factory/internal/runner"
)

type Read struct{ From, To, Path string }

type reviewGate struct {
	submissionGate
	inventory    Inventory
	hasInventory bool
	missing      map[Read]bool
	calls        map[string]Read
}

func (g *reviewGate) record(a Attempt, call toolCall) bool {
	id := call.ToolCallID
	if _, reused := g.calls[id]; reused || len(g.calls) >= 4096 || len(id) > 256 {
		return false
	}
	var read Read
	switch call.Kind {
	case "read":
		var input struct{ Path string }
		if json.Unmarshal(call.RawInput, &input) != nil {
			return false
		}
		read = Read{To: a.Head, Path: input.Path}
	case "execute":
		var input struct{ Argv []string }
		if json.Unmarshal(call.RawInput, &input) != nil {
			return false
		}
		args := input.Argv[len(gitReadPrefix):]
		switch args[0] {
		case "diff":
			if args[1] != "--name-only" {
				read = Read{a.MergeBase, a.Head, args[8]}
			}
		case "show":
			rev, path, _ := strings.Cut(args[3], ":")
			read = Read{To: rev, Path: path}
		}
	case "other":
		if !g.authorize(call) {
			return false
		}
	}
	if !g.missing[read] {
		read = Read{}
	}
	g.calls[id] = read
	return true
}

type toolUpdate struct {
	settings
	Name                              string
	RawOutput                         json.RawMessage
	CurrentModeID                     string
	Usage                             usage
	Cost                              cost
	SessionUpdate, ToolCallID, Status string
	Content                           json.RawMessage
}

func (g *reviewGate) update(ctx context.Context, u toolUpdate) error {
	if u.Status != "completed" && u.Status != "failed" {
		return nil
	}
	read := g.calls[u.ToolCallID]
	if u.ToolCallID != "" && u.ToolCallID == g.submitID {
		return g.complete(u.Status)
	}
	if read.Path == "" {
		return nil
	}
	g.calls[u.ToolCallID] = Read{}
	if u.Status != "completed" || g.expected.Review != nil || !g.missing[read] {
		return nil
	}
	var blocks []struct {
		Type    string
		Content struct {
			Type string
			Text *string
		}
	}
	if json.Unmarshal(u.Content, &blocks) == nil && len(blocks) == 1 && blocks[0].Type == "content" &&
		blocks[0].Content.Type == "text" && blocks[0].Content.Text != nil {
		if text, ok := u.inspectionOutput(*blocks[0].Content.Text); ok && g.inventory.MatchesOutput(ctx, read, text) {
			delete(g.missing, read)
		}
	}
	return nil
}

func (u toolUpdate) inspectionOutput(text string) (string, bool) {
	if u.Name == "" && u.RawOutput == nil {
		return text, true
	}
	var raw struct {
		Output   string
		ExitCode *int `json:"exit_code"`
	}
	if u.Name != "run_command" || json.Unmarshal(u.RawOutput, &raw) != nil || raw.ExitCode == nil || *raw.ExitCode != 0 || raw.Output != text {
		return "", false
	}
	body, ok := strings.CutPrefix(text, "Command exited with code 0.\n\nCommand output:\n")
	return strings.ReplaceAll(body, "\r\n", "\n"), ok
}

func (g *reviewGate) finish(err error) error {
	if g.rejected != nil && errors.Is(err, errDenied) {
		return &runner.RejectedAnswerError{Err: fmt.Errorf("%w: invalid review submission: %w", err, g.rejected)}
	}
	if err != nil {
		return err
	}
	if !g.confirmed {
		return errors.New("missing completed ACP submission at end_turn")
	}
	if g.expected.Review.Verdict == runner.VerdictApprove && (!g.hasInventory || len(g.missing) != 0) {
		return errors.New("incomplete ACP inspection")
	}
	return nil
}
