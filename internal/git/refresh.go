package git

import (
	"context"
	"fmt"
	"log/slog"
)

func fetchOriginMain(ctx context.Context, run Runner, wait waitFunc, workDir string) error {
	return retryFetch(ctx, wait, func() error {
		_, err := run(ctx, workDir, "fetch", "origin", "main")
		return err
	})
}

func (m *WorktreeManager) RefreshMain(ctx context.Context, workDir string, logger *slog.Logger) (string, error) {
	if logger == nil {
		logger = slog.Default()
	}
	logger.Debug("fetching origin/main", "work_dir", workDir)
	if err := m.lock(ctx); err != nil {
		return "", fmt.Errorf("git fetch origin main: %w", err)
	}
	defer m.mu.Unlock()
	if err := fetchOriginMain(ctx, m.runGit, m.wait, workDir); err != nil {
		return "", fmt.Errorf("git fetch origin main: %w", err)
	}
	return m.fetchedMainLocked(ctx, workDir)
}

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
