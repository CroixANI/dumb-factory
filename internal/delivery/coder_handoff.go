package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"

	"dumb-factory/internal/git"
	"dumb-factory/internal/hostcmd"
	"dumb-factory/internal/runner"
)

const coderHandoffRefused escalationReason = "interrupted work in the local checkout cannot pass to the current coder"

var (
	errCoderHandoff   = errors.New("interrupted work cannot pass to the current coder")
	errCoderTransport = errors.New("the current coder uses another transport")
	errCheckoutUnsafe = errors.New("the checkout does not match the interrupted step")
	errWritersMayRun  = errors.New("a process of the interrupted coder may still run")
)

type handoffGuard interface {
	admitHandoff(ctx context.Context, logger *slog.Logger, dir, branch, head string) error
	admitHeadless(ctx context.Context, logger *slog.Logger, dir, branch, head string) error
	refuseHandoff(logger *slog.Logger, dir string, cause error) error
}

func writersMayRun(err error) bool {
	quota, stopped := runner.AsQuotaError(err)
	return stopped && quota.Unreaped && !errors.Is(err, errProviderPaused)
}

func refuseRunningWriters(guard handoffGuard, logger *slog.Logger, dir string) error {
	return refuseGuarded(guard, logger, dir, errWritersMayRun)
}

func refuseGuarded(guard handoffGuard, logger *slog.Logger, dir string, cause error) error {
	if guard == nil {
		return fmt.Errorf("%w: worktree %s: %w", errCoderHandoff, dir, cause)
	}
	return guard.refuseHandoff(logger, dir, cause)
}

func (w *issueWorker) admitHandoff(ctx context.Context, logger *slog.Logger, dir, branch, head string) error {
	return w.admitVerified(ctx, logger, dir, w.wm.VerifyBranchWorktree(ctx, dir, w.cfg.Repo, branch, head))
}

func (w *issueWorker) admitHeadless(ctx context.Context, logger *slog.Logger, dir, branch, head string) error {
	return w.admitVerified(ctx, logger, dir, w.wm.VerifyHeadlessWorktree(ctx, dir, w.cfg.Repo, branch, head))
}

func (w *issueWorker) admitVerified(ctx context.Context, logger *slog.Logger, dir string, err error) error {
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return w.refuseHandoff(logger, dir, err)
}

func (w *issueWorker) refuseHandoff(logger *slog.Logger, dir string, cause error) error {
	return refuseCheckout(w.wm, logger, dir, cause)
}

func refuseCheckout(wm *git.WorktreeManager, logger *slog.Logger, dir string, cause error) error {
	logger.Error("the coder did not start: interrupted work cannot pass to the current coder; the worktree, edits and branch stay for inspection",
		"worktree", dir, "reason", cause)
	return errors.Join(fmt.Errorf("%w: worktree %s: %w", errCoderHandoff, dir, cause), wm.Hold(dir, cause.Error()))
}

func keepMovedCheckout(wm *git.WorktreeManager, logger *slog.Logger, repo, dir, branch, head string) error {
	if _, err := os.Stat(dir); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	ctx, cancel := hostcmd.CleanupContext()
	defer cancel()
	if err := wm.VerifyHeadlessWorktree(ctx, dir, repo, branch, head); err != nil {
		return refuseCheckout(wm, logger, dir, err)
	}
	return nil
}

func selectSession(ctx context.Context, session *issueCoderSession, turn *agentTurn, open sessionOpener, branch, head string) (*issueCoderSession, error) {
	retained := open != nil && turn.usesACP()
	if session != nil && retained && session.agentSelection == turn.agentSelection {
		return session, nil
	}
	if session != nil {
		if err := session.close(); err != nil {
			return session, err
		}
	}
	if !retained {
		return nil, nil
	}
	return turn.bind(open(ctx, turn.agent, branch, head)), nil
}
