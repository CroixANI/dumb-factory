package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"dumb-factory/internal/github"
	"dumb-factory/internal/shutdown"
)

func ciChecksFailed(check string) escalationReason {
	return escalationReason(fmt.Sprintf("the CI fix did not pass the host check %q", check))
}

func (r *conflictRepairer) checkCIFix(ctx context.Context, logger *slog.Logger, attempt int, s github.PRSnapshot, head string, confirm func(context.Context) error) (string, string, error) {
	if r.newCIChecks == nil {
		return head, "", nil
	}
	checks := r.newCIChecks(attempt)
	if checks == nil {
		return head, "", nil
	}
	if r.approve != nil {
		checks.approve = r.approve
	}
	checks.recheckPublished = func(ctx context.Context) error {
		step := r.publishedStep(s.HeadSHA, checks.approve)
		step.confirm = confirm
		_, err := step.await(ctx, logger)
		return err
	}
	for {
		repaired, err := checks.checkHead(ctx, head, "")
		if err != nil {
			return "", checks.failedCheck, err
		}
		if !repaired {
			logger.Info("host checks passed on the CI fix", "checked_sha", head, "check_repairs", checks.repairs)
			if r.approve != nil {
				if err := r.approve(ctx); err != nil {
					return "", "", fmt.Errorf("%w after the checks: %w", errCheckApproval, err)
				}
			}
			return head, "", nil
		}
		co, err := r.verifyCheckout(ctx, r.workDir, r.repo, r.branch)
		if err != nil {
			return "", "", fmt.Errorf("%w: after a check repair: %w", errCheckStateUnconfirmed, err)
		}
		head = co.HeadSHA
	}
}

func (r *conflictRepairer) confirmFailedRun(client *github.Client, s github.PRSnapshot, f *github.CIFailure) func(context.Context) error {
	if client == nil {
		return nil
	}
	return func(ctx context.Context) error {
		current, err := client.StillFailed(ctx, r.repo, s, f)
		if err == nil && !current {
			return fmt.Errorf("%w: %w: %w", errPublishedStale, errCIObsolete, errCINotCurrent)
		}
		return err
	}
}

func (r *conflictRepairer) ciChecksWithheld(ctx context.Context, logger *slog.Logger, check string, err error,
	handoff func(escalationReason) (conflictAction, error),
) (conflictAction, error) {
	attrs := []any{"branch", r.branch, "err", err}
	switch {
	case errors.Is(err, errCheckCanceled):
		logger.Info("host check canceled by shutdown; it counts as neither a pass nor a failure and the CI fix is not pushed", attrs...)
		return conflictAction{stop: true, outcome: monitorCanceled}, nil
	case shutdown.IsStopped(err), errors.Is(err, context.Canceled), ctx.Err() != nil:
		logger.Warn("withholding the CI fix push during shutdown: no check repair starts; the commits stay on the local branch", attrs...)
		return conflictAction{stop: true, outcome: monitorCanceled}, nil
	case errors.Is(err, errCheckRepairPaused):
		logger.Warn("check repair stopped by provider quota; withholding the CI fix push; the commits stay on the local branch", attrs...)
		return conflictAction{stop: true, outcome: monitorEscalated}, nil
	case errors.Is(err, errCheckApproval), errors.Is(err, github.ErrApprovalRefused):
		logger.Error("withholding the CI fix push: the issue approval is not confirmed; the commits stay on the local branch", attrs...)
		return conflictAction{stop: true, outcome: monitorEscalated}, nil
	case errors.Is(err, errCoderHandoff), errors.Is(err, errPublishedStale):
		logger.Error("withholding the CI fix push: the interrupted check repair could not safely continue", attrs...)
		return handoff(ciUnsafe)
	case errors.Is(err, errCheckStateUnconfirmed):
		logger.Error("withholding the CI fix push: the state before the host checks could not be confirmed", attrs...)
		return handoff(ciUnsafe)
	}
	logger.Error("withholding the CI fix push: host checks did not pass; the CI attempt fails and recovery stops; the commits stay on the local branch",
		append(attrs, "check", check)...)
	return handoff(ciChecksFailed(check))
}
