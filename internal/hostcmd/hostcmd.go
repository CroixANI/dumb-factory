// Package hostcmd runs the git and gh commands dumb-factory executes on the
// host. Every command has a finite deadline, honors cancellation of its parent
// context and stops waiting for its output pipes shortly after the process is
// killed, so a stalled network call or a child process that inherits the pipes
// can never block a worker, the coordinator or cleanup indefinitely.
package hostcmd

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

const (
	// DefaultTimeout bounds a host command that does not set its own timeout,
	// such as a gh query or a local git command.
	DefaultTimeout = 2 * time.Minute
	// NetworkTimeout bounds git commands that transfer objects (fetch, push).
	NetworkTimeout = 10 * time.Minute
	// CleanupTimeout bounds worktree cleanup. Cleanup runs with its own
	// context so it is still attempted after shutdown cancels the work.
	CleanupTimeout = 2 * time.Minute
	// DefaultWaitDelay bounds how long Run keeps waiting for output pipes
	// after the command was killed or exited. Children that inherited the
	// pipes (for example ssh or credential helpers) cannot extend it.
	DefaultWaitDelay = 5 * time.Second
)

// ErrTimeout reports that a command exceeded its own deadline while its
// parent context was still live.
var ErrTimeout = errors.New("command timed out")

// Options configures one host command.
type Options struct {
	// Dir is the working directory. Empty means the current directory.
	Dir string
	// Env, when non-nil, replaces the inherited environment.
	Env []string
	// Timeout is the command deadline. Zero or negative uses DefaultTimeout.
	Timeout time.Duration
	// WaitDelay bounds the wait for output pipes after the process exits or
	// is killed. Zero or negative uses DefaultWaitDelay.
	WaitDelay time.Duration
}

type isolatedProcessGroupKey struct{}

// IsolateProcessGroup keeps commands out of the caller's terminal process
// group. Cancellation still stops the command through its context.
func IsolateProcessGroup(ctx context.Context) context.Context {
	return context.WithValue(ctx, isolatedProcessGroupKey{}, true)
}

// Run executes name with args under ctx and opts and returns its stdout with
// surrounding whitespace trimmed. A failed command returns an error wrapping
// the exec error together with trimmed stderr. When ctx is canceled the error
// wraps ctx.Err(); when only the command deadline expired it wraps ErrTimeout
// and context.DeadlineExceeded.
func Run(ctx context.Context, opts Options, name string, args ...string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", fmt.Errorf("%s not started: %w", name, err)
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	waitDelay := opts.WaitDelay
	if waitDelay <= 0 {
		waitDelay = DefaultWaitDelay
	}

	timeoutCause := errors.New("host command deadline")
	cmdCtx, cancel := context.WithTimeoutCause(ctx, timeout, timeoutCause)
	defer cancel()

	cmd := exec.CommandContext(cmdCtx, name, args...)
	if ctx.Value(isolatedProcessGroupKey{}) != nil {
		isolateProcessGroup(cmd)
	}
	cmd.Dir = opts.Dir
	if opts.Env != nil {
		cmd.Env = opts.Env
	}
	cmd.WaitDelay = waitDelay
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	var stopErr error
	kill := cmd.Cancel
	cmd.Cancel = func() error {
		err := kill()
		if err == nil {
			stopErr = cmdCtx.Err()
			if errors.Is(context.Cause(cmdCtx), timeoutCause) {
				stopErr = ErrTimeout
			}
		}
		return err
	}
	err := cmd.Run()
	if err == nil {
		return strings.TrimSpace(stdout.String()), nil
	}
	if cmd.ProcessState == nil && errors.Is(err, context.DeadlineExceeded) && errors.Is(context.Cause(cmdCtx), timeoutCause) {
		stopErr = ErrTimeout
	}
	return "", commandError(err, processStopCause(stopErr, cmd.ProcessState), timeout, strings.TrimSpace(stderr.String()))
}

// commandError uses the cause recorded when cancellation stopped the process,
// not a context that may have changed while output pipes were draining.
func commandError(err, stopErr error, timeout time.Duration, detail string) error {
	switch {
	case errors.Is(stopErr, ErrTimeout):
		return fmt.Errorf("%w after %s: %w: %w: %s", ErrTimeout, timeout, context.DeadlineExceeded, err, detail)
	case stopErr != nil:
		return fmt.Errorf("%w: %w: %s", stopErr, err, detail)
	}
	return fmt.Errorf("%w: %s", err, detail)
}

// GH runs `gh <args>` with DefaultTimeout.
func GH(ctx context.Context, args ...string) (string, error) {
	return Run(ctx, Options{}, "gh", args...)
}

// Git runs `git -C dir <args>` (or plain `git <args>` when dir is empty).
// fetch and push get NetworkTimeout; other commands get DefaultTimeout.
func Git(ctx context.Context, dir string, args ...string) (string, error) {
	full := args
	if dir != "" {
		full = append([]string{"-C", dir}, args...)
	}
	return Run(ctx, Options{Timeout: GitTimeout(args...)}, "git", full...)
}

// GitTimeout skips the leading Git options used by the host before selecting
// a deadline. An option's value and the subcommand's args are never commands.
func GitTimeout(args ...string) time.Duration {
	for len(args) > 0 {
		switch args[0] {
		case "-C", "-c":
			if len(args) < 2 {
				return DefaultTimeout
			}
			args = args[2:]
		case "--no-replace-objects", "--no-lazy-fetch":
			args = args[1:]
		case "fetch", "push":
			return NetworkTimeout
		default:
			return DefaultTimeout
		}
	}
	return DefaultTimeout
}

// CleanupContext returns a context bounded by CleanupTimeout that is
// independent of any canceled work context, for best-effort cleanup.
func CleanupContext() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), CleanupTimeout)
}
