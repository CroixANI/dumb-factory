package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"dumb-factory/internal/git"
	"dumb-factory/internal/prompts"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/shutdown"
)

func (r *conflictRepairer) repair(ctx context.Context, mc git.MergeCheck) gateResult {
	attempt := r.repairs + 1
	logger := r.log().With("repair_attempt", attempt, "max_repairs", r.budget())
	prompt := buildConflictPrompt(r.task.conflict, r.subject, r.branch, r.prURL, mc, attempt, r.budget())
	logger.Info("running coder to integrate origin/main", "branch", r.branch, "base", mc.BaseSHA)
	begin := func(ctx context.Context) (conflictMerge, error) { return r.beginMerge(ctx, r.provider, mc) }
	resp, merge, res := r.runCoder(ctx, logger, mc, prompt, attempt, begin)
	if res != gateRepaired {
		return res
	}
	head, res := r.commitResolution(ctx, logger, mc, resp, merge)
	if res != gateRepaired {
		return res
	}
	if r.checks != nil {
		if head, res = r.checkResolution(ctx, logger, mc, head); res != gateRepaired {
			return res
		}
	}
	r.verifiedRepairHead = head
	if r.prURL == "" {
		logger.Info("conflict resolved locally before publication", "new_head", head)
		return gateRepaired
	}
	if r.deferPush {
		if !r.pendingPush {
			r.published = mc.HeadSHA
		}
		r.pendingPush = true
		logger.Info("conflict resolved locally after a quota pause; rechecking refreshed main before publishing",
			"new_head", head, "published_head", r.published)
		return gateRepaired
	}
	return r.pushConflict(ctx, logger, mc.HeadSHA, head)
}

func (r *conflictRepairer) commitResolution(ctx context.Context, logger *slog.Logger, mc git.MergeCheck, resp *runner.CoderResult, merge conflictMerge) (string, gateResult) {
	ready := false
	defer func() {
		if !ready {
			r.abortUntouched(logger, merge)
		}
	}()
	if resp == nil {
		return "", r.fail(conflictRepairFailed)
	}
	logger.Info("conflict repair coder finished", "status", resp.Status, "branch", deref(resp.Branch),
		"cost_usd", resp.CostUSD, "log_file", resp.LogFile, "summary", resp.Summary)
	if resp.Status != "success" {
		return "", r.fail(conflictAmbiguous)
	}
	if b := strings.TrimSpace(deref(resp.Branch)); b != "" && b != r.branch {
		logger.Error("conflict repair reported an unexpected branch", "reported", b)
		return "", r.fail(wrongFixBranch)
	}
	if ctx.Err() != nil {
		return "", gateCanceled
	}
	if deref(resp.Branch) != r.branch || resp.PRUrl != nil {
		return "", r.fail(conflictRepairFailed)
	}
	ready = true
	committed, err := merge.Commit(ctx)
	if err != nil {
		return "", r.mergeFailure(ctx, true, err)
	}
	co, err := r.verifyCheckout(ctx, r.workDir, r.repo, r.branch)
	if err != nil {
		return "", r.mergeFailure(ctx, true, err)
	}
	if co.HeadSHA != committed {
		if ctx.Err() != nil {
			return "", gateCanceled
		}
		logger.Error("checkout invalid after conflict repair", "err", err)
		return "", r.fail(conflictUnsafe)
	}
	if err := r.verifyResolution(ctx, r.workDir, mc.HeadSHA, mc.BaseSHA, co.HeadSHA); err != nil {
		if ctx.Err() != nil {
			return "", gateCanceled
		}
		logger.Error("refusing conflict resolution", "new_head", co.HeadSHA, "err", err)
		if errors.Is(err, git.ErrUnsafeResolution) {
			return "", r.fail(conflictVerifyRejected)
		}
		return "", r.fail(conflictCheckFailed)
	}
	return co.HeadSHA, gateRepaired
}

func (r *conflictRepairer) checkResolution(ctx context.Context, logger *slog.Logger, mc git.MergeCheck, head string) (string, gateResult) {
	for {
		failure, err := r.checks.run(ctx, head)
		if err != nil {
			return "", r.withholdChecked(err)
		}
		if failure == nil {
			return head, gateRepaired
		}
		name := failure.check.Name
		if r.checks.repairs >= maxCheckRepairs {
			return "", r.withholdChecked(fmt.Errorf("%w: check %q still fails on the conflict merge %s after %d check repairs: %w",
				errChecksFailed, name, head, r.checks.repairs, failure.result.Err()))
		}
		if err := shutdown.Admit(ctx); err != nil {
			return "", r.withholdChecked(fmt.Errorf("%w: check %q failed on the conflict merge %s and no check repair starts: %w",
				errChecksFailed, name, head, err))
		}
		r.checks.repairs++
		next, res := r.replaceResolution(ctx, logger, mc, head, *failure)
		if r.handoffRefused {
			r.checks.repairs--
		}
		if res != gateRepaired {
			return "", res
		}
		head = next
	}
}

func (r *conflictRepairer) withholdChecked(err error) gateResult {
	r.checkErr = err
	return gateChecksFailed
}

func (r *conflictRepairer) replaceResolution(ctx context.Context, logger *slog.Logger, mc git.MergeCheck, rejected string, failure checkFailure) (string, gateResult) {
	res := failure.result
	if r.replaceMerge == nil {
		return "", r.withholdChecked(fmt.Errorf("%w: check %q failed on the conflict merge %s, which cannot be replaced: %w",
			errChecksFailed, failure.check.Name, rejected, res.Err()))
	}
	logger = logger.With("check", failure.check.Name, "check_repair", r.checks.repairs, "max_check_repairs", maxCheckRepairs)
	prompt := prompts.ConflictCheckRepair{
		Conflict: buildConflictPrompt(r.task.conflict, r.subject, r.branch, r.prURL, mc, r.repairs, r.budget()),
		Replaced: rejected, Head: mc.HeadSHA, Base: mc.BaseSHA,
		Check:   prompts.Check{Name: failure.check.Name, Run: failure.check.Run},
		Failure: res.Err().Error(), Output: res.Output, OmittedBytes: res.OmittedBytes,
		Attempt: r.checks.repairs, MaxAttempts: maxCheckRepairs,
	}.Render()
	logger.Info("replacing the unpushed conflict merge to repair a failed check", "replaced", rejected, "head", mc.HeadSHA, "base", mc.BaseSHA)
	begin := func(ctx context.Context) (conflictMerge, error) { return r.replaceMerge(ctx, r.provider, mc, rejected) }
	resp, merge, gate := r.runCoder(ctx, logger, mc, prompt, r.repairs, begin)
	if gate != gateRepaired {
		return "", gate
	}
	head, gate := r.commitResolution(ctx, logger, mc, resp, merge)
	if gate != gateRepaired {
		return "", gate
	}
	logger.Info("replaced the conflict merge", "replaced", rejected, "new_head", head)
	return head, gateRepaired
}

func (r *conflictRepairer) pushConflict(ctx context.Context, logger *slog.Logger, previous, head string) gateResult {
	if r.checks != nil && r.checks.recovered && r.checks.approve != nil {
		if err := r.checks.approve(ctx); err != nil {
			if ctx.Err() != nil {
				return gateCanceled
			}
			logger.Warn("withholding the conflict resolution push: the issue approval could not be confirmed after the checks; the commits stay on the local branch",
				"branch", r.branch, "head", head, "err", err)
			r.failure = prWriteBlocked
			return gateBlocked
		}
	}
	return r.pushResolution(ctx, logger, previous, head)
}

func (r *conflictRepairer) withheldChecksAction(logger *slog.Logger) conflictAction {
	err := r.checkErr
	switch {
	case errors.Is(err, errCheckCanceled), shutdown.IsStopped(err), errors.Is(err, context.Canceled):
		logger.Warn("withholding the conflict resolution push during shutdown; the commits stay on the local branch", "branch", r.branch, "err", err)
		return conflictAction{stop: true, outcome: monitorCanceled}
	case errors.Is(err, errCheckStateUnconfirmed):
		logger.Error("withholding the conflict resolution push: the state before the host checks could not be confirmed; the commits stay on the local branch",
			"branch", r.branch, "err", err)
		return conflictAction{stop: true, outcome: monitorEscalated}
	}
	logger.Error("withholding the conflict resolution push: host checks did not pass; the commits stay on the local branch", "branch", r.branch, "err", err)
	return conflictAction{stop: true, outcome: monitorEscalated, escalate: conflictChecksFailed}
}
