package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"dumb-factory/internal/git"
	"dumb-factory/internal/github"
	"dumb-factory/internal/prompts"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/shutdown"
)

var errCIObsolete = errors.New("the interrupted CI repair is no longer needed")

type ciAttempt struct {
	r      *conflictRepairer
	logger *slog.Logger
	turn   *agentTurn
	snap   github.PRSnapshot
	failed *github.CIFailure
	client *github.Client
	number int
}

func (r *conflictRepairer) publishedStep(head string, approve func(context.Context) error) publishedStep {
	return publishedStep{pr: r.publication(), head: head, snapshot: r.snapshot, verifyClaim: r.verifyClaim, approve: approve, retryDelay: r.retryDelay}
}

func (a ciAttempt) run(ctx context.Context, prompt string) (*runner.CoderResult, error) {
	coder := a.r.newCICoder(a.number)
	fix, continuable := coder.(reviewFixCoder)
	attemptPrompt, interrupted := prompt, false
	for {
		resp, err := coder.Run(a.turn.enter(ctx), attemptPrompt, a.r.workDir)
		if err == nil || a.turn == nil || !continuable || ctx.Err() != nil {
			return resp, err
		}
		quota, stopped := runner.AsQuotaError(err)
		skipped, changed := errors.Is(err, errProviderPaused), errors.Is(err, errCoderChanged)
		switch {
		case stopped && !skipped && quota.Unreaped:
			return nil, a.r.handoff.refuseHandoff(a.logger, a.r.workDir, errors.New("a process of the interrupted coder may still run"))
		case stopped && !skipped:
			interrupted = true
		case interrupted && (skipped || changed):
		case interrupted && errors.Is(err, git.ErrCheckoutMoved):
			return nil, a.r.handoff.refuseHandoff(a.logger, a.r.workDir, err)
		default:
			return resp, err
		}
		if !changed {
			a.logger.Warn("CI recovery paused by provider quota; keeping its attempt and worktree",
				"provider", a.turn.provider(""), "attempt", a.number, "worktree", a.r.workDir)
			if err := a.r.waitProvider(a.turn.enter(ctx), a.turn.provider("")); err != nil {
				return nil, err
			}
		}
		if attemptPrompt, err = a.recheck(ctx, fix, prompt); err != nil {
			return nil, err
		}
		if a.turn.refresh() {
			logCoderChange(a.logger, a.turn.agent, a.r.workDir)
		}
		a.logger.Info("resuming CI recovery after quota pause", "provider", a.turn.provider(""), "attempt", a.number)
	}
}

func (a ciAttempt) recheck(ctx context.Context, fix reviewFixCoder, prompt string) (string, error) {
	edits, err := fix.snapshot(ctx, a.r.workDir, a.r.branch, a.snap.HeadSHA, "CI repair")
	if shutdown.IsStopped(err) || ctx.Err() != nil {
		return "", errors.Join(err, ctx.Err())
	}
	if err != nil {
		return "", a.r.handoff.refuseHandoff(a.logger, a.r.workDir, err)
	}
	if err := a.confirm(ctx); err != nil {
		if shutdown.IsStopped(err) || ctx.Err() != nil {
			return "", err
		}
		if cause := a.r.handoff.admitHeadless(ctx, a.logger, a.r.workDir, a.r.branch, a.snap.HeadSHA); cause != nil {
			return "", errors.Join(cause, err)
		}
		return "", fmt.Errorf("%w: %w", errCIObsolete, err)
	}
	return prompt + prompts.ResumeCIRepair(edits), nil
}

func (a ciAttempt) confirm(ctx context.Context) error {
	for {
		snap, err := a.r.publishedStep(a.snap.HeadSHA, a.r.authorizeRepair).await(ctx, a.logger)
		if err != nil {
			return err
		}
		if snap.Conflicting() {
			return errors.New("the pull request conflicts with main")
		}
		if a.client == nil {
			return nil
		}
		current, err := a.client.StillFailed(ctx, a.r.repo, a.snap, a.failed)
		switch {
		case ctx.Err() != nil:
			return ctx.Err()
		case err == nil && !current:
			return errors.New("the failed CI run is not current any more")
		case err == nil:
			return nil
		}
		delay := a.r.retryDelay
		if delay <= 0 {
			delay = mergeCheckRetryDelay
		}
		a.logger.Warn("could not recheck the failed CI run; retrying", "err", err, "wait", delay.String())
		if err := shutdown.Sleep(ctx, delay); err != nil {
			return err
		}
	}
}
