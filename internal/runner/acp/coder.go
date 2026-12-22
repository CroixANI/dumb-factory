package acp

import (
	"context"
	"errors"
	"fmt"

	"dumb-factory/internal/prompts"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
)

func CodeMeasured(ctx context.Context, runtimeRoot string, scope store.AttemptScope, a Attempt, launch Launcher, begin runner.BeginEdits) (*runner.CoderResult, Report, error) {
	report := Report{Attempt: store.ACPAttempt{FailurePhase: "prepare", Continuation: "fresh", SkillDigest: metricLabel(a.SkillDigest)}}
	if err := ctx.Err(); err != nil {
		return nil, report, err
	}
	if scope.Role != "coder" || !scope.Edit || begin == nil {
		return nil, report, errors.New("missing ACP host edit scope")
	}
	if err := outsideCheckout(a.Dir, runtimeRoot); err != nil {
		return nil, report, err
	}
	if err := coderPolicy.validateAssignment(a.Assignment); err != nil {
		return nil, report, err
	}
	_, info, err := coderCheckout(a.Dir)
	if err != nil {
		return nil, report, err
	}
	a.verifiedDir = info
	attempt, server, err := newSubmissionServer(runtimeRoot, scope)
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
	a.Server = server
	a.Assignment = prompts.ACPCoder(server.Name, prompts.HostCommit(branch, a.Assignment))
	report.Attempt.PromptBytes = len(a.Assignment)
	err = run(ctx, a, coderPolicy, launch, &gate, &report)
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
