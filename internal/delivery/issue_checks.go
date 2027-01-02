package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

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

type hostChecks struct {
	repository     *config.RepositoryConfig
	logger         *slog.Logger
	dir            string
	verifyCheckout func(ctx context.Context, head string) error
	approve        func(ctx context.Context) error
	sleep          func(context.Context, time.Duration) error
	recovered      bool
	repairs        int
	passed         string
	failedCheck    string
}

type issueChecks struct {
	*hostChecks
	w           *issueWorker
	issue       *github.Issue
	workflow    string
	branch      string
	session     *issueCoderSession
	openSession sessionOpener
	reviewRound int
	ciAttempt   int

	recheckPublished func(ctx context.Context) error
}

type checkFailure struct {
	check  config.Check
	result repocmd.Result
}

func (w *issueWorker) newIssueChecks(logger *slog.Logger, issue *github.Issue, task taskPrompts, dir, branch string, session *issueCoderSession) *issueChecks {
	if len(w.cfg.Repository.DeclaredChecks()) == 0 {
		return nil
	}
	host := w.newHostChecks(logger, dir, func(ctx context.Context, head string) error {
		_, err := w.wm.VerifyIssueBranch(ctx, issue.Number, w.cfg.Repo, branch, head)
		return err
	})
	return &issueChecks{hostChecks: host, w: w, issue: issue, workflow: task.implement, branch: branch, session: session}
}

func (w *issueWorker) newReviewChecks(logger *slog.Logger, issue *github.Issue, workflow, dir, branch string, session *issueCoderSession, round int) *issueChecks {
	if issue == nil || issue.Number <= 0 || round <= 0 || len(w.cfg.Repository.DeclaredChecks()) == 0 {
		return nil
	}
	host := w.newHostChecks(logger, dir, func(ctx context.Context, head string) error {
		return w.wm.VerifyBranchWorktree(ctx, dir, w.cfg.Repo, branch, head)
	})
	return &issueChecks{hostChecks: host, w: w, issue: issue, workflow: workflow, branch: branch, session: session, reviewRound: round}
}

func (w *issueWorker) newCIChecks(logger *slog.Logger, issue *github.Issue, workflow, dir, branch string, attempt int) *issueChecks {
	if issue == nil || issue.Number <= 0 || attempt <= 0 || len(w.cfg.Repository.DeclaredChecks()) == 0 {
		return nil
	}
	host := w.newHostChecks(logger, dir, func(ctx context.Context, head string) error {
		return w.wm.VerifyBranchWorktree(ctx, dir, w.cfg.Repo, branch, head)
	})
	return &issueChecks{hostChecks: host, w: w, issue: issue, workflow: workflow, branch: branch, ciAttempt: attempt}
}

func (c *issueChecks) published() bool {
	return c.reviewRound > 0 || c.ciAttempt > 0
}

func (w *issueWorker) newHostChecks(logger *slog.Logger, dir string, verifyCheckout func(ctx context.Context, head string) error) *hostChecks {
	host := &hostChecks{repository: w.cfg.Repository, logger: logger, dir: dir, verifyCheckout: verifyCheckout, sleep: w.checkSleep}
	if w.gate != nil {
		host.approve = func(ctx context.Context) error { return w.gate.authorizeLaunch(ctx, roleImplementation) }
	}
	return host
}

func checkRepairRefusal(supplied bool) string {
	if supplied {
		return "the coder published the pull request"
	}
	return ""
}

func (c *issueChecks) checkHead(ctx context.Context, head, noRepair string) (bool, error) {
	if head == c.passed {
		return false, nil
	}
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
	if err := c.repair(ctx, head, *failure); errors.Is(err, errCoderHandoff) || errors.Is(err, errPublishedStale) {
		c.repairs--
		return false, err
	} else if err != nil {
		return false, fmt.Errorf("%w: check repair %d of %d for check %q: %w", errChecksFailed, c.repairs, maxCheckRepairs, name, err)
	}
	return true, nil
}

func (c *hostChecks) run(ctx context.Context, head string) (*checkFailure, error) {
	if err := c.verify(ctx, head); err != nil {
		return nil, fmt.Errorf("%w: %w", errCheckStateUnconfirmed, err)
	}
	checks := c.repository.DeclaredChecks()
	r := repocmd.Runner{Dir: c.dir, Timeout: c.repository.EffectiveCheckTimeout()}
	for i, check := range checks {
		attrs := []any{"check", check.Name, "number", i + 1, "of", len(checks), "head", head}
		res, err := c.runCheck(ctx, head, r, check)
		if err != nil {
			c.failedCheck = check.Name
			return nil, err
		}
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
	c.passed = head
	return nil, nil
}

func (c *hostChecks) runCheck(ctx context.Context, head string, r repocmd.Runner, check config.Check) (repocmd.Result, error) {
	delays := [...]time.Duration{time.Second, 5 * time.Second}
	sleep := c.sleep
	if sleep == nil {
		sleep = shutdown.Sleep
	}
	for attempt := 0; ; attempt++ {
		res := tracedRepositoryCommand(ctx, roleCheck, check.Name, r, check.Run)
		if !res.TransientFailure() {
			return res, nil
		}
		if attempt == len(delays) {
			return res, fmt.Errorf("%w: check %q still blocked after %d retries: %w", errChecksFailed, check.Name, attempt, res.Err())
		}
		c.logger.Warn("retrying check after a transient failure", "check", check.Name, "head", head,
			"retry", attempt+1, "delay", delays[attempt], "err", res.Err(), "output", res.Output)
		if err := sleep(ctx, delays[attempt]); err != nil {
			return res, fmt.Errorf("%w: retry check %q: %w", errCheckCanceled, check.Name, err)
		}
		if err := c.verify(ctx, head); err != nil {
			return res, fmt.Errorf("%w: retry check %q: %w", errCheckStateUnconfirmed, check.Name, err)
		}
		if err := shutdown.Admit(ctx); err != nil {
			return res, fmt.Errorf("%w: retry check %q: %w", errCheckCanceled, check.Name, err)
		}
	}
}

func (c *hostChecks) verify(ctx context.Context, head string) error {
	if err := c.verifyWorktree(ctx, head); err != nil {
		return err
	}
	if c.approve != nil {
		if err := c.approve(ctx); err != nil {
			return fmt.Errorf("%w before the checks: %w", errCheckApproval, err)
		}
	}
	return nil
}

func (c *hostChecks) verifyWorktree(ctx context.Context, head string) error {
	if err := c.verifyCheckout(ctx, head); err != nil {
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
	turn := c.w.gate.coderTurn(ctx).withSessions(c.openSession)
	interrupted := false
	for attempt := 1; ; attempt++ {
		resp, provider, err := c.runRepairTurn(ctx, turn, head, prompt, attempt > 1)
		if writersMayRun(err) {
			return nil, errors.Join(refuseRunningWriters(c.w, c.logger, c.dir), ctx.Err())
		}
		if errors.Is(err, errCoderChanged) {
			c.logger.Info("coder settings changed before launch; rechecking the check repair", "check_repair", c.repairs)
			if err := c.recheckRepair(ctx, turn, head, interrupted); err != nil {
				return nil, err
			}
			continue
		}
		if turn != nil && errors.Is(err, git.ErrCheckoutMoved) && ctx.Err() == nil {
			return nil, c.w.refuseHandoff(c.logger, c.dir, err)
		}
		if err == nil || !isQuotaPause(err) || ctx.Err() != nil {
			return resp, err
		}
		g := c.w.gate
		if g == nil || g.once {
			return nil, fmt.Errorf("%w: %w", errCheckRepairPaused, err)
		}
		c.logger.Warn("check repair paused by provider quota; keeping worktree and check repair budget",
			"provider", provider, "check_repair", c.repairs, "max_check_repairs", maxCheckRepairs, "attempt", attempt, "worktree", c.dir)
		if !errors.Is(err, errProviderPaused) {
			interrupted = true
			if turn != nil && c.session != nil {
				if err := c.w.admitHandoff(ctx, c.logger, c.dir, c.branch, head); err != nil {
					return nil, err
				}
			}
		}
		if err := g.waitAvailable(turn.enter(ctx), provider); err != nil {
			return nil, err
		}
		if err := c.recheckRepair(ctx, turn, head, interrupted); err != nil {
			return nil, err
		}
		provider = turn.provider(provider)
		c.logger.Info("resuming check repair after quota pause", "provider", provider, "check_repair", c.repairs, "attempt", attempt+1)
	}
}

func (c *issueChecks) recheckRepair(ctx context.Context, turn *agentTurn, head string, interrupted bool) error {
	if err := c.revalidate(ctx); err != nil {
		if turn != nil && interrupted && ctx.Err() == nil {
			if cause := c.verifyWorktree(ctx, head); cause != nil {
				err = errors.Join(err, c.w.wm.Hold(c.dir, cause.Error()))
			}
		}
		return err
	}
	if turn.refresh() {
		logCoderChange(c.logger, turn.agent, c.dir)
	}
	if interrupted && c.openSession != nil && (c.session != nil || turn.usesACP()) {
		if err := c.w.admitHandoff(ctx, c.logger, c.dir, c.branch, head); err != nil {
			return err
		}
	}
	if err := c.verifyContinued(ctx, turn, head); err != nil {
		return fmt.Errorf("after a pause: %w", err)
	}
	return nil
}

func (c *issueChecks) revalidate(ctx context.Context) error {
	if !c.published() {
		return c.w.revalidateAfterPause(ctx, c.logger, c.issue, c.dir)
	}
	if c.recheckPublished == nil {
		return errors.New("the check repair cannot revalidate its published pull request")
	}
	return c.recheckPublished(ctx)
}

func (c *issueChecks) verifyContinued(ctx context.Context, turn *agentTurn, head string) error {
	err := c.verifyWorktree(ctx, head)
	if err == nil || turn == nil || ctx.Err() != nil {
		return err
	}
	return c.w.refuseHandoff(c.logger, c.dir, err)
}

func (c *issueChecks) runRepairTurn(ctx context.Context, turn *agentTurn, head, prompt string, continued bool) (*runner.CoderResult, string, error) {
	if turn != nil {
		session, err := selectSession(ctx, c.session, turn, c.openSession, c.branch, head)
		c.session = session
		if err != nil {
			return nil, turn.provider(""), err
		}
		ctx = turn.enter(ctx)
	}
	verify := func(ctx context.Context) error { return c.verifyWorktree(ctx, head) }
	if continued {
		verify = func(ctx context.Context) error { return c.verifyContinued(ctx, turn, head) }
	}
	if c.session != nil {
		resp, err := c.session.run(ctx, stepCheckRepair, c.issue.Number, c.dir, c.branch, head, prompt, verify)
		return resp, c.session.agent.Provider, err
	}
	coder := c.w.newCoder(c.runLabel(), c.logger)
	configureEdits(coder, c.w.cfg, c.w.wm, "")
	provider := turn.provider(canonicalProvider(coder.EffectiveProvider()))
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
