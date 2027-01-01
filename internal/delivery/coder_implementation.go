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
}

func (w *issueWorker) runImplementation(ctx context.Context, logger *slog.Logger, issue *github.Issue, prompt, dir, base string,
	coder *runner.SubprocessCoder, turn *agentTurn, open sessionOpener,
) (*runner.CoderResult, *issueCoderSession, error) {
	edits := w.wm.EditSession(w.cfg.Repo, fmt.Sprintf("work/issue-%d-", issue.Number), turn.provider(""))
	beginEditsAs(coder, edits)
	run := implementationRun{w: w, logger: logger, issue: issue, dir: dir, base: base, turn: turn, edits: edits}
	headlessStarted := false
	var session *issueCoderSession
	for {
		if !turn.usesACP() {
			resp, err := w.implement(turn.enter(ctx), logger, issue, prompt, dir, coder, turn.provider(""), edits.ImplementationSnapshot)
			if !errors.Is(err, errCoderTransport) {
				return resp, nil, err
			}
			headlessStarted = edits.Branch() != ""
			continue
		}
		if err := run.admitACP(ctx, headlessStarted); err != nil {
			return nil, nil, err
		}
		if session == nil || session.agent != turn.agent {
			session = open(ctx, turn.agent, "", "")
		}
		session.edits = edits
		resp, err := session.run(turn.enter(ctx), stepImplement, issue.Number, dir, "", "", prompt, nil)
		retry, err := run.afterACP(ctx, err)
		if !retry {
			return resp, session, err
		}
	}
}

func (r implementationRun) admitACP(ctx context.Context, headlessStarted bool) error {
	var err error
	switch {
	case headlessStarted:
		err = fmt.Errorf("a headless attempt already uses branch %s, and a new ACP implementation needs a clean detached checkout", r.edits.Branch())
	case r.edits.Branch() != "":
		err = r.verifyUntouched(ctx)
	default:
		err = r.w.wm.VerifyIssueWorktree(ctx, r.issue.Number, r.w.cfg.Repo, r.base)
	}
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return r.w.refuseHandoff(r.logger, r.dir, err)
}

func (r implementationRun) verifyUntouched(ctx context.Context) error {
	return r.w.wm.VerifyBranchWorktree(ctx, r.dir, r.w.cfg.Repo, r.edits.Branch(), r.edits.BaseHead())
}

func (r implementationRun) afterACP(ctx context.Context, err error) (bool, error) {
	skipped, changed := errors.Is(err, errProviderPaused), errors.Is(err, errCoderChanged)
	if ctx.Err() != nil || (!skipped && !changed) {
		if _, quota := runner.AsQuotaError(err); quota && ctx.Err() == nil {
			if cause := r.verifyUntouched(ctx); cause != nil && ctx.Err() == nil {
				return false, errors.Join(r.w.refuseHandoff(r.logger, r.dir, cause), err)
			}
		}
		return false, err
	}
	if skipped {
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
