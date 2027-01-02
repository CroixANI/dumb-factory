package codex

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"dumb-factory/internal/hostcmd"
	"dumb-factory/internal/launch"
	"dumb-factory/internal/runner"
)

const (
	appServerArg  = "app-server"
	clientName    = "dumb-factory"
	clientVersion = "0"
	shutdownGrace = 2 * time.Second
	exitGrace     = 10 * time.Second
	survivorLimit = 2 * time.Second
)

var (
	errInvalidLaunch   = errors.New("invalid Codex App Server executable or working directory")
	errUnsupportedPeer = errors.New("unsupported Codex App Server peer")
	errForcedStop      = errors.New("forced stop of Codex App Server after its input closed")
	errServerExit      = errors.New("unsuccessful exit of Codex App Server")
	ErrProcessCleanup  = errors.New("unverified stop of Codex App Server processes")
	errServerAlive     = errors.New("no exit of Codex App Server after its forced stop")

	peerAgent         = regexp.MustCompile(`^[A-Za-z0-9_.-]+/([0-9]+\.[0-9]+\.[0-9]+)(?: |$)`)
	supportedVersions = map[string]bool{"0.177.3": true}
)

type Launch struct {
	Executable string
	Dir        string
	Config     []string
}

func (l Launch) args() []string {
	args := make([]string, 0, 2*len(l.Config)+1)
	for _, override := range l.Config {
		args = append(args, configFlag, override)
	}
	return append(args, appServerArg)
}

type clientInfo struct {
	Name    string `json:"name"`
	Title   string `json:"title"`
	Version string `json:"version"`
}

type initializeParams struct {
	ClientInfo clientInfo `json:"clientInfo"`
}

type initializeResult struct {
	UserAgent string `json:"userAgent"`
}

type server struct {
	conn     *conn
	cmd      *exec.Cmd
	tree     *hostcmd.ProcessTree
	killTree func() error
	stopTree func(time.Duration) error
	input    io.WriteCloser
	output   io.ReadCloser
	version  string

	release func() bool
	mu      sync.Mutex
	grace   *time.Timer
	due     time.Time
	killErr error
	forced  atomic.Bool
	closed  sync.Once
	err     error
}

func start(ctx context.Context, l Launch) (*server, error) {
	s, err := spawn(ctx, l)
	if err != nil {
		return nil, err
	}
	if err := s.handshake(ctx); err != nil {
		return nil, err
	}
	return s, nil
}

func spawn(ctx context.Context, l Launch) (*server, error) {
	if err := ctx.Err(); err != nil {
		return nil, &runner.NotStartedError{Err: fmt.Errorf("start Codex App Server: %w", err)}
	}
	if err := validateLaunch(l); err != nil {
		return nil, &runner.NotStartedError{Err: err}
	}
	cmd := exec.Command(l.Executable, l.args()...)
	cmd.Dir = l.Dir
	input, err := cmd.StdinPipe()
	if err != nil {
		return nil, &runner.NotStartedError{Err: fmt.Errorf("open Codex App Server input: %w", err)}
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		_ = input.Close()
		return nil, &runner.NotStartedError{Err: fmt.Errorf("open Codex App Server output: %w", err)}
	}
	tree := hostcmd.NewProcessTree(cmd)
	if err := launch.Start(ctx, tree); err != nil {
		_ = input.Close()
		_ = output.Close()
		err = fmt.Errorf("start Codex App Server: %w", err)
		if cmd.Process == nil {
			err = &runner.NotStartedError{Err: err}
		}
		return nil, err
	}
	s := &server{cmd: cmd, tree: tree, killTree: tree.Kill, stopTree: tree.Stop, input: input, output: output, conn: newConn(output, input)}
	s.release = context.AfterFunc(ctx, s.abort)
	return s, nil
}

func (s *server) handshake(ctx context.Context) error {
	err := s.initialize(ctx)
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		err = fmt.Errorf("initialize Codex App Server: %w", context.Cause(ctx))
	}
	return errors.Join(err, s.close())
}

func validateLaunch(l Launch) error {
	if !isProgramNameOrAbsolutePath(l.Executable) || !filepath.IsAbs(l.Dir) {
		return errInvalidLaunch
	}
	info, err := os.Stat(l.Dir)
	if err != nil {
		return fmt.Errorf("%w: %w", errInvalidLaunch, err)
	}
	if !info.IsDir() {
		return errInvalidLaunch
	}
	return nil
}

func isProgramNameOrAbsolutePath(executable string) bool {
	if executable == "" {
		return false
	}
	isPath := strings.ContainsAny(executable, `/\`) || filepath.VolumeName(executable) != ""
	return !isPath || filepath.IsAbs(executable)
}

func (s *server) initialize(ctx context.Context) error {
	params := initializeParams{ClientInfo: clientInfo{Name: clientName, Title: clientName, Version: clientVersion}}
	var result initializeResult
	if err := s.conn.call(ctx, "initialize", params, &result, nil); err != nil {
		return fmt.Errorf("initialize Codex App Server: %w", err)
	}
	version, err := peerVersion(result.UserAgent)
	if err != nil {
		return err
	}
	if err := s.conn.notify("initialized", nil); err != nil {
		return fmt.Errorf("initialize Codex App Server: %w", err)
	}
	s.version = version
	return nil
}

func peerVersion(userAgent string) (string, error) {
	match := peerAgent.FindStringSubmatch(userAgent)
	if match == nil {
		return "", errUnsupportedPeer
	}
	if !supportedVersions[match[1]] {
		return "", fmt.Errorf("%w %s", errUnsupportedPeer, match[1])
	}
	return match[1], nil
}

func (s *server) watch(ctx context.Context) {
	s.release()
	s.release = context.AfterFunc(ctx, s.expire)
}

func (s *server) abort() {
	_ = s.input.Close()
	s.expire()
}

func (s *server) finish() {
	s.killAfter(exitGrace)
	_ = s.input.Close()
}

func (s *server) expire() {
	s.killAfter(shutdownGrace)
}

func (s *server) killAfter(grace time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	due := time.Now().Add(grace)
	switch {
	case s.grace == nil:
		s.grace = time.AfterFunc(grace, s.kill)
	case due.Before(s.due) && s.grace.Stop():
		s.grace.Reset(grace)
	default:
		return
	}
	s.due = due
}

func (s *server) kill() {
	s.forced.Store(true)
	err := s.killTree()
	if errors.Is(err, os.ErrProcessDone) {
		err = nil
	}
	s.mu.Lock()
	s.killErr = err
	s.mu.Unlock()
	_ = s.input.Close()
	_ = s.output.Close()
}

func (s *server) close() error {
	s.closed.Do(func() {
		s.release()
		s.abort()
		exited, waitErr := s.awaitExit()
		s.mu.Lock()
		s.grace.Stop()
		cleanupErr := s.killErr
		s.mu.Unlock()
		if !exited {
			cleanupErr = errors.Join(cleanupErr, errServerAlive)
		}
		cleanupErr = errors.Join(cleanupErr, s.stopTree(survivorLimit))
		s.tree.Close()
		s.conn.close()
		switch {
		case s.forced.Load():
			s.err = errForcedStop
		case waitErr != nil:
			s.err = exitFailure(waitErr)
		}
		if cleanupErr != nil {
			s.err = errors.Join(s.err, fmt.Errorf("%w: %w", ErrProcessCleanup, cleanupErr))
		}
	})
	return s.err
}

func (s *server) awaitExit() (bool, error) {
	exit := make(chan error, 1)
	go func() { exit <- s.cmd.Wait() }()
	select {
	case err := <-exit:
		return true, err
	case <-time.After(shutdownGrace + survivorLimit):
		return false, nil
	}
}

func exitFailure(err error) error {
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return fmt.Errorf("%w with code %d", errServerExit, exit.ExitCode())
	}
	return fmt.Errorf("%w: %w", errServerExit, err)
}
