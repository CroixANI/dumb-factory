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

// Review runs one scoped review turn and returns its typed submission. The
// caller supplies the owning worktree manager's runtime root and the verified
// assignment. Delivery still has to check inspection coverage and revisions.
func Review(ctx context.Context, runtimeRoot string, scope store.AttemptScope, a Attempt, sandbox Sandbox) (*runner.ReviewResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if scope.Role != "reviewer" || scope.Head != a.Head {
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
	executable, err := os.Executable()
	if err != nil {
		return nil, err
	}
	attempt, err := store.NewAttempt(runtimeRoot, scope)
	if err != nil {
		return nil, fmt.Errorf("allocate review submission: %w", err)
	}
	a.Server = MCPServer{
		Name: "review-" + attempt.ID(), Command: executable, Env: []EnvVar{},
		Args: []string{"mcp", "--repo", scope.Repository, "--issue", strconv.Itoa(scope.Issue),
			"--run", scope.Run, "--role", scope.Role, "--round", strconv.Itoa(scope.Round),
			"--base", scope.Base, "--head", scope.Head, "--attempt", attempt.ID(), "--attempt-dir", attempt.Dir()},
	}
	err = Run(ctx, a, sandbox)
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	if err != nil {
		// Preserve verified provider errors for the quota coordinator. A failed
		// turn never needs a result, even if the child already submitted one.
		return nil, errors.Join(err, attempt.Cleanup())
	}
	submission, err := attempt.Consume()
	if ctx.Err() != nil {
		return nil, errors.Join(ctx.Err(), err)
	}
	if err != nil {
		return nil, fmt.Errorf("consume review submission: %w", err)
	}
	return submission.Review, nil
}
