package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"dumb-factory/internal/config"
	"dumb-factory/internal/git"
	"dumb-factory/internal/github"
	"dumb-factory/internal/prompts"
	"dumb-factory/internal/repocmd"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/shutdown"
	"dumb-factory/internal/store"
)

const maxCheckRepairs = 2

var (
	errChecksFailed          = errors.New("host checks did not pass")
	errCheckStateUnconfirmed = errors.New("state before the host checks could not be confirmed")
)

type issueChecks struct {
	w       *issueWorker
	logger  *slog.Logger
	issue   *github.Issue
	task    taskPrompts
	dir     string
	branch  string
	session *issueCoderSession
	repairs int
}

type checkFailure struct {
	check  config.Check
	result repocmd.Result
}

func (w *issueWorker) newIssueChecks(logger *slog.Logger, issue *github.Issue, task taskPrompts, dir, branch string, session *issueCoderSession) *issueChecks {
	if len(w.cfg.Repository.DeclaredChecks()) == 0 {
		return nil
	}
	return &issueChecks{w: w, logger: logger, issue: issue, task: task, dir: dir, branch: branch, session: session}
}

func checkRepairRefusal(supplied bool, gate gateResult) string {
	switch {
	case supplied:
		return "the coder published the pull request"
	case gate == gateRepaired:
		return "the head is a conflict merge"
	}
	return ""
}

func (c *issueChecks) checkHead(ctx context.Context, head, noRepair string) (bool, error) {
	failure, err := c.run(ctx, head)
	if err != nil || failure == nil {
		return false, err
	}
	name := failure.check.Name
	switch {
	case noRepair != "":
		return false, fmt.Errorf("%w: check %q failed on %s and takes no check repair because %s: %w", errChecksFailed, name, head, noRepair, failure.result.Err())
	case c.repairs >= maxCheckRepairs:
		return false, fmt.Errorf("%w: check %q still fails on %s after %d check repairs: %w", errChecksFailed, name, head, c.repairs, failure.result.Err())
	}
	if err := shutdown.Admit(ctx); err != nil {
		return false, fmt.Errorf("%w: check %q failed on %s and no check repair starts: %w", errChecksFailed, name, head, err)
	}
	c.repairs++
	if err := c.repair(ctx, head, *failure); err != nil {
		return false, fmt.Errorf("%w: check repair %d of %d for check %q: %w", errChecksFailed, c.repairs, maxCheckRepairs, name, err)
	}
	return true, nil
}

func (c *issueChecks) run(ctx context.Context, head string) (*checkFailure, error) {
	if err := c.verify(ctx, head); err != nil {
		return nil, fmt.Errorf("%w: %w", errCheckStateUnconfirmed, err)
	}
	checks := c.w.cfg.Repository.DeclaredChecks()
	r := repocmd.Runner{Dir: c.dir, Timeout: c.w.cfg.Repository.EffectiveCheckTimeout()}
	for i, check := range checks {
		attrs := []any{"check", check.Name, "number", i + 1, "of", len(checks), "head", head}
		res := tracedRepositoryCommand(ctx, roleCheck, check.Name, r, check.Run)
		switch {
		case res.Passed():
			c.logger.Info("check passed", append(attrs, "duration", res.Duration().String())...)
			continue
		case res.Outcome == repocmd.Canceled:
			c.logger.Info("check stopped by shutdown", attrs...)
			return nil, fmt.Errorf("check %q: %w: %w", check.Name, context.Canceled, res.Err())
		}
		if res.Output != "" {
			c.logger.Warn("check output", append(attrs, "output", res.Output, "omitted_bytes", res.OmittedBytes)...)
		}
		if len(res.Changed) > 0 || res.Cause != nil {
			return nil, fmt.Errorf("%w: check %q: %w", errChecksFailed, check.Name, res.Err())
		}
		c.logger.Warn("check failed", append(attrs, "err", res.Err())...)
		return &checkFailure{check: check, result: res}, nil
	}
	return nil, nil
}

func (c *issueChecks) verify(ctx context.Context, head string) error {
	if err := c.verifyWorktree(ctx, head); err != nil {
		return err
	}
	if c.w.gate != nil {
		if err := c.w.gate.authorizeLaunch(ctx, roleImplementation); err != nil {
			return fmt.Errorf("confirm the issue approval before the checks: %w", err)
		}
	}
	return nil
}

func (c *issueChecks) verifyWorktree(ctx context.Context, head string) error {
	if _, err := c.w.wm.VerifyIssueBranch(ctx, c.issue.Number, c.w.cfg.Repo, c.branch, head); err != nil {
		return fmt.Errorf("verify the worktree before the checks: %w", err)
	}
	return nil
}

func (c *issueChecks) repair(ctx context.Context, head string, failure checkFailure) error {
	res := failure.result
	prompt := prompts.CheckRepair{
		Workflow: c.task.implement, Branch: c.branch, Head: head,
		Check:   prompts.Check{Name: failure.check.Name, Run: failure.check.Run},
		Failure: res.Err().Error(), Output: res.Output, OmittedBytes: res.OmittedBytes,
		Attempt: c.repairs, MaxAttempts: maxCheckRepairs,
	}.Render()
	c.logger.Info("running coder to repair a failed check", "check", failure.check.Name, "branch", c.branch, "head", head,
		"check_repair", c.repairs, "max_check_repairs", maxCheckRepairs)
	verify := func(ctx context.Context) error { return c.verifyWorktree(ctx, head) }
	var resp *runner.CoderResult
	var err error
	if c.session != nil {
		resp, err = c.session.run(ctx, stepCheckRepair, c.issue.Number, c.dir, c.branch, head, prompt, verify)
	} else {
		coder := c.w.newCoder(fmt.Sprintf("issue-%d-check-repair-%d", c.issue.Number, c.repairs), c.logger)
		configureEdits(coder, c.w.cfg, c.w.wm, "")
		provider := canonicalProvider(coder.EffectiveProvider())
		err = c.w.gate.invoke(ctx, provider, roleCheckRepair, func(ctx context.Context) error {
			if err := verify(ctx); err != nil {
				return err
			}
			var err error
			resp, err = tracedCoderRun(ctx, coder, roleCheckRepair, provider, prompt, c.dir)
			return err
		})
	}
	if ctx.Err() == nil {
		traceFrom(ctx).stage(store.StagePublishingPR)
	}
	if err != nil {
		return err
	}
	switch {
	case resp == nil || resp.Status != "success":
		return errors.New("the check repair coder did not succeed")
	case deref(resp.Branch) != "" && deref(resp.Branch) != c.branch:
		return fmt.Errorf("the check repair coder reported branch %q instead of %q", deref(resp.Branch), c.branch)
	case deref(resp.PRUrl) != "":
		return errors.New("the check repair coder reported a pull request")
	}
	if err := git.VerifyRepairCheckout(ctx, c.dir, c.w.cfg.Repo, c.branch, head); err != nil {
		return err
	}
	co, err := git.VerifyCheckout(ctx, c.dir, c.w.cfg.Repo, c.branch)
	if err != nil {
		return err
	}
	if co.HeadSHA == head {
		c.logger.Warn("check repair produced no commit", "check", failure.check.Name, "head", head, "check_repair", c.repairs)
		return nil
	}
	c.logger.Info("check repair committed", "check", failure.check.Name, "head", head, "new_head", co.HeadSHA, "check_repair", c.repairs)
	return nil
}

func checksWithheldResult(logger *slog.Logger, published publication, branch string) Result {
	err := published.err
	switch {
	case errors.Is(err, context.Canceled):
		return workError(logger, "host checks stopped", err, "branch", branch)
	case shutdown.IsStopped(err):
		logger.Warn("withholding publication during shutdown: a check failed and no check repair starts; the commits stay on the local branch",
			"branch", branch, "err", err)
		return ResultCanceled
	case published.supplied:
		logger.Error("host checks did not pass on the PR reported by the coder; it needs a human", "pr_url", published.url, "branch", branch, "err", err)
		return ResultEscalated
	}
	logger.Error("withholding publication: host checks did not pass; the commits stay on the local branch", "branch", branch, "err", err)
	return ResultFailed
}
