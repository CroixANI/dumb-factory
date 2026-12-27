package hostcmd

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"time"
)

const (
	DefaultTimeout   = 2 * time.Minute
	NetworkTimeout   = 10 * time.Minute
	CleanupTimeout   = 2 * time.Minute
	DefaultWaitDelay = 5 * time.Second
)

var ErrTimeout = errors.New("command timed out")

type Options struct {
	Dir            string
	Env            []string
	Timeout        time.Duration
	WaitDelay      time.Duration
	ConverseStderr io.Writer
}

type isolatedProcessGroupKey struct{}

func IsolateProcessGroup(ctx context.Context) context.Context {
	return context.WithValue(ctx, isolatedProcessGroupKey{}, true)
}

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

func commandError(err, stopErr error, timeout time.Duration, detail string) error {
	switch {
	case errors.Is(stopErr, ErrTimeout):
		return fmt.Errorf("%w after %s: %w: %w: %s", ErrTimeout, timeout, context.DeadlineExceeded, err, detail)
	case stopErr != nil:
		return fmt.Errorf("%w: %w: %s", stopErr, err, detail)
	}
	return fmt.Errorf("%w: %s", err, detail)
}

func GH(ctx context.Context, args ...string) (string, error) {
	return Run(ctx, Options{}, "gh", args...)
}

func Git(ctx context.Context, dir string, args ...string) (string, error) {
	full := args
	if dir != "" {
		full = append([]string{"-C", dir}, args...)
	}
	return Run(ctx, Options{Timeout: GitTimeout(args...)}, "git", full...)
}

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

func CleanupContext() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), CleanupTimeout)
}
