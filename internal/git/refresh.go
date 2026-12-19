package git

import (
	"context"
	"fmt"
	"log/slog"

	"dumb-factory/internal/hostcmd"
)

// fetchOriginMain runs the plain `git fetch origin main` in workDir through
// run, which callers must supply, and returns run's error unchanged. It is the
// one definition of this fetch: SyncOriginMain and WorktreeManager use it with
// their own error wrapping, logging, locking and fallback rules, none of which
// belong here. Callers that fetch more refs, such as PrepareBranch, run their
// own command.
func fetchOriginMain(ctx context.Context, run Runner, workDir string) error {
	_, err := run(ctx, workDir, "fetch", "origin", "main")
	return err
}

// SyncOriginMain fetches the latest origin/main in workDir on the host before
// an offline or sandboxed coder starts, or before a merge check that needs a
// current base. Callers pass the repository's primary checkout or one of its
// issue worktrees. The refresh is strict: any failure, including cancellation
// of ctx, is returned wrapped (the cause stays reachable with errors.Is) and
// there is no fallback to an existing origin/main. A nil logger selects
// slog.Default().
//
// It does not take WorktreeManager.mu. Every checkout of one repository shares
// its refs and object database, so a refresh can overlap a manager's fetch or
// worktree changes; this function adds no serialization with them.
func SyncOriginMain(ctx context.Context, workDir string, logger *slog.Logger) error {
	if logger == nil {
		logger = slog.Default()
	}
	logger.Debug("fetching origin/main", "work_dir", workDir)
	if err := fetchOriginMain(ctx, hostcmd.Git, workDir); err != nil {
		return fmt.Errorf("git fetch origin main: %w", err)
	}
	return nil
}
