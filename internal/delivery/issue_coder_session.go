package delivery

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"

	"dumb-factory/internal/config"
	"dumb-factory/internal/git"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/runner/acp"
	"dumb-factory/internal/store"
)

type issueCoderSession struct {
	worker            *issueWorker
	live              *acp.CoderSession
	scope             store.AttemptScope
	agent             config.AgentConfig
	dir, branch, head string
}

func (w *issueWorker) coderScope(ctx context.Context, issue int) store.AttemptScope {
	run := filepath.Base(w.wm.RuntimeRoot())
	if tr := traceFrom(ctx); tr != nil {
		run = tr.sum.RunID
	}
	return store.AttemptScope{Repository: w.cfg.Repo, Issue: issue, Run: run, Role: "coder", Edit: true}
}

func (w *issueWorker) openIssueCoder(ctx context.Context, issue int, dir string) *issueCoderSession {
	if w.coderACP == nil {
		return nil
	}
	agent := w.cfg.Coder.ResolvedCoder()
	scope := w.coderScope(ctx, issue)
	live := acp.NewCoderSession(w.wm.RuntimeRoot(), scope, acp.Attempt{Dir: dir, Binary: agent.Binary, Model: agent.Model, Effort: agent.Effort}, w.coderACP)
	return &issueCoderSession{worker: w, scope: scope, agent: agent, dir: dir, live: live}
}

func (s *issueCoderSession) run(ctx context.Context, kind stepKind, issue int, dir, branch, head, prompt string, verify func(context.Context) error) (*runner.CoderResult, error) {
	w := s.worker
	role := roleImplementation
	newBranch := fmt.Sprintf("work/issue-%d-", issue)
	if kind == stepFix {
		role = roleFix
		newBranch = ""
	}
	var result *runner.CoderResult
	err := w.gate.invoke(ctx, s.agent.Provider, role, func(ctx context.Context) error {
		if w.coderScope(ctx, issue) != s.scope || w.cfg.Coder.ResolvedCoder() != s.agent || s.agent.Provider != runner.ProviderAntigravity || dir != s.dir ||
			branch != s.branch || head != s.head || (kind == stepFix && (!git.IsCommitID(head) || branch == "" || verify == nil)) {
			return errors.New("retained coder identity changed")
		}
		if verify != nil {
			if err := verify(ctx); err != nil {
				return err
			}
		}
		edits := w.wm.EditSession(s.scope.Repository, newBranch, s.agent.Provider)
		begin := func(ctx context.Context, dir string) (string, func(context.Context, []string, string) error, error) {
			actual, commit, err := edits.Begin(ctx, dir)
			if err != nil {
				return "", nil, err
			}
			if kind == stepFix && (actual != branch || edits.BaseHead() != head) {
				return "", nil, errors.New("retained coder checkout changed")
			}
			return actual, commit, nil
		}
		tr := traceFrom(ctx)
		step := tr.startStep(kind, s.agent.Provider, "", roundFrom(ctx))
		var report acp.Report
		var err error
		result, report, err = s.live.Code(ctx, prompt, begin)
		out := stepOutcome{status: outcomeStatus(err), acp: &report.Attempt, metrics: report.Metrics}
		if err == nil {
			out.status = result.Status
			if result.Status == "success" {
				s.branch, s.head = deref(result.Branch), edits.CommittedHead()
			}
		}
		if step != nil {
			step.model = report.Model
		}
		tr.finishStep(step, out)
		return err
	})
	if err != nil {
		err = errors.Join(err, s.live.Close())
	}
	return result, err
}
