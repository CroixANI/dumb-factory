package acp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"

	"dumb-factory/internal/launch"
	"dumb-factory/internal/prompts"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/shutdown"
	"dumb-factory/internal/store"
)

var ErrCoderDisconnected = errors.New("retained ACP coder disconnected")

type CoderSession struct {
	root     string
	scope    store.AttemptScope
	settings Attempt
	launch   Launcher
	dir      string
	live     *session
	closed   bool
}

func NewCoderSession(root string, scope store.AttemptScope, settings Attempt, launch Launcher) *CoderSession {
	return &CoderSession{root: root, scope: scope, settings: settings, launch: launch}
}

func (s *CoderSession) Close() error {
	if s.closed {
		return nil
	}
	s.closed = true
	var err error
	if s.live != nil {
		err = s.live.close()
	}
	if s.dir != "" {
		err = errors.Join(err, os.Remove(s.dir))
	}
	return err
}

func (s *CoderSession) Code(ctx context.Context, prompt string, begin runner.BeginEdits) (*runner.CoderResult, Report, error) {
	result, report, err := s.codeMeasured(ctx, prompt, begin, true)
	if err != nil || result.Status != "success" {
		err = errors.Join(err, s.Close())
	}
	return result, report, err
}

func CodeMeasured(ctx context.Context, runtimeRoot string, scope store.AttemptScope, a Attempt, launch Launcher, begin runner.BeginEdits) (*runner.CoderResult, Report, error) {
	return NewCoderSession(runtimeRoot, scope, a, launch).codeMeasured(ctx, a.Assignment, begin, false)
}

func (s *CoderSession) codeMeasured(ctx context.Context, prompt string, begin runner.BeginEdits, retain bool) (*runner.CoderResult, Report, error) {
	a := s.settings
	a.Assignment = prompt
	report := Report{Attempt: store.ACPAttempt{FailurePhase: "prepare", Continuation: "fresh", SkillDigest: metricLabel(a.SkillDigest)}}
	if err := ctx.Err(); err != nil {
		return nil, report, err
	}
	if err := shutdown.Admit(ctx); err != nil {
		return nil, report, err
	}
	if s.closed {
		return nil, report, errSessionClosed
	}
	if s.scope.Role != "coder" || !s.scope.Edit || begin == nil {
		return nil, report, errors.New("missing ACP host edit scope")
	}
	if err := outsideCheckout(a.Dir, s.root); err != nil {
		return nil, report, err
	}
	if err := coderPolicy.validateAssignment(a.Assignment); err != nil {
		return nil, report, err
	}
	canonical, info, err := coderCheckout(a.Dir)
	if err != nil {
		return nil, report, err
	}
	a.verifiedDir = info
	if s.live != nil && (s.live.client.Dir != canonical || !os.SameFile(info, s.live.client.checkout)) {
		return nil, report, errors.New("retained coder worktree changed")
	}
	attempt, server, err := s.submissionServer(retain)
	if err != nil {
		return nil, report, err
	}
	report.Attempt.AttemptID = attempt.ID()
	gate := coderGate{submissionGate: submissionGate{attempt: attempt, tool: runner.EditSubmissionTool()}, calls: make(map[string]bool)}
	branch, commit, err := begin(ctx, a.Dir)
	if err != nil {
		return nil, report, errors.Join(fmt.Errorf("prepare host commit: %w", err), gate.cleanup())
	}
	if branch == "" || commit == nil {
		return nil, report, errors.Join(errors.New("missing host commit target"), gate.cleanup())
	}
	turnID := ""
	if retain {
		turnID = attempt.ID()
		gate.tool = runner.TurnSubmissionTool()
	}
	a.Server = server
	a.Assignment = prompts.ACPCoder(server.Name, turnID, prompts.HostCommit(branch, a.Assignment, a.HostChecks))
	report.Attempt.PromptBytes = len(a.Assignment)
	if retain {
		err = s.prompt(ctx, a, &gate, &report)
	} else {
		err = run(ctx, a, coderPolicy, s.launch, &gate, &report)
	}
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	if err != nil {
		return nil, report, errors.Join(err, gate.cleanup())
	}
	report.Attempt.FailurePhase = "commit"
	result := gate.expected.Coder
	if err := result.CommitEdits(ctx, branch, commit); err != nil {
		return nil, report, err
	}
	result.Metrics = report.Metrics
	report.Attempt.FailurePhase = ""
	return result, report, nil
}

func (s *CoderSession) submissionServer(retain bool) (*store.Attempt, MCPServer, error) {
	if !retain {
		return newSubmissionServer(s.root, s.scope)
	}
	if s.dir == "" {
		dir, err := store.NewCoderSessionDir(s.root)
		if err != nil {
			return nil, MCPServer{}, err
		}
		s.dir = dir
	}
	attempt, server, err := newSubmissionServer(s.dir, s.scope)
	if err != nil {
		return nil, MCPServer{}, err
	}
	server.Name = filepath.Base(s.dir)
	server.Args = append(submissionArgs(s.scope), "--coder-session-dir", s.dir)
	return attempt, server, nil
}

func (s *CoderSession) prompt(ctx context.Context, a Attempt, gate *coderGate, report *Report) error {
	if s.live == nil {
		live, err := openSession(ctx, a, coderPolicy, s.launch, report)
		if err != nil {
			return err
		}
		s.live = live
		return live.prompt(ctx, a.Assignment, gate, report)
	}
	report.Attempt.Continuation = "reused"
	err := s.live.promptAdmitted(ctx, a.Assignment, gate, report, func(submit func() error) error { return launch.Admit(ctx, submit) })
	var exit *exec.ExitError
	if errors.Is(err, io.EOF) || errors.Is(err, errSessionClosed) || errors.As(err, &exit) {
		return errors.Join(ErrCoderDisconnected, err)
	}
	return err
}

type coderGate struct {
	submissionGate
	calls map[string]bool
}

func (g *coderGate) record(_ Attempt, call toolCall) bool {
	id := call.ToolCallID
	if g.submitID != "" || g.calls[id] || len(id) > 256 || len(g.calls) >= 4096 {
		return false
	}
	g.calls[id] = true
	return call.Kind != "other" || g.authorize(call)
}

func (g *coderGate) update(_ context.Context, u toolUpdate) error {
	if g.attempt != nil && g.submitID != "" && u.ToolCallID == g.submitID && (u.Status == "completed" || u.Status == "failed") {
		return g.complete(u.Status)
	}
	return nil
}

func (g *coderGate) cleanup() error {
	if g.attempt == nil {
		return nil
	}
	err := g.attempt.Cleanup()
	g.attempt = nil
	return err
}

func (g *coderGate) finish(err error) error {
	if err != nil {
		return errors.Join(err, g.cleanup())
	}
	if !g.confirmed {
		return errors.Join(errors.New("missing completed ACP submission at end_turn"), g.cleanup())
	}
	sub, err := g.attempt.Consume()
	g.attempt = nil
	if err != nil {
		return fmt.Errorf("consume coder submission: %w", err)
	}
	if !g.matches(sub) {
		return errors.New("ACP coder submission changed")
	}
	return nil
}
