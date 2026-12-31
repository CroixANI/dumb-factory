package acp

import (
	"context"
	"errors"
	"fmt"

	"dumb-factory/internal/runner"
	"dumb-factory/internal/shutdown"
	"dumb-factory/internal/store"
)

type Inventory interface {
	RequiredReads() []Read
	MatchesOutput(context.Context, Read, string) bool
	Verify(context.Context, store.AttemptScope, Attempt) error
}

func Review(ctx context.Context, runtimeRoot string, scope store.AttemptScope, a Attempt, launch Launcher, inventory Inventory) (*runner.ReviewResult, error) {
	result, _, err := ReviewMeasured(ctx, runtimeRoot, scope, a, launch, inventory)
	return result, err
}

func ReviewMeasured(ctx context.Context, runtimeRoot string, scope store.AttemptScope, a Attempt, launch Launcher, inventory Inventory) (*runner.ReviewResult, Report, error) {
	report := Report{Attempt: store.ACPAttempt{FailurePhase: "prepare", PromptBytes: len(a.Assignment), SkillDigest: metricLabel(a.SkillDigest)}}
	result, err := review(ctx, runtimeRoot, scope, a, launch, inventory, &report)
	if err == nil {
		report.Attempt.FailurePhase = ""
		result.Metrics = report.Metrics
	}
	return result, report, err
}

func review(ctx context.Context, runtimeRoot string, scope store.AttemptScope, a Attempt, launch Launcher, inventory Inventory, report *Report) (*runner.ReviewResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := shutdown.Admit(ctx); err != nil {
		return nil, err
	}
	if scope.Role != "reviewer" || scope.Head != a.Head || inventory == nil {
		return nil, errors.New("ACP review scope does not match assignment")
	}
	if err := outsideCheckout(a.Dir, runtimeRoot); err != nil {
		return nil, err
	}
	if err := inventory.Verify(ctx, scope, a); err != nil {
		return nil, err
	}
	attempt, server, err := newSubmissionServer(runtimeRoot, scope)
	if err != nil {
		return nil, err
	}
	report.Attempt.AttemptID = attempt.ID()
	a.Server = server
	required := inventory.RequiredReads()
	tool, err := runner.SubmissionToolForRole(scope.Role)
	if err != nil {
		return nil, errors.Join(err, attempt.Cleanup())
	}
	gate := reviewGate{submissionGate: submissionGate{attempt: attempt, tool: tool}, inventory: inventory, calls: make(map[string]Read), missing: make(map[Read]bool, len(required))}
	for _, r := range required {
		gate.missing[r] = true
	}
	gate.hasInventory = len(required) > 0
	err = run(ctx, a, reviewPolicy, launch, &gate, report)
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	if err != nil {
		return nil, joinCleanup(err, attempt.Cleanup())
	}
	report.Attempt.FailurePhase = "submission"
	submission, err := attempt.Consume()
	if ctx.Err() != nil {
		return nil, errors.Join(ctx.Err(), err)
	}
	if err != nil {
		return nil, fmt.Errorf("consume review submission: %w", err)
	}
	if !gate.matches(submission) {
		return nil, errors.New("ACP review submission changed")
	}
	report.Attempt.FailurePhase = "verify"
	if err := inventory.Verify(ctx, scope, a); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return submission.Review, nil
}

func joinCleanup(err, cleanupErr error) error {
	var rejected *runner.RejectedAnswerError
	if cleanupErr != nil && errors.As(err, &rejected) {
		err = rejected.Err
	}
	return errors.Join(err, cleanupErr)
}
