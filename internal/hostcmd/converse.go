package hostcmd

import (
	"context"
	"fmt"
	"io"
	"os/exec"
	"sync"
	"time"
)

func Converse(ctx context.Context, opts Options, talk func(io.Writer, io.Reader) error, name string, args ...string) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("%s not started: %w", name, err)
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	exitGrace := opts.WaitDelay
	if exitGrace <= 0 {
		exitGrace = DefaultWaitDelay
	}
	ctx, cancel := context.WithTimeoutCause(ctx, timeout, ErrTimeout)
	defer cancel()

	cmd := exec.Command(name, args...)
	cmd.Dir, cmd.Env = opts.Dir, opts.Env
	cmd.Stderr, cmd.WaitDelay = opts.ConverseStderr, exitGrace
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return fmt.Errorf("open %s input: %w", name, err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return fmt.Errorf("open %s output: %w", name, err)
	}
	tree := NewProcessTree(cmd)
	if err := tree.Start(); err != nil {
		return fmt.Errorf("start %s: %w", name, err)
	}
	defer tree.Close()
	var killed sync.Once
	stop := func() {
		killed.Do(func() {
			_ = tree.Kill()
			_ = stdout.Close()
		})
	}
	release := context.AfterFunc(ctx, stop)
	defer release()

	err = talk(stdin, stdout)
	if err != nil && ctx.Err() != nil {
		err = fmt.Errorf("%w: %w", context.Cause(ctx), err)
	}
	if err == nil {
		_ = stdin.Close()
		grace := time.AfterFunc(exitGrace, stop)
		defer grace.Stop()
		_, _ = io.Copy(io.Discard, stdout)
	}
	stop()
	_ = cmd.Wait()
	return err
}
