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

var errACPCommit = errors.New("ACP host commit failed")

type issueCoderSession struct {
	agentSelection
	worker            *issueWorker
	live              *acp.CoderSession
	scope             store.AttemptScope
	dir, branch, head string
	edits             *git.EditSession
	endIdle           func()
	idleErr           error
}

type sessionOpener func(ctx context.Context, agent config.AgentConfig, branch, head string) *issueCoderSession

type coderSessions struct {
	worker *issueWorker
	issue  int
	dir    string
	opened []*issueCoderSession
}

func (c *coderSessions) open(ctx context.Context, agent config.AgentConfig, branch, head string) *issueCoderSession {
	session := c.worker.openSession(ctx, agent, c.issue, c.dir)
	session.branch, session.head = branch, head
	c.opened = append(c.opened, session)
	return session
}

func (c *coderSessions) openStartup(ctx context.Context) *issueCoderSession {
	session := c.worker.openIssueCoder(ctx, c.issue, c.dir)
	if session != nil {
		c.opened = append(c.opened, session)
	}
	return session
}

func (c *coderSessions) close() error {
	var err error
	for _, session := range c.opened {
		err = errors.Join(err, session.close())
	}
	return err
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
	return w.openSession(ctx, w.cfg.Coder.ResolvedCoder(), issue, dir)
}

func (w *issueWorker) openSession(ctx context.Context, agent config.AgentConfig, issue int, dir string) *issueCoderSession {
	return &issueCoderSession{worker: w, scope: w.coderScope(ctx, issue), agentSelection: agentSelection{agent: agent}, dir: dir}
}

func (w *issueWorker) coderLauncher() acp.Launcher {
	if w.coderACP != nil {
		return w.coderACP
	}
	return acp.NativeCommand
}

func (t *agentTurn) bind(session *issueCoderSession) *issueCoderSession {
	session.agentSelection = t.agentSelection
	return session
}

func (s *issueCoderSession) expectedAgent(ctx context.Context) agentSelection {
	if turn := agentTurnFrom(ctx); turn != nil {
		return turn.agentSelection
	}
	return agentSelection{agent: s.worker.cfg.Coder.ResolvedCoder()}
}

func (s *issueCoderSession) watchIdle(ctx context.Context) {
	turn := agentTurnFrom(ctx)
	if turn == nil || turn.live == nil || s.live == nil {
		return
	}
	stop, stopped := make(chan struct{}), make(chan struct{})
	s.endIdle = func() {
		close(stop)
		<-stopped
		s.endIdle = nil
	}
	watched := &agentTurn{role: turn.role, live: turn.live, agentSelection: s.agentSelection}
	go func() {
		defer close(stopped)
		for {
			changes := watched.live.Changes()
			if watched.verifyLaunch() != nil {
				s.idleErr = s.live.Close()
				s.live = nil
				return
			}
			select {
			case <-stop:
				return
			case <-changes:
			}
		}
	}()
}

func (s *issueCoderSession) leaveIdle() error {
	if s.endIdle != nil {
		s.endIdle()
	}
	err := s.idleErr
	s.idleErr = nil
	return err
}

func (s *issueCoderSession) close() error {
	err := s.leaveIdle()
	if s.live == nil {
		return err
	}
	err = errors.Join(err, s.live.Close())
	s.live = nil
	return err
}

func (s *issueCoderSession) run(ctx context.Context, kind stepKind, issue int, dir, branch, head, prompt string, verify func(context.Context) error) (*runner.CoderResult, error) {
	if err := s.leaveIdle(); err != nil {
		return nil, err
	}
	w := s.worker
	role := roleImplementation
	newBranch := fmt.Sprintf("work/issue-%d-", issue)
	continued := kind != stepImplement
	switch kind {
	case stepFix:
		role, newBranch = roleFix, ""
	case stepCheckRepair:
		role, newBranch = roleCheckRepair, ""
	case stepImplement:
	default:
		return nil, fmt.Errorf("unsupported retained coder step %s", kind.stageID)
	}
	var result *runner.CoderResult
	err := w.gate.invoke(ctx, s.agent.Provider, role, func(ctx context.Context) error {
		if w.coderScope(ctx, issue) != s.scope || s.expectedAgent(ctx) != s.agentSelection || s.agent.Provider != runner.ProviderAntigravity || dir != s.dir ||
			branch != s.branch || head != s.head || (continued && (!git.IsCommitID(head) || branch == "" || verify == nil)) {
			return errors.New("retained coder identity changed")
		}
		if verify != nil {
			if err := verify(ctx); err != nil {
				return err
			}
		}
		edits := s.edits
		if edits == nil {
			edits = w.wm.CleanEditSession(s.scope.Repository, newBranch, s.agent.Provider)
		} else {
			edits.Attempt(s.agent.Provider, true)
		}
		begin := func(ctx context.Context, dir string) (string, func(context.Context, []string, string) error, error) {
			actual, commit, err := edits.Begin(ctx, dir)
			if err != nil {
				return "", nil, err
			}
			if continued && (actual != branch || edits.BaseHead() != head) {
				return "", nil, errors.New("retained coder checkout changed")
			}
			return actual, commit, nil
		}
		tr := traceFrom(ctx)
		ctx, step := tr.startStepAtLaunch(ctx, kind, s.agent.Provider, "", roundFrom(ctx), &store.AgentSettings{Model: s.agent.Model, Effort: s.agent.Effort})
		var report acp.Report
		var err error
		if s.live == nil {
			settings := acp.Attempt{
				Dir: s.dir, Binary: s.agent.Binary, Model: s.agent.Model, Effort: s.agent.Effort,
				HostChecks: len(w.cfg.Repository.DeclaredChecks()) > 0,
			}
			s.live = acp.NewCoderSession(w.wm.RuntimeRoot(), s.scope, settings, w.coderLauncher())
		}
		result, report, err = s.live.Code(ctx, prompt, begin)
		out := stepOutcome{status: outcomeStatus(err), acp: &report.Attempt, metrics: report.Metrics}
		if err == nil {
			out.status = result.Status
			if result.Status == "success" {
				s.branch, s.head = deref(result.Branch), edits.CommittedHead()
			}
		}
		started := step(err)
		tr.stepModel(started, report.Model)
		tr.finishStep(started, out)
		if err != nil && report.Attempt.FailurePhase == "commit" {
			return errors.Join(errACPCommit, err)
		}
		return err
	})
	if err != nil {
		return result, errors.Join(err, s.close())
	}
	s.edits = nil
	s.watchIdle(ctx)
	return result, nil
}
