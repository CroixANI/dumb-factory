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
	errCheckCanceled         = errors.New("host check canceled by shutdown")
	errCheckRepairPaused     = errors.New("check repair stopped by provider quota")
	errCheckApproval         = errors.New("confirm the issue approval")
)

type issueChecks struct {
	w           *issueWorker
	logger      *slog.Logger
	issue       *github.Issue
	workflow    string
	dir         string
	branch      string
	session     *issueCoderSession
	approve     func(context.Context) error
	reviewRound int
	ciAttempt   int
	repairs     int
	failedCheck string
}

type checkFailure struct {
	check  config.Check
	result repocmd.Result
}

func (w *issueWorker) newIssueChecks(logger *slog.Logger, issue *github.Issue, task taskPrompts, dir, branch string, session *issueCoderSession) *issueChecks {
	if len(w.cfg.Repository.DeclaredChecks()) == 0 {
		return nil
	}
	return &issueChecks{w: w, logger: logger, issue: issue, workflow: task.implement, dir: dir, branch: branch, session: session}
}

func (w *issueWorker) newReviewChecks(logger *slog.Logger, issue *github.Issue, workflow, dir, branch string, session *issueCoderSession, round int) *issueChecks {
	if issue == nil || issue.Number <= 0 || round <= 0 || len(w.cfg.Repository.DeclaredChecks()) == 0 {
		return nil
	}
	return &issueChecks{w: w, logger: logger, issue: issue, workflow: workflow, dir: dir, branch: branch, session: session, reviewRound: round}
}

func (w *issueWorker) newCIChecks(logger *slog.Logger, issue *github.Issue, workflow, dir, branch string, attempt int) *issueChecks {
	if issue == nil || issue.Number <= 0 || attempt <= 0 || len(w.cfg.Repository.DeclaredChecks()) == 0 {
		return nil
	}
	return &issueChecks{w: w, logger: logger, issue: issue, workflow: workflow, dir: dir, branch: branch, ciAttempt: attempt}
}

func (c *issueChecks) published() bool {
	return c.reviewRound > 0 || c.ciAttempt > 0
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
			return nil, fmt.Errorf("%w: check %q: %w", errCheckCanceled, check.Name, res.Err())
		}
		if res.Output != "" {
			c.logger.Warn("check output", append(attrs, "output", res.Output, "omitted_bytes", res.OmittedBytes)...)
		}
		c.failedCheck = check.Name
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
	var err error
	switch {
	case c.approve != nil:
		err = c.approve(ctx)
	case c.w.gate != nil:
		err = c.w.gate.authorizeLaunch(ctx, roleImplementation)
	}
	if err != nil {
		return fmt.Errorf("%w before the checks: %w", errCheckApproval, err)
	}
	return nil
}

func (c *issueChecks) verifyWorktree(ctx context.Context, head string) error {
	var err error
	if c.published() {
		err = c.w.wm.VerifyBranchWorktree(ctx, c.dir, c.w.cfg.Repo, c.branch, head)
	} else {
		_, err = c.w.wm.VerifyIssueBranch(ctx, c.issue.Number, c.w.cfg.Repo, c.branch, head)
	}
	if err != nil {
		return fmt.Errorf("verify the worktree before the checks: %w", err)
	}
	return nil
}

func (c *issueChecks) runLabel() string {
	switch {
	case c.reviewRound > 0:
		return fmt.Sprintf("issue-%d-review-fix-%d-check-repair-%d", c.issue.Number, c.reviewRound, c.repairs)
	case c.ciAttempt > 0:
		return fmt.Sprintf("issue-%d-ci-fix-%d-check-repair-%d", c.issue.Number, c.ciAttempt, c.repairs)
	}
	return fmt.Sprintf("issue-%d-check-repair-%d", c.issue.Number, c.repairs)
}

func (c *issueChecks) repair(ctx context.Context, head string, failure checkFailure) error {
	res := failure.result
	prompt := prompts.CheckRepair{
		Workflow: c.workflow, Branch: c.branch, Head: head,
		Check:   prompts.Check{Name: failure.check.Name, Run: failure.check.Run},
		Failure: res.Err().Error(), Output: res.Output, OmittedBytes: res.OmittedBytes,
		Attempt: c.repairs, MaxAttempts: maxCheckRepairs,
	}.Render()
	c.logger.Info("running coder to repair a failed check", "check", failure.check.Name, "branch", c.branch, "head", head,
		"check_repair", c.repairs, "max_check_repairs", maxCheckRepairs)
	resp, err := c.runRepairCoder(ctx, head, prompt)
	if ctx.Err() == nil && !c.published() {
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

func (c *issueChecks) runRepairCoder(ctx context.Context, head, prompt string) (*runner.CoderResult, error) {
	for attempt := 1; ; attempt++ {
		resp, provider, err := c.runRepairTurn(ctx, head, prompt)
		if err == nil || !isQuotaPause(err) || ctx.Err() != nil {
			return resp, err
		}
		g := c.w.gate
		if g == nil || g.once {
			return nil, fmt.Errorf("%w: %w", errCheckRepairPaused, err)
		}
		c.logger.Warn("check repair paused by provider quota; keeping worktree and check repair budget",
			"provider", provider, "check_repair", c.repairs, "max_check_repairs", maxCheckRepairs, "attempt", attempt, "worktree", c.dir)
		if err := g.waitAvailable(ctx, provider); err != nil {
			return nil, err
		}
		if err := c.w.revalidateAfterPause(ctx, c.logger, c.issue, c.dir); err != nil {
			return nil, err
		}
		if err := c.verifyWorktree(ctx, head); err != nil {
			return nil, fmt.Errorf("after a quota pause: %w", err)
		}
		c.logger.Info("resuming check repair after quota pause", "provider", provider, "check_repair", c.repairs, "attempt", attempt+1)
	}
}

func (c *issueChecks) runRepairTurn(ctx context.Context, head, prompt string) (*runner.CoderResult, string, error) {
	verify := func(ctx context.Context) error { return c.verifyWorktree(ctx, head) }
	if c.session != nil {
		resp, err := c.session.run(ctx, stepCheckRepair, c.issue.Number, c.dir, c.branch, head, prompt, verify)
		return resp, c.session.agent.Provider, err
	}
	coder := c.w.newCoder(c.runLabel(), c.logger)
	configureEdits(coder, c.w.cfg, c.w.wm, "")
	provider := canonicalProvider(coder.EffectiveProvider())
	var resp *runner.CoderResult
	err := c.w.gate.invoke(ctx, provider, roleCheckRepair, func(ctx context.Context) error {
		if err := verify(ctx); err != nil {
			return err
		}
		var err error
		resp, err = tracedCoderRun(ctx, coder, roleCheckRepair, provider, prompt, c.dir)
		return err
	})
	return resp, provider, err
}

func checksWithheldResult(logger *slog.Logger, published publication, branch string) Result {
	err := published.err
	switch {
	case errors.Is(err, errCheckCanceled):
		logger.Info("host check canceled by shutdown; it counts as neither a pass nor a failure and nothing is published", "branch", branch, "err", err)
		return ResultCanceled
	case shutdown.IsStopped(err), errors.Is(err, context.Canceled):
		logger.Warn("withholding publication during shutdown: no check repair starts; the commits stay on the local branch",
			"branch", branch, "err", err)
		return ResultCanceled
	case errors.Is(err, errCheckRepairPaused):
		logger.Warn("check repair stopped by provider quota; withholding publication; the commits stay on the local branch", "branch", branch, "err", err)
		return ResultFailed
	case published.supplied:
		logger.Error("host checks did not pass on the PR reported by the coder; it needs a human", "pr_url", published.url, "branch", branch, "err", err)
		return ResultEscalated
	}
	logger.Error("withholding publication: host checks did not pass; the commits stay on the local branch", "branch", branch, "err", err)
	return ResultFailed
}
