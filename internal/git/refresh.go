package git

import (
	"context"
	"fmt"
	"log/slog"
)

// fetchOriginMain runs the plain `git fetch origin main` and returns the
// runner's error unchanged. Callers that fetch more refs, such as
// PrepareBranch, run their own command.
func fetchOriginMain(ctx context.Context, run Runner, workDir string) error {
	_, err := run(ctx, workDir, "fetch", "origin", "main")
	return err
}

// RefreshMain fetches origin/main in workDir, which must be the manager's
// primary checkout or one of its worktrees. It verifies the fetched commit
// under the same lock as branch and worktree changes. Failures and
// cancellation are returned without falling back to a local ref. A nil
// logger selects slog.Default().
func (m *WorktreeManager) RefreshMain(ctx context.Context, workDir string, logger *slog.Logger) (string, error) {
	if logger == nil {
		logger = slog.Default()
	}
	logger.Debug("fetching origin/main", "work_dir", workDir)
	if err := m.mu.lock(ctx); err != nil {
		return "", fmt.Errorf("git fetch origin main: %w", err)
	}
	defer m.mu.Unlock()
	if err := fetchOriginMain(ctx, m.runGit, workDir); err != nil {
		return "", fmt.Errorf("git fetch origin main: %w", err)
	}
	return m.fetchedMainLocked(ctx, workDir)
}

// fetchedMainLocked verifies that the tracking ref matches the fetched tip. A
// custom fetch refspec can leave origin/main stale even on a successful
// fetch. The caller must hold m.mu across the fetch and this verification.
func (m *WorktreeManager) fetchedMainLocked(ctx context.Context, workDir string) (string, error) {
	checker := NewChecker(m.runGit)
	fetched, err := checker.ResolveCommit(ctx, workDir, "FETCH_HEAD")
	if err != nil {
		return "", fmt.Errorf("resolve fetched main: %w", err)
	}
	tracking, err := checker.ResolveCommit(ctx, workDir, originMainRef)
	if err != nil {
		return "", fmt.Errorf("resolve origin/main: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return "", fmt.Errorf("verify origin/main: %w", err)
	}
	if tracking != fetched {
		return "", fmt.Errorf("origin/main is at %s after fetching %s", tracking, fetched)
	}
	return fetched, nil
}
