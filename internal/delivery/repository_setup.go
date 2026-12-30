package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"dumb-factory/internal/config"
	"dumb-factory/internal/git"
	"dumb-factory/internal/github"
	"dumb-factory/internal/repocmd"
	"dumb-factory/internal/shutdown"
)

var (
	errSetupFailed   = errors.New("setup command failed")
	errSetupCheckout = errors.New("verify the worktree before setup")
	errSetupApproval = errors.New("confirm the issue approval before setup")
)

func (w *issueWorker) setUpWorktree(ctx context.Context, logger *slog.Logger, issue int, dir, base string) error {
	var approve func(context.Context) error
	if w.gate != nil {
		approve = func(ctx context.Context) error { return w.gate.authorizeLaunch(ctx, roleImplementation) }
	}
	return runSetupCommands(ctx, logger, w.cfg.Repository, dir, func(ctx context.Context) error {
		return w.wm.VerifyIssueWorktree(ctx, issue, w.cfg.Repo, base)
	}, approve)
}

func branchSetup(cfg *config.Config, wm *git.WorktreeManager) func(context.Context, *slog.Logger, string, string, string, func(context.Context) error) error {
	return func(ctx context.Context, logger *slog.Logger, dir, branch, head string, approve func(context.Context) error) error {
		return runSetupCommands(ctx, logger, cfg.Repository, dir, func(ctx context.Context) error {
			return wm.VerifyBranchWorktree(ctx, dir, cfg.Repo, branch, head)
		}, approve)
	}
}

func issueApproval(gate *providerGate) func(context.Context, github.Issue) error {
	return func(ctx context.Context, issue github.Issue) error {
		if gate == nil || gate.authorize == nil {
			return nil
		}
		return gate.authorize(ctx, issue)
	}
}

func runSetupCommands(ctx context.Context, logger *slog.Logger, repository *config.RepositoryConfig, dir string,
	checkout, approve func(context.Context) error,
) error {
	commands := repository.DeclaredSetupCommands()
	if len(commands) == 0 {
		return nil
	}
	wait, stop := shutdown.WaitContext(ctx)
	defer stop()
	if err := setupAdmitted(ctx, wait); err != nil {
		return err
	}
	if err := checkout(wait); err != nil {
		return setupStopped(ctx, wait, fmt.Errorf("%w: %w", errSetupCheckout, err))
	}
	if approve != nil {
		if err := approve(wait); err != nil {
			return setupStopped(ctx, wait, fmt.Errorf("%w: %w", errSetupApproval, err))
		}
	}
	r := repocmd.Runner{Dir: dir, Timeout: repository.EffectiveCheckTimeout()}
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

func setupInterrupted(ctx context.Context, err error) bool {
	return ctx.Err() != nil || shutdown.IsStopped(err) || errors.Is(err, context.Canceled)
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
