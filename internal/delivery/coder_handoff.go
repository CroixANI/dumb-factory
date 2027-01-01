package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
)

const coderHandoffRefused escalationReason = "interrupted work in the local checkout cannot pass to the current coder"

var (
	errCoderHandoff   = errors.New("interrupted work cannot pass to the current coder")
	errCoderTransport = errors.New("the current coder uses another transport")
	errCheckoutUnsafe = errors.New("the checkout does not match the interrupted step")
)

type handoffGuard interface {
	admitHandoff(ctx context.Context, logger *slog.Logger, dir, branch, head string) error
	admitHeadless(ctx context.Context, logger *slog.Logger, dir, branch, head string) error
	refuseHandoff(logger *slog.Logger, dir string, cause error) error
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
	logger.Error("the coder did not start: interrupted work cannot pass to the current coder; the worktree, edits and branch stay for inspection",
		"worktree", dir, "reason", cause)
	return errors.Join(fmt.Errorf("%w: worktree %s: %w", errCoderHandoff, dir, cause), w.wm.Hold(dir, cause.Error()))
}

func selectSession(ctx context.Context, session *issueCoderSession, turn *agentTurn, open sessionOpener, branch, head string) (*issueCoderSession, error) {
	retained := open != nil && turn.usesACP()
	if session != nil && retained && session.agent == turn.agent {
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
	return open(ctx, turn.agent, branch, head), nil
}
