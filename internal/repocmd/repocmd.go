package repocmd

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/hostcmd"
)

type Outcome string

const (
	Passed   Outcome = "passed"
	Failed   Outcome = "failed"
	TimedOut Outcome = "timed_out"
	Canceled Outcome = "canceled"
)

const DefaultOutputLimit = 64 << 10

var (
	ErrFailed           = errors.New("command failed")
	ErrTimedOut         = errors.New("command reached its time limit")
	ErrCanceled         = errors.New("command canceled")
	ErrUnignoredChanges = errors.New("command left changes that Git does not ignore")
)

type Runner struct {
	Dir         string
	Timeout     time.Duration
	OutputLimit int
	WaitDelay   time.Duration
}

type Result struct {
	Args         []string
	Outcome      Outcome
	ExitCode     int
	Output       string
	OmittedBytes int64
	StartedAt    time.Time
	FinishedAt   time.Time
	Timeout      time.Duration
	Changed      []string
	Cause        error
	startFailed  bool
}

func (r Runner) Run(ctx context.Context, args []string) (res Result) {
	res = Result{Args: slices.Clone(args), ExitCode: -1, StartedAt: time.Now(), Timeout: r.timeout()}
	defer func() { res.FinishedAt = time.Now() }()
	if len(args) == 0 || args[0] == "" {
		res.Outcome, res.Cause = Failed, errors.New("empty command")
		return res
	}
	if ctx.Err() != nil {
		res.cancel(ctx)
		return res
	}
	before, err := worktreeStatus(ctx, r.Dir)
	if err != nil {
		res.inspectionFailed(ctx, Failed, fmt.Errorf("read the worktree status before %s: %w", args[0], err))
		return res
	}
	if started := r.execute(ctx, &res); !started || res.Outcome == Canceled {
		return res
	}
	after, err := worktreeStatus(ctx, r.Dir)
	if err != nil {
		res.inspectionFailed(ctx, res.Outcome, fmt.Errorf("read the worktree status after %s: %w", args[0], err))
		return res
	}
	res.Changed = changedPaths(before, after)
	return res
}

func (r Runner) timeout() time.Duration {
	if r.Timeout <= 0 {
		return config.DefaultCheckTimeout
	}
	return r.Timeout
}

func (r Runner) outputLimit() int {
	if r.OutputLimit <= 0 {
		return DefaultOutputLimit
	}
	return r.OutputLimit
}

func (r Runner) waitDelay() time.Duration {
	if r.WaitDelay <= 0 {
		return hostcmd.DefaultWaitDelay
	}
	return r.WaitDelay
}

func (r Runner) execute(ctx context.Context, res *Result) bool {
	deadline := errors.New("repository command deadline")
	cmdCtx, cancel := context.WithTimeoutCause(ctx, res.Timeout, deadline)
	defer cancel()

	cmd := exec.CommandContext(cmdCtx, res.Args[0], res.Args[1:]...)
	cmd.Dir = r.Dir
	output := newTailBuffer(r.outputLimit())
	cmd.Stdout, cmd.Stderr = output, output
	cmd.WaitDelay = r.waitDelay()
	tree := hostcmd.NewProcessTree(cmd)
	var stopped atomic.Bool
	kill := cmd.Cancel
	cmd.Cancel = func() error {
		err := kill()
		if err == nil {
			stopped.Store(true)
		}
		return err
	}
	err := runAndStopOutputHolders(tree)
	res.Output, res.OmittedBytes = output.tail()
	started := cmd.ProcessState != nil
	if started {
		res.ExitCode = cmd.ProcessState.ExitCode()
	}
	interrupted := stopped.Load() || (!started && cmdCtx.Err() != nil)
	var exitErr *exec.ExitError
	switch {
	case interrupted && errors.Is(context.Cause(cmdCtx), deadline):
		res.Outcome = TimedOut
	case interrupted:
		res.cancel(ctx)
	case !started:
		res.startFailed = true
		res.Outcome, res.Cause = Failed, fmt.Errorf("start %s: %w", res.Args[0], err)
	case err == nil:
		res.Outcome = Passed
	case errors.As(err, &exitErr):
		res.Outcome = Failed
	default:
		res.Outcome, res.Cause = Failed, fmt.Errorf("wait for %s: %w", res.Args[0], err)
	}
	return started
}

func runAndStopOutputHolders(tree *hostcmd.ProcessTree) error {
	if err := tree.Start(); err != nil {
		return err
	}
	defer tree.Close()
	err := tree.Command().Wait()
	if errors.Is(err, exec.ErrWaitDelay) {
		_ = tree.Kill()
	}
	return err
}

func (res *Result) cancel(ctx context.Context) {
	res.Outcome, res.Cause = Canceled, context.Cause(ctx)
}

func (res *Result) inspectionFailed(ctx context.Context, outcome Outcome, err error) {
	if ctx.Err() != nil {
		res.cancel(ctx)
		return
	}
	res.Outcome, res.Cause = outcome, err
}

func (res Result) Passed() bool {
	return res.Outcome == Passed && len(res.Changed) == 0 && res.Cause == nil
}

func (res Result) Duration() time.Duration {
	return max(res.FinishedAt.Sub(res.StartedAt), 0)
}

func (res Result) Err() error {
	program := "command"
	if len(res.Args) > 0 && res.Args[0] != "" {
		program = res.Args[0]
	}
	switch {
	case res.Outcome == Canceled && res.Cause == nil:
		return fmt.Errorf("%s: %w", program, ErrCanceled)
	case res.Outcome == Canceled:
		return fmt.Errorf("%s: %w: %w", program, ErrCanceled, res.Cause)
	case len(res.Changed) > 0:
		return fmt.Errorf("%s: %w: %s", program, ErrUnignoredChanges, quotedPaths(res.Changed))
	case res.Cause != nil:
		return fmt.Errorf("%s: %w", program, res.Cause)
	case res.Outcome == TimedOut:
		return fmt.Errorf("%s: %w of %s", program, ErrTimedOut, res.Timeout)
	case res.Outcome == Failed:
		return fmt.Errorf("%s: %w with exit code %d", program, ErrFailed, res.ExitCode)
	}
	return nil
}

func quotedPaths(paths []string) string {
	quoted := make([]string, len(paths))
	for i, path := range paths {
		quoted[i] = strconv.Quote(path)
	}
	return strings.Join(quoted, ", ")
}
