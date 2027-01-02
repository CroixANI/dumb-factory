package runner

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/hostcmd"
	"dumb-factory/internal/launch"
)

var normalExitSurvivesSuccessfulCancel = runtime.GOOS != "windows"

func runTestHarness(ctx context.Context, role, binary, dir string, logger *slog.Logger, progress ProgressFunc, execution harnessExecution) error {
	logDir := filepath.Join(dir, "logs")
	if role == "coder" {
		coder := &SubprocessCoder{Provider: ProviderClaude, Binary: binary, LogDir: logDir, Logger: logger,
			SuppressStderr: true, OnProgress: progress, execution: execution}
		_, err := coder.Run(ctx, "prompt", dir)
		return err
	}
	reviewer := &SubprocessReviewer{Provider: ProviderClaude, Binary: binary, LogDir: logDir, Logger: logger,
		SuppressStderr: true, OnProgress: progress, execution: execution}
	_, err := reviewer.Review(ctx, "prompt", dir)
	return err
}

type cancelAfterTranscript struct {
	slog.Handler
	role   string
	cancel context.CancelFunc
}

func (h cancelAfterTranscript) Handle(ctx context.Context, record slog.Record) error {
	if record.Message == "saved "+h.role+" run log" {
		h.cancel()
	}
	return h.Handler.Handle(ctx, record)
}

func TestSubprocessHarnessPreservesCompletedFailure(t *testing.T) {
	for _, role := range []string{"coder", "reviewer"} {
		t.Run(role, func(t *testing.T) {
			dir := t.TempDir()
			reset := time.Now().Add(time.Hour).Truncate(time.Second)
			for _, tc := range []struct {
				name, mode string
				quota      bool
			}{
				{"exit", "fail", false},
				{"quota", prepareClaudeLimit(t, dir, reset), true},
			} {
				t.Run(tc.name, func(t *testing.T) {
					ctx, cancel := context.WithCancel(context.Background())
					defer cancel()
					logger := slog.New(cancelAfterTranscript{slog.NewTextHandler(io.Discard, nil), role, cancel})
					err := runTestHarness(ctx, role, writeFakeBinary(t, dir, tc.name, tc.mode), dir, logger, nil, harnessExecution{})
					if ctx.Err() == nil || errors.Is(err, context.Canceled) {
						t.Fatalf("harness error = %v, context error = %v, want completed failure during shutdown", err, ctx.Err())
					}
					if tc.quota {
						if qe, ok := AsQuotaError(err); !ok || qe.Role != role || !qe.ResetAt.Equal(reset) {
							t.Fatalf("harness error = %v, want %s quota error with reset %s", err, role, reset)
						}
					} else {
						var exitErr *exec.ExitError
						if !errors.As(err, &exitErr) || exitErr.ExitCode() != 7 {
							t.Fatalf("harness error = %v, want exit code 7", err)
						}
					}
				})
			}
		})
	}
}

type harnessStopContext struct {
	context.Context
	done  chan struct{}
	cause error
}

func (c harnessStopContext) Done() <-chan struct{} { return c.done }

func (c harnessStopContext) Err() error {
	select {
	case <-c.done:
		return c.cause
	default:
		return nil
	}
}

func TestSubprocessHarnessReportsInterruptionCause(t *testing.T) {
	dir := t.TempDir()
	binary := writeFakeBinary(t, dir, "blocked", "blocked")

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	for _, role := range []string{"coder", "reviewer"} {
		for _, cause := range []error{context.Canceled, context.DeadlineExceeded} {
			t.Run(role+"/"+cause.Error(), func(t *testing.T) {
				stop := harnessStopContext{Context: context.Background(), done: make(chan struct{}), cause: cause}
				ctx, cancel := context.WithTimeout(stop, 5*time.Second)
				defer cancel()
				err := runTestHarness(ctx, role, binary, dir, logger, func(Progress) { close(stop.done) }, harnessExecution{})
				var exitErr *exec.ExitError
				if stop.Err() == nil || !errors.Is(err, cause) || !errors.As(err, &exitErr) {
					t.Fatalf("stop = %v, harness error = %v, want killed process wrapping %v", stop.Err(), err, cause)
				}
				if errors.Is(cause, context.DeadlineExceeded) && !strings.Contains(err.Error(), "timed out") {
					t.Errorf("timeout was logged as %v", err)
				}
			})
		}
	}
}

func TestSubprocessCoderTimeout(t *testing.T) {
	if got := (&SubprocessCoder{}).effectiveTimeout(); got != 30*time.Minute {
		t.Fatalf("default timeout = %s, want 30m", got)
	}
	dir := t.TempDir()
	coder := &SubprocessCoder{
		Provider: ProviderClaude, Binary: writeFakeBinary(t, dir, "blocked", "blocked"), LogDir: filepath.Join(dir, "logs"),
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), SuppressStderr: true, Timeout: time.Second,
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_, err := coder.Run(ctx, "prompt", dir)
	if ctx.Err() != nil || !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "timed out after 1s") {
		t.Fatalf("parent = %v, coder error = %v, want its own 1s timeout", ctx.Err(), err)
	}
}

type cancelOnOutput struct{ cancel context.CancelFunc }

func (w cancelOnOutput) Write(p []byte) (int, error) {
	w.cancel()
	return len(p), nil
}

func TestHarnessCommandKeepsNormalExitAfterSuccessfulCancel(t *testing.T) {
	binary := writeFakeBinary(t, t.TempDir(), "exit", "exit")

	for _, tc := range []struct {
		name string
		code int
	}{
		{"success", 0},
		{"failure", 7},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			input, release, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := errors.Join(input.Close(), release.Close()); err != nil {
					t.Errorf("close command input pipe: %v", err)
				}
			}()
			cmd := exec.CommandContext(ctx, binary, strconv.Itoa(tc.code))
			tree := hostcmd.NewProcessTree(cmd)
			cmd.Stdin = input
			cmd.Stdout = cancelOnOutput{cancel}
			cmd.Cancel = func() error {
				_, err := io.WriteString(release, "\n")
				return err
			}
			err = runHarnessCommand(ctx, tree)
			if !errors.Is(ctx.Err(), context.Canceled) {
				t.Fatalf("context = %v, want cancellation on output", ctx.Err())
			}
			var exitErr *exec.ExitError
			if !normalExitSurvivesSuccessfulCancel {
				if !errors.Is(err, context.Canceled) || (tc.code != 0 && (!errors.As(err, &exitErr) || exitErr.ExitCode() != tc.code)) {
					t.Fatalf("command error = %v, want the cancellation with exit code %d", err, tc.code)
				}
				return
			}
			if tc.code == 0 {
				if err != nil {
					t.Fatalf("command error = %v, want successful exit", err)
				}
				return
			}
			if errors.Is(err, context.Canceled) || !errors.As(err, &exitErr) || exitErr.ExitCode() != tc.code {
				t.Fatalf("command error = %v, want exit code %d", err, tc.code)
			}
		})
	}
}

var errAttach = errors.New("assign process to job object")

type unattachedProcess struct {
	*hostcmd.ProcessTree
	stop context.CancelFunc
}

func (p unattachedProcess) Start() error {
	cmd := p.Command()
	if err := cmd.Start(); err != nil {
		return err
	}
	if p.stop != nil {
		p.stop()
	} else {
		_ = cmd.Process.Kill()
	}
	_ = cmd.Wait()
	return errAttach
}

func TestHarnessCommandReportsLaunchWhenAttachmentFails(t *testing.T) {
	binary := writeFakeBinary(t, t.TempDir(), "blocked", "blocked")
	for _, canceled := range []bool{false, true} {
		t.Run("canceled="+strconv.FormatBool(canceled), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			starts := 0
			ctx, _ = launch.Track(ctx, func() { starts++ })
			process := unattachedProcess{ProcessTree: hostcmd.NewProcessTree(exec.CommandContext(ctx, binary))}
			if canceled {
				process.stop = cancel
			}
			err := runHarnessCommand(ctx, process)
			if starts != 1 || !errors.Is(err, errAttach) || errors.Is(err, context.Canceled) != canceled {
				t.Fatalf("starts = %d, command error = %v, want one start and cancellation = %v", starts, err, canceled)
			}
		})
	}
}
