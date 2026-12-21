package acp

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"

	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
)

// Inventory binds a prepared assignment to its required reads and final checkout check.
type Inventory interface {
	RequiredReads() []Read
	MatchesOutput(context.Context, Read, string) bool
	Verify(context.Context, store.AttemptScope, Attempt) error
}

// Review runs one scoped review turn and returns its typed submission. The
// caller supplies the owning worktree manager's runtime root and the verified
// assignment. Inventory rechecks the pinned checkout and revisions after shutdown.
func Review(ctx context.Context, runtimeRoot string, scope store.AttemptScope, a Attempt, sandbox Sandbox, inventory Inventory) (*runner.ReviewResult, error) {
	result, _, err := ReviewMeasured(ctx, runtimeRoot, scope, a, sandbox, inventory)
	return result, err
}

// ReviewMeasured preserves the attempt report independently of verdict validation.
func ReviewMeasured(ctx context.Context, runtimeRoot string, scope store.AttemptScope, a Attempt, sandbox Sandbox, inventory Inventory) (*runner.ReviewResult, Report, error) {
	report := Report{Attempt: store.ACPAttempt{FailurePhase: "prepare", PromptBytes: len(a.Assignment), SkillDigest: metricLabel(a.SkillDigest)}}
	result, err := review(ctx, runtimeRoot, scope, a, sandbox, inventory, &report)
	if err == nil {
		report.Attempt.FailurePhase = ""
		result.Metrics = report.Metrics
	}
	return result, report, err
}

func review(ctx context.Context, runtimeRoot string, scope store.AttemptScope, a Attempt, sandbox Sandbox, inventory Inventory, report *Report) (*runner.ReviewResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if scope.Role != "reviewer" || scope.Head != a.Head || inventory == nil {
		return nil, errors.New("ACP review scope does not match assignment")
	}
	if !filepath.IsAbs(a.Dir) {
		return nil, errors.New("invalid ACP checkout")
	}
	checkout, err := filepath.EvalSymlinks(a.Dir)
	if err != nil {
		return nil, err
	}
	rel, err := filepath.Rel(checkout, runtimeRoot)
	if err == nil && (rel == "." || filepath.IsLocal(rel)) {
		return nil, errors.New("ACP submission directory inside checkout")
	}
	if err := inventory.Verify(ctx, scope, a); err != nil {
		return nil, err
	}
	executable, err := os.Executable()
	if err != nil {
		return nil, err
	}
	attempt, err := store.NewAttempt(runtimeRoot, scope)
	if err != nil {
		return nil, fmt.Errorf("allocate review submission: %w", err)
	}
	report.Attempt.AttemptID = attempt.ID()
	a.Server = MCPServer{
		Name: "review-" + attempt.ID(), Command: executable, Env: []EnvVar{},
		Args: []string{"mcp", "--repo", scope.Repository, "--issue", strconv.Itoa(scope.Issue),
			"--run", scope.Run, "--role", scope.Role, "--round", strconv.Itoa(scope.Round),
			"--base", scope.Base, "--head", scope.Head, "--attempt", attempt.ID(), "--attempt-dir", attempt.Dir()},
	}
	required := inventory.RequiredReads()
	gate := reviewGate{attempt: attempt, inventory: inventory, calls: make(map[string]Read), missing: make(map[Read]bool, len(required))}
	for _, r := range required {
		gate.missing[r] = true
	}
	gate.hasInventory = len(required) > 0
	err = run(ctx, a, sandbox, &gate, report)
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	if err != nil {
		// Preserve verified provider errors for the quota coordinator. A failed
		// turn never needs a result, even if the child already submitted one.
		return nil, errors.Join(err, attempt.Cleanup())
	}
	report.Attempt.FailurePhase = "submission"
	submission, err := attempt.Consume()
	if ctx.Err() != nil {
		return nil, errors.Join(ctx.Err(), err)
	}
	if err != nil {
		return nil, fmt.Errorf("consume review submission: %w", err)
	}
	if !gate.matches(submission.Review) {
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
