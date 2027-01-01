package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"dumb-factory/internal/github"
	"dumb-factory/internal/shutdown"
)

var errPublishedStale = errors.New("the published pull request no longer admits the interrupted step")

type claimCheck func(ctx context.Context, snap github.PRSnapshot) error

type publishedStep struct {
	pr          publishedPR
	head        string
	snapshot    snapshotReader
	verifyClaim claimCheck
	approve     func(ctx context.Context) error
	confirm     func(ctx context.Context, snap github.PRSnapshot) error
	retryDelay  time.Duration
}

func (w *issueWorker) claimCheck(issue *github.Issue) claimCheck {
	if w.claim == nil || issue == nil {
		return nil
	}
	read, repo, number := w.claim, w.cfg.Repo, issue.Number
	return func(ctx context.Context, snap github.PRSnapshot) error {
		return verifyRepairClaim(ctx, read, repo, number, snap)
	}
}

func refusedStep(err error) error {
	if errors.Is(err, github.ErrUnverifiedClaim) || errors.Is(err, github.ErrApprovalRefused) {
		return fmt.Errorf("%w: %w: %w", errPublishedStale, errPRWriteBlocked, err)
	}
	return err
}

func (p publishedStep) read(ctx context.Context) (github.PRSnapshot, error) {
	snap, err := readPRSnapshot(ctx, p.pr, p.snapshot)
	if err != nil {
		return snap, refusedStep(err)
	}
	if err := p.pr.admit(snap, p.head); err != nil {
		return snap, fmt.Errorf("%w: %w", errPublishedStale, err)
	}
	if p.verifyClaim != nil {
		if err := p.verifyClaim(ctx, snap); err != nil {
			return snap, refusedStep(err)
		}
	}
	if p.approve != nil {
		if err := p.approve(ctx); err != nil {
			return snap, refusedStep(err)
		}
	}
	if p.confirm != nil {
		if err := p.confirm(ctx, snap); err != nil {
			return snap, err
		}
	}
	return snap, nil
}

func (p publishedStep) await(ctx context.Context, logger *slog.Logger) (github.PRSnapshot, error) {
	delay := p.retryDelay
	if delay <= 0 {
		delay = time.Second
	}
	for lagged := 0; ; {
		snap, err := p.read(ctx)
		var moved *github.HeadMismatchError
		lagging := errors.As(err, &moved) && p.pr.reportsPreviousHead(snap, p.head) && lagged < len(previousHeadRetryDelays)
		switch {
		case ctx.Err() != nil:
			return snap, ctx.Err()
		case err == nil:
			return snap, nil
		case lagging:
			lagged++
		case errors.Is(err, errPublishedStale):
			return snap, err
		}
		logger.Warn("could not revalidate the published step; retrying", "err", err, "wait", delay.String())
		if err := shutdown.Sleep(ctx, delay); err != nil {
			return snap, err
		}
	}
}
