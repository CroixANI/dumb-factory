package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"

	"dumb-factory/internal/config"
	"dumb-factory/internal/git"
	"dumb-factory/internal/shutdown"
	"dumb-factory/internal/store"
)

const ResumeStepChecks ResumeStepReason = "checks"

func (s *ResumeStep) checkFix(ctx context.Context, logger *slog.Logger, in ResumeStepInput, wt *git.BranchWorktree,
	workflow string, session *issueCoderSession, fixSHA string, res *ResumeStepResult,
) (string, bool) {
	if s.newChecks == nil {
		return fixSHA, true
	}
	checks := s.newChecks(logger, in.Issue, workflow, wt.Path(), in.Branch, session, in.Decision.Round)
	if checks == nil {
		return fixSHA, true
	}
	checks.recheckPublished = func(ctx context.Context) error {
		err := s.authorize(ctx, logger, in, 0)
		if err == nil || ctx.Err() != nil || shutdown.IsStopped(err) {
			return err
		}
		return fmt.Errorf("%w: %w", errPublishedStale, err)
	}
	if s.coderTurn != nil && s.coderTurn(ctx) != nil {
		checks.openSession = func(ctx context.Context, agent config.AgentConfig, branch, head string) *issueCoderSession {
			opened := s.openSession(ctx, agent, in.Issue.Number, wt.Path())
			opened.branch, opened.head = branch, head
			return opened
		}
	}
	head := fixSHA
	for {
		repaired, err := checks.checkHead(ctx, head, "")
		session = checks.session
		if err != nil {
			s.checksWithheld(ctx, logger, in, head, errors.Join(err, closeCheckSession(session, checks.repairs)), res)
			return "", false
		}
		if !repaired {
			if err := closeCheckSession(session, checks.repairs); err != nil {
				res.stop(ResumeStepFailed, ResumeStepHarness, err)
				return "", false
			}
			logger.Info("host checks passed on the resumed fix", "checked_sha", head, "check_repairs", checks.repairs)
			res.CheckedSHA, res.Checks = head, cloneChecks(s.Config.Repository.DeclaredChecks())
			return head, true
		}
		if head, err = s.verifyFix(ctx, in, wt); err != nil {
			res.stop(ResumeStepFailed, ResumeStepBadResult, errors.Join(err, closeCheckSession(session, checks.repairs)))
			return "", false
		}
		if session != nil && head != session.head {
			res.stop(ResumeStepRefused, ResumeStepCheckout, errors.Join(errors.New("the repaired fix differs from the verified ACP commit"), session.close()))
			return "", false
		}
	}
}

func closeCheckSession(session *issueCoderSession, repairs int) error {
	if session == nil || repairs == 0 {
		return nil
	}
	return session.close()
}

func (s *ResumeStep) checksWithheld(ctx context.Context, logger *slog.Logger, in ResumeStepInput, head string, err error, res *ResumeStepResult) {
	attrs := []any{"branch", in.Branch, "head_sha", head, "err", err}
	switch {
	case errors.Is(err, errCheckCanceled):
		logger.Info("host check canceled by shutdown; it counts as neither a pass nor a failure and the resumed fix is not saved", attrs...)
		res.stop(ResumeStepCanceled, ResumeStepStopRequested, err)
	case shutdown.IsStopped(err), errors.Is(err, context.Canceled), ctx.Err() != nil:
		logger.Warn("withholding the resumed fix during shutdown: no check repair starts; the commits stay on the local branch", attrs...)
		res.stop(ResumeStepCanceled, ResumeStepStopRequested, err)
	case errors.Is(err, errCoderHandoff):
		res.stop(ResumeStepRefused, ResumeStepCheckout, err)
	case errors.Is(err, errPublishedStale):
		logger.Warn("withholding the resumed fix: the step is not authorized any more; the commits stay on the local branch", attrs...)
		res.stopFor(ctx, err)
	case errors.Is(err, errCheckRepairPaused):
		logger.Warn("check repair stopped by provider quota; withholding the resumed fix; the commits stay on the local branch", attrs...)
		res.stop(ResumeStepPaused, ResumeStepQuota, err)
	case errors.Is(err, errCheckApproval):
		logger.Error("withholding the resumed fix: the issue approval was not confirmed before the checks", attrs...)
		res.stop(ResumeStepRefused, ResumeStepUnauthorized, err)
	case errors.Is(err, errCheckStateUnconfirmed):
		logger.Error("withholding the resumed fix: the state before the host checks could not be confirmed", attrs...)
		res.stop(ResumeStepRefused, ResumeStepCheckout, err)
	default:
		logger.Error("withholding the resumed fix: host checks did not pass; the commits stay on the local branch", attrs...)
		res.stop(ResumeStepFailed, ResumeStepChecks, err)
	}
}

func cloneChecks(checks []config.Check) []config.Check {
	out := make([]config.Check, len(checks))
	for i, check := range checks {
		out[i] = config.Check{Name: check.Name, Run: slices.Clone(check.Run)}
	}
	return out
}

func storedFixChecks(sha string, checks []config.Check) *store.ReviewFixChecks {
	if len(checks) == 0 {
		return nil
	}
	out := &store.ReviewFixChecks{SHA: sha, Checks: make([]store.ReviewCheck, len(checks))}
	for i, check := range checks {
		out.Checks[i] = store.ReviewCheck{Name: check.Name, Run: slices.Clone(check.Run)}
	}
	return out
}
