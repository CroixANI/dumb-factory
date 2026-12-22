package acp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
)

// Read identifies a complete pinned blob (empty From) or a complete per-file diff.
type Read struct{ From, To, Path string }

type reviewGate struct {
	attempt      *store.Attempt
	expected     *runner.ReviewResult
	submitID     string
	confirmed    bool
	inventory    Inventory
	hasInventory bool
	missing      map[Read]bool
	calls        map[string]Read
}

// record receives only operations whose identity and arguments passed permission checks.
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
		if u.Status == "failed" {
			return errors.New("ACP submission failed")
		}
		return g.confirm()
	}
	if read.Path == "" {
		return nil
	}
	g.calls[u.ToolCallID] = Read{} // A terminal update can only be used once.
	if u.Status != "completed" || g.expected != nil || !g.missing[read] {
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

// Antigravity 1.6.1 wraps Git output in a terminal transcript. Strip only
// the known success envelope and one level of terminal newline conversion.
// The inventory must still match every byte of the pinned output.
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

func (g *reviewGate) authorize(call toolCall) bool {
	var input struct{ Arguments json.RawMessage }
	if g.expected != nil || json.Unmarshal(call.RawInput, &input) != nil {
		return false
	}
	tool, err := runner.SubmissionToolForRole("reviewer")
	if err != nil {
		return false
	}
	s, err := tool.Parse(tool.Name(), input.Arguments)
	if err != nil {
		return false
	}
	// A matching result must originate after this one-time grant.
	if _, err := g.attempt.CheckPublished(); !errors.Is(err, os.ErrNotExist) {
		return false
	}
	g.submitID = call.ToolCallID
	g.expected = s.Review
	return true
}

func (g *reviewGate) matches(result *runner.ReviewResult) bool {
	return g.expected != nil && result != nil && g.expected.Verdict == result.Verdict && g.expected.Summary == result.Summary && slices.Equal(g.expected.Comments, result.Comments)
}

func (g *reviewGate) confirm() error {
	if g.confirmed {
		return errors.New("duplicate ACP submission completion")
	}
	sub, err := g.attempt.CheckPublished()
	if err != nil {
		return fmt.Errorf("missing or invalid submission at tool completion: %w", err)
	}
	if !g.matches(sub.Review) {
		return errors.New("ACP submission does not match the authorized verdict")
	}
	g.confirmed = true
	return nil
}

func (g *reviewGate) endTurn() error {
	if !g.confirmed {
		return errors.New("missing completed ACP submission at end_turn")
	}
	if g.expected.Verdict == runner.VerdictApprove && (!g.hasInventory || len(g.missing) != 0) {
		return errors.New("incomplete ACP inspection")
	}
	return nil
}
