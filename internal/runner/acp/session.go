package acp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"dumb-factory/internal/git"
	"dumb-factory/internal/hostcmd"
	agentlaunch "dumb-factory/internal/launch"
	"dumb-factory/internal/shutdown"
)

const operationTimeout = 30 * time.Minute

var errSessionClosed = errors.New("ACP session closed")

type session struct {
	client     client
	cmd        *exec.Cmd
	tree       *hostcmd.ProcessTree
	input      io.WriteCloser
	output     io.ReadCloser
	readerDone chan struct{}
	stopReader chan struct{}
	turns      chan turnRequest
	cancel     context.CancelCauseFunc
	done       chan struct{}
	err        error
}

type turnRequest struct {
	ctx        context.Context
	assignment string
	gate       turnGate
	report     *Report
	result     chan error
}

func openSession(ctx context.Context, a Attempt, policy sessionPolicy, launch Launcher, report *Report) (*session, error) {
	if launch == nil {
		return nil, errors.New("missing ACP launcher")
	}
	if !filepath.IsAbs(a.Dir) || (policy == reviewPolicy && (!git.IsCommitID(a.Head) || !git.IsCommitID(a.MergeBase))) {
		return nil, errors.New("invalid ACP checkout")
	}
	var checkout os.FileInfo
	if policy == coderPolicy {
		var err error
		a.Dir, checkout, err = coderCheckout(a.Dir)
		if err != nil {
			return nil, err
		}
		if a.verifiedDir != nil && !os.SameFile(a.verifiedDir, checkout) {
			return nil, errors.New("ACP coder checkout changed")
		}
	}
	if a.Server.Name == "" || !filepath.IsAbs(a.Server.Command) {
		return nil, errors.New("invalid ACP submission server")
	}
	if a.Server.Args == nil {
		a.Server.Args = []string{}
	}
	if a.Server.Env == nil {
		a.Server.Env = []EnvVar{}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	report.Attempt.FailurePhase = "launch"
	cmd, err := launch(ctx, a, "acp", "--sandbox")
	if err != nil {
		return nil, fmt.Errorf("prepare ACP command: %w", err)
	}
	if cmd == nil {
		return nil, errors.New("missing ACP process")
	}
	input, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		_ = input.Close()
		return nil, err
	}
	cmd.Stderr = nil
	tree := hostcmd.NewProcessTree(cmd)
	if err := agentlaunch.StartSession(ctx, tree); err != nil {
		_ = input.Close()
		_ = output.Close()
		closeChildPipes(cmd)
		return nil, fmt.Errorf("start ACP: %w", err)
	}
	a.Assignment = ""
	s := &session{
		cmd: cmd, tree: tree, input: input, output: output,
		client:     client{Attempt: a, policy: policy, checkout: checkout, report: report, input: input, frames: make(chan frame)},
		readerDone: make(chan struct{}), stopReader: make(chan struct{}),
		turns: make(chan turnRequest), done: make(chan struct{}),
	}
	go func() {
		defer close(s.readerDone)
		readFrames(output, s.client.frames, s.stopReader)
	}()
	err = s.operation(ctx, s.client.handshake)
	if err != nil {
		return nil, err
	}
	ctx, s.cancel = context.WithCancelCause(ctx)
	go s.serve(ctx, *report)
	return s, nil
}

func closeChildPipes(cmd *exec.Cmd) {
	for _, end := range []any{cmd.Stdin, cmd.Stdout} {
		if pipe, ok := end.(io.Closer); ok {
			_ = pipe.Close()
		}
	}
}

func (s *session) kill() {
	_ = s.tree.Kill()
	_ = s.input.Close()
	_ = s.output.Close()
}

func (s *session) operation(parent context.Context, run func() error) error {
	ctx, cancel := context.WithTimeout(parent, operationTimeout)
	defer cancel()
	s.client.ctx = ctx
	defer func() {
		s.client.ctx, s.client.gate, s.client.report = nil, nil, nil
	}()
	finished := make(chan struct{})
	defer close(finished)
	stop := context.AfterFunc(ctx, func() {
		timer := time.NewTimer(shutdownGrace)
		defer timer.Stop()
		select {
		case <-finished:
		case <-timer.C:
			s.kill()
		}
	})
	defer stop()
	err := ctx.Err()
	if err == nil {
		err = run()
	}
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	if err != nil {
		err = s.shutdown(err, false)
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	return err
}

func (s *session) serve(ctx context.Context, setup Report) {
	defer close(s.done)
	defer s.cancel(nil)
	for {
		select {
		case <-ctx.Done():
			cause := context.Cause(ctx)
			if errors.Is(cause, errSessionClosed) {
				cause = nil
			}
			s.err = s.shutdown(cause, cause == nil)
			return
		case f := <-s.client.frames:
			s.err = s.shutdown(idleError(f), false)
			return
		case turn := <-s.turns:
			turn.report.Attempt.Version = setup.Attempt.Version
			turn.report.Attempt.SessionID = setup.Attempt.SessionID
			turn.report.Model = setup.Model
			turn.report.Attempt.Effort = setup.Attempt.Effort
			s.err = s.runTurn(ctx, turn)
			turn.result <- s.err
			if s.err != nil {
				return
			}
		}
	}
}

func (s *session) runTurn(owner context.Context, turn turnRequest) error {
	select {
	case f := <-s.client.frames:
		if err := s.shutdown(idleError(f), false); err != nil {
			return err
		}
		return errSessionClosed
	default:
	}
	s.client.report, s.client.gate = turn.report, turn.gate
	ctx, cancel := context.WithCancel(turn.ctx)
	defer cancel()
	stop := context.AfterFunc(owner, cancel)
	defer stop()
	err := s.operation(ctx, func() error {
		if err := owner.Err(); err != nil {
			return err
		}
		return s.client.turn(turn.assignment)
	})
	if err != nil && owner.Err() != nil {
		return owner.Err()
	}
	return err
}

func idleError(f frame) error {
	if errors.Is(f.err, io.EOF) {
		return nil
	}
	return errors.New("unexpected ACP output outside a turn")
}

func (s *session) shutdown(cause error, expectEOF bool) error {
	timer := time.AfterFunc(shutdownGrace, s.kill)
	defer timer.Stop()
	c := &s.client
	if cause != nil && c.session != "" && c.ctx != nil {
		err := c.send(object{"method": "session/cancel", "params": object{"sessionId": c.session}})
		if err == nil && errors.Is(cause, errDenied) {
			c.finishPermissions()
		}
	}
	_ = s.input.Close()
	if expectEOF {
		cause = idleError(<-c.frames)
	}
	close(s.stopReader)
	_ = s.output.Close()
	<-s.readerDone
	err := s.cmd.Wait()
	if cause != nil {
		_ = s.tree.Kill()
	}
	s.tree.Close()
	if cause != nil {
		return cause
	}
	if err != nil {
		return fmt.Errorf("ACP shutdown: %w", err)
	}
	return nil
}

func (s *session) prompt(ctx context.Context, assignment string, gate turnGate, report *Report) error {
	return s.promptAdmitted(ctx, assignment, gate, report, func(submit func() error) error { return submit() })
}

func (s *session) promptAdmitted(ctx context.Context, assignment string, gate turnGate, report *Report, admit func(func() error) error) error {
	if err := s.client.policy.validateAssignment(assignment); err != nil {
		return err
	}
	if err := shutdown.Admit(ctx); err != nil {
		return err
	}
	turn := turnRequest{ctx: ctx, assignment: assignment, gate: gate, report: report, result: make(chan error)}
	err := admit(func() error {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-s.done:
			if s.err != nil {
				return s.err
			}
			return errSessionClosed
		case s.turns <- turn:
			return nil
		}
	})
	if err != nil {
		return err
	}
	return <-turn.result
}

func (s *session) close() error {
	s.cancel(errSessionClosed)
	<-s.done
	return s.err
}
