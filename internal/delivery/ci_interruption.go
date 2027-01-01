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

var (
	errCIObsolete     = errors.New("the interrupted CI repair is no longer needed")
	errCINotCurrent   = errors.New("the failed CI run is not current any more")
	errCIConflict     = errors.New("the pull request conflicts with its base branch")
	errCIMergeUnknown = errors.New("GitHub has not reported whether the pull request can merge")
)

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
		if writersMayRun(err) {
			return nil, refuseRunningWriters(a.r.handoff, a.logger, a.r.workDir)
		}
		if err == nil || a.turn == nil || !continuable || ctx.Err() != nil {
			return resp, err
		}
		_, stopped := runner.AsQuotaError(err)
		skipped, changed := errors.Is(err, errProviderPaused), errors.Is(err, errCoderChanged)
		switch {
		case stopped && !skipped:
			interrupted = true
		case interrupted && (skipped || changed):
		case errors.Is(err, git.ErrCheckoutMoved):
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
	if _, err := a.verifiedEdits(ctx, fix); err != nil {
		return "", err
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
	edits, err := a.verifiedEdits(ctx, fix)
	if err != nil {
		return "", err
	}
	return prompt + prompts.ResumeCIRepair(edits), nil
}

func (a ciAttempt) verifiedEdits(ctx context.Context, fix reviewFixCoder) (prompts.ImplementationRetry, error) {
	edits, err := fix.snapshot(ctx, a.r.workDir, a.r.branch, a.snap.HeadSHA, "CI repair")
	if shutdown.IsStopped(err) || ctx.Err() != nil {
		return prompts.ImplementationRetry{}, errors.Join(err, ctx.Err())
	}
	if err != nil {
		return prompts.ImplementationRetry{}, a.r.handoff.refuseHandoff(a.logger, a.r.workDir, err)
	}
	return edits, nil
}

func (a ciAttempt) confirm(ctx context.Context) error {
	_, err := a.r.ciStep(a.client, a.snap, a.failed, a.r.authorizeRepair).await(ctx, a.logger)
	return err
}

func (r *conflictRepairer) ciStep(client *github.Client, s github.PRSnapshot, f *github.CIFailure, approve func(context.Context) error) publishedStep {
	step := r.publishedStep(s.HeadSHA, approve)
	if step.retryDelay <= 0 {
		step.retryDelay = mergeCheckRetryDelay
	}
	step.confirm = func(ctx context.Context, snap github.PRSnapshot) error {
		if err := ciMergeable(snap); err != nil {
			return err
		}
		if client == nil {
			return nil
		}
		current, err := client.StillFailed(ctx, r.repo, s, f)
		if err == nil && !current {
			return fmt.Errorf("%w: %w: %w", errPublishedStale, errCIObsolete, errCINotCurrent)
		}
		return err
	}
	return step
}

func ciMergeable(snap github.PRSnapshot) error {
	switch {
	case snap.Conflicting():
		return fmt.Errorf("%w: %w: %w", errPublishedStale, errCIObsolete, errCIConflict)
	case !snap.MergeableKnown():
		return errCIMergeUnknown
	}
	return nil
}
