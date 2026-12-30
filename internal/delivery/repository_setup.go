package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"dumb-factory/internal/repocmd"
	"dumb-factory/internal/shutdown"
)

var errSetupFailed = errors.New("setup command failed")

func (w *issueWorker) setUpWorktree(ctx context.Context, logger *slog.Logger, issue int, dir, base string) error {
	commands := w.cfg.Repository.DeclaredSetupCommands()
	if len(commands) == 0 {
		return nil
	}
	wait, stop := shutdown.WaitContext(ctx)
	defer stop()
	if err := setupAdmitted(ctx, wait); err != nil {
		return err
	}
	if err := w.wm.VerifyIssueWorktree(wait, issue, w.cfg.Repo, base); err != nil {
		return setupStopped(ctx, wait, fmt.Errorf("verify the worktree before setup: %w", err))
	}
	if w.gate != nil {
		if err := w.gate.authorizeLaunch(wait, roleImplementation); err != nil {
			return setupStopped(ctx, wait, fmt.Errorf("confirm the issue approval before setup: %w", err))
		}
	}
	r := repocmd.Runner{Dir: dir, Timeout: w.cfg.Repository.EffectiveCheckTimeout()}
	for i, args := range commands {
		if err := setupAdmitted(ctx, wait); err != nil {
			return err
		}
		attrs := []any{"command", i + 1, "of", len(commands), "program", args[0]}
		res := tracedRepositoryCommand(wait, roleSetup, "", r, args)
		if res.Outcome == repocmd.Canceled {
			logger.Info("setup command stopped by shutdown", attrs...)
			return setupStopped(ctx, wait, res.Err())
		}
		if !res.Passed() {
			if res.Output != "" {
				logger.Warn("setup command output", append(attrs, "output", res.Output, "omitted_bytes", res.OmittedBytes)...)
			}
			return fmt.Errorf("%w: command %d of %d: %w", errSetupFailed, i+1, len(commands), res.Err())
		}
		logger.Info("setup command passed", append(attrs, "duration", res.Duration().String())...)
	}
	return nil
}

func setupAdmitted(ctx, wait context.Context) error {
	if err := shutdown.Admit(ctx); err != nil {
		return err
	}
	if wait.Err() != nil {
		return setupStopped(ctx, wait, wait.Err())
	}
	return nil
}

func setupStopped(ctx, wait context.Context, err error) error {
	if wait.Err() == nil {
		return err
	}
	if stopped := shutdown.WaitErr(ctx); stopped != nil {
		return stopped
	}
	return fmt.Errorf("%w: %w", context.Canceled, err)
}
