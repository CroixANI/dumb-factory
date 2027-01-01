package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"dumb-factory/internal/config"
	"dumb-factory/internal/git"
	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
)

type implementationRun struct {
	w      *issueWorker
	logger *slog.Logger
	issue  *github.Issue
	dir    string
	base   string
	turn   *agentTurn
	edits  *git.EditSession

	headlessStarted bool
	waited          bool
}

func (w *issueWorker) runImplementation(ctx context.Context, logger *slog.Logger, issue *github.Issue, prompt, dir, base string,
	coder *runner.SubprocessCoder, turn *agentTurn, open sessionOpener,
) (_ *runner.CoderResult, _ *issueCoderSession, err error) {
	edits := w.wm.EditSession(w.cfg.Repo, fmt.Sprintf("work/issue-%d-", issue.Number), turn.provider(""))
	edits.Expect("", base)
	beginEditsAs(coder, edits)
	run := &implementationRun{w: w, logger: logger, issue: issue, dir: dir, base: base, turn: turn, edits: edits}
	begin := coder.BeginEdits
	coder.BeginEdits = func(ctx context.Context, dir string) (string, func(context.Context, []string, string) error, error) {
		branch, commit, err := begin(ctx, dir)
		run.headlessStarted = run.headlessStarted || err == nil
		return branch, commit, err
	}
	defer func() {
		if err != nil && !errors.Is(err, errCoderHandoff) && edits.Branch() == "" {
			_ = keepMovedCheckout(w.wm, logger, w.cfg.Repo, dir, "", base)
		}
	}()
	var session *issueCoderSession
	for {
		if !turn.usesACP() {
			resp, err := w.implementVerified(turn.enter(ctx), logger, issue, prompt, dir, coder, turn.provider(""), run.headlessSnapshot, run.verifyFreshHeadless)
			switch {
			case errors.Is(err, errCoderTransport):
				continue
			case ctx.Err() == nil && (errors.Is(err, errCheckoutUnsafe) || errors.Is(err, git.ErrCheckoutMoved)):
				err = w.refuseHandoff(logger, dir, err)
			}
			return resp, nil, err
		}
		if err := run.admitACP(ctx); err != nil {
			return nil, nil, err
		}
		if session == nil || session.agent != turn.agent {
			session = open(ctx, turn.agent, "", "")
		}
		session.edits = edits
		resp, err := session.run(turn.enter(ctx), stepImplement, issue.Number, dir, "", "", prompt, nil)
		retry, err := run.afterACP(ctx, err)
		if !retry {
			if ctx.Err() == nil && errors.Is(err, git.ErrCheckoutMoved) && !errors.Is(err, errCoderHandoff) {
				err = w.refuseHandoff(logger, dir, err)
			}
			return resp, session, err
		}
	}
}

func (r *implementationRun) headlessSnapshot(ctx context.Context, dir string) (git.ImplementationSnapshot, error) {
	snapshot, err := r.edits.ImplementationSnapshot(ctx, dir)
	if err != nil {
		err = fmt.Errorf("%w: %w", errCheckoutUnsafe, err)
	}
	return snapshot, err
}

func (r *implementationRun) verifyFreshHeadless(ctx context.Context, waited bool) error {
	if !waited && !r.waited {
		return nil
	}
	head := r.base
	if r.edits.Branch() != "" {
		head = r.edits.BaseHead()
	}
	if err := r.w.wm.VerifyHeadlessWorktree(ctx, r.dir, r.w.cfg.Repo, r.edits.Branch(), head); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("%w: %w", errCheckoutUnsafe, err)
	}
	return nil
}

func (r *implementationRun) admitACP(ctx context.Context) error {
	var err error
	if r.headlessStarted {
		err = fmt.Errorf("a headless attempt already uses branch %s, and a new ACP implementation needs a clean detached checkout", r.edits.Branch())
	} else {
		err = r.verifyUntouched(ctx)
	}
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return r.w.refuseHandoff(r.logger, r.dir, err)
}

func (r *implementationRun) verifyUntouched(ctx context.Context) error {
	if r.edits.Branch() == "" {
		return r.w.wm.VerifyIssueWorktree(ctx, r.issue.Number, r.w.cfg.Repo, r.base)
	}
	return r.w.wm.VerifyBranchWorktree(ctx, r.dir, r.w.cfg.Repo, r.edits.Branch(), r.edits.BaseHead())
}

func (r *implementationRun) verifyStoppedACP(ctx context.Context, err error, quota *runner.QuotaError) error {
	switch {
	case quota.Unreaped:
		return errors.New("a process of the interrupted ACP coder may still run")
	case errors.Is(err, errACPCommit):
		return errors.New("the interrupted ACP coder already reached its commit")
	}
	return r.verifyUntouched(ctx)
}

func (r *implementationRun) afterACP(ctx context.Context, err error) (bool, error) {
	quota, stopped := runner.AsQuotaError(err)
	skipped, changed := errors.Is(err, errProviderPaused), errors.Is(err, errCoderChanged)
	if ctx.Err() != nil || (!stopped && !skipped && !changed) {
		return false, err
	}
	if stopped && !skipped {
		if cause := r.verifyStoppedACP(ctx, err, quota); cause != nil {
			if ctx.Err() != nil {
				return false, ctx.Err()
			}
			return false, errors.Join(r.w.refuseHandoff(r.logger, r.dir, cause), err)
		}
	}
	r.waited = true
	if stopped || skipped {
		r.logger.Info("implementation waiting for provider quota pause; keeping slot, claim and worktree",
			"provider", r.turn.agent.Provider, "worktree", r.dir)
		if err := r.w.gate.waitAvailable(r.turn.enter(ctx), r.turn.agent.Provider); err != nil {
			return false, err
		}
	}
	if err := r.w.revalidateAfterPause(ctx, r.logger, r.issue, r.dir); err != nil {
		return false, err
	}
	if r.turn.refresh() {
		logCoderChange(r.logger, r.turn.agent, r.dir)
	}
	return true, nil
}

func logCoderChange(logger *slog.Logger, coder config.AgentConfig, dir string) {
	logger.Info("coder settings changed; the same step continues with the current coder",
		"provider", coder.Provider, "model", coder.Model, "effort", coder.Effort, "worktree", dir)
}
