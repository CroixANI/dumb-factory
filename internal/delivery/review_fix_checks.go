package delivery

import (
	"context"
	"errors"
	"log/slog"

	"dumb-factory/internal/shutdown"
)

const checksFailed escalationReason = "the review fix did not pass the host checks"

func (l *reviewLoop) checkFix(ctx context.Context, logger *slog.Logger, round, maxRounds int, publishedSHA string) (string, reviewOutcome, bool) {
	if l.newChecks == nil {
		return "", 0, true
	}
	checks := l.newChecks(l.session, round)
	if checks == nil {
		return "", 0, true
	}
	checks.openSession = l.openSession
	checks.recheckPublished = func(ctx context.Context) error {
		step := publishedStep{pr: l.publication(), head: publishedSHA, snapshot: l.snapshot, verifyClaim: l.verifyClaim, approve: checks.approve, retryDelay: l.retryDelay}
		_, err := step.await(ctx, logger)
		return err
	}
	head, err := l.localFixHead(ctx)
	if ctx.Err() != nil {
		return "", reviewCanceled, false
	}
	if err != nil {
		return "", l.rejectWrite(ctx, logger, round, maxRounds, headChanged, errors.Join(errPRWriteBlocked, err)), false
	}
	if head == publishedSHA {
		return "", 0, true
	}
	for {
		repaired, err := checks.checkHead(ctx, head, "")
		l.session = checks.session
		if err != nil {
			return "", l.checksWithheld(ctx, logger, round, maxRounds, head, err), false
		}
		if !repaired {
			logger.Info("host checks passed on the review fix", "checked_sha", head, "check_repairs", checks.repairs)
			return head, 0, true
		}
		if head, err = l.localFixHead(ctx); err != nil {
			if ctx.Err() != nil {
				return "", reviewCanceled, false
			}
			return "", l.rejectWrite(ctx, logger, round, maxRounds, headChanged, errors.Join(errPRWriteBlocked, err)), false
		}
	}
}

func (l *reviewLoop) localFixHead(ctx context.Context) (string, error) {
	if l.session != nil {
		return l.session.head, nil
	}
	return l.checkoutHead(ctx, l.repo, l.workDir, l.branch)
}

func (l *reviewLoop) checksWithheld(ctx context.Context, logger *slog.Logger, round, maxRounds int, head string, err error) reviewOutcome {
	attrs := []any{"branch", l.branch, "head_sha", head, "err", err}
	switch {
	case errors.Is(err, errCheckCanceled):
		logger.Info("host check canceled by shutdown; it counts as neither a pass nor a failure and the review fix is not pushed", attrs...)
		return reviewCanceled
	case shutdown.IsStopped(err), errors.Is(err, context.Canceled):
		logger.Warn("withholding the review fix push during shutdown: no check repair starts; the commits stay on the local branch", attrs...)
		return reviewCanceled
	case errors.Is(err, errCoderHandoff):
		return l.escalate(ctx, logger, round, maxRounds, coderHandoffRefused)
	case errors.Is(err, errPublishedStale):
		logger.Warn("withholding the review fix push: the published pull request changed during the check repair; the commits stay on the local branch", attrs...)
		return l.rejectWrite(ctx, logger, round, maxRounds, headChanged, err)
	case errors.Is(err, errCheckRepairPaused):
		logger.Warn("check repair stopped by provider quota; withholding the review fix push; the commits stay on the local branch", attrs...)
		return reviewPaused
	case errors.Is(err, errCheckStateUnconfirmed):
		logger.Error("withholding the review fix push: the state before the host checks could not be confirmed", attrs...)
		return l.rejectWrite(ctx, logger, round, maxRounds, checksFailed, errors.Join(errPRWriteBlocked, err))
	}
	logger.Error("withholding the review fix push: host checks did not pass; the commits stay on the local branch", attrs...)
	return l.escalate(ctx, logger, round, maxRounds, checksFailed)
}
