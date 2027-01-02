package runner

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/hostcmd"
)

const reviewApproveJSON = `{"type":"result","subtype":"success","is_error":false,"structured_output":{"verdict":"approve","summary":"ok","comments":[]}}`

func TestCoderCommandWaitDelay(t *testing.T) {
	for _, tc := range []struct {
		delay, want time.Duration
	}{
		{0, hostcmd.DefaultWaitDelay},
		{-time.Second, hostcmd.DefaultWaitDelay},
		{200 * time.Millisecond, 200 * time.Millisecond},
	} {
		coder := &SubprocessCoder{Provider: ProviderClaude, WaitDelay: tc.delay}
		inv, err := coder.buildInvocation(".")
		if err != nil {
			t.Fatal(err)
		}
		cmd := harnessCommand(context.Background(), inv, "", ".").Command()
		if cmd.WaitDelay != tc.want {
			t.Errorf("coder wait delay %v gave %v, want %v", tc.delay, cmd.WaitDelay, tc.want)
		}
	}
}

func harnessCommandWithShortWait(ctx context.Context, inv *harnessInvocation, prompt, workDir string) *hostcmd.ProcessTree {
	tree := harnessCommand(ctx, inv, prompt, workDir)
	tree.Command().WaitDelay = 200 * time.Millisecond
	return tree
}

func successfulCancelCommand(goFile string) harnessCommandFactory {
	return func(ctx context.Context, inv *harnessInvocation, prompt, workDir string) *hostcmd.ProcessTree {
		tree := harnessCommandWithShortWait(ctx, inv, prompt, workDir)
		tree.Command().Cancel = func() error { return os.WriteFile(goFile, nil, 0o600) }
		return tree
	}
}

func TestSubprocessHarnessSuccessRacingCancellationNeedsACompleteDrain(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	for _, role := range []string{"coder", "reviewer"} {
		for _, quota := range []bool{false, true} {
			for _, child := range []bool{false, true} {
				role, quota, child := role, quota, child
				t.Run(fmt.Sprintf("%s/quota=%t/child=%t", role, quota, child), func(t *testing.T) {
					dir := t.TempDir()
					goFile, pidFile := filepath.Join(dir, "go"), filepath.Join(dir, "child.pid")
					execution := harnessExecution{command: successfulCancelCommand(goFile)}
					t.Parallel()
					payload := coderSuccessJSON
					switch {
					case quota:
						payload = redactedClaudeLimitEnvelope
					case role == "reviewer":
						payload = reviewApproveJSON
					}
					writeHarnessData(t, dir, "result", payload+"\n")
					if child {
						writeHarnessData(t, dir, "with-child", "")
					}
					binary := writeFakeBinary(t, dir, "fake", "cancel-drain")
					t.Cleanup(func() {
						if pid, err := os.ReadFile(pidFile); err == nil {
							killFixtureChild(pid)
						}
					})

					ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
					defer cancel()
					progress := func(Progress) { cancel() }
					err := runTestHarness(ctx, role, binary, dir, logger, progress, execution)
					if !errors.Is(ctx.Err(), context.Canceled) {
						t.Fatalf("context = %v, want the cancellation that raced the exit", ctx.Err())
					}
					qe, isQuota := AsQuotaError(err)
					if !normalExitSurvivesSuccessfulCancel {
						if !errors.Is(err, context.Canceled) || isQuota || IsNotStarted(err) {
							t.Fatalf("err = %v, want the cancellation that a successful cancel reports on this platform", err)
						}
						return
					}
					switch {
					case quota && (!isQuota || qe.Unreaped != child):
						t.Fatalf("err = %v (unreaped %v), want a quota error with unreaped=%t", err, qe, child)
					case !quota && !child && err != nil:
						t.Fatalf("err = %v, want the success of a normal exit with complete pipes", err)
					case !quota && child && (err == nil || isQuota || !errors.Is(err, exec.ErrWaitDelay) || IsNotStarted(err) || errors.Is(err, context.Canceled)):
						t.Fatalf("err = %v, want a failure for abandoned pipes", err)
					}
				})
			}
		}
	}
}

func TestSubprocessHarnessProvesAProcessThatNeverStarted(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	dir := t.TempDir()
	notExecutable := filepath.Join(dir, "not-executable")
	if err := os.WriteFile(notExecutable, []byte("not executable"), 0o600); err != nil {
		t.Fatal(err)
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	crash := writeFakeBinary(t, dir, "crash", "fail")

	for _, role := range []string{"coder", "reviewer"} {
		for _, tc := range []struct {
			name, binary string
			ctx          context.Context
			want         bool
		}{
			{"missing executable", filepath.Join(dir, "missing"), context.Background(), true},
			{"missing executable in the path", "dumb-factory-no-such-harness", context.Background(), true},
			{"not executable", notExecutable, context.Background(), true},
			{"a process that started and failed", crash, context.Background(), false},
			{"a context that ended first", filepath.Join(dir, "missing"), canceled, false},
			{"a context that ended first with a missing executable in the path", "dumb-factory-no-such-harness", canceled, false},
		} {
			t.Run(role+"/"+tc.name, func(t *testing.T) {

				var err error
				if role == "coder" {
					_, err = (&SubprocessCoder{Provider: ProviderClaude, Binary: tc.binary, Logger: logger, SuppressStderr: true}).Run(tc.ctx, "prompt", dir)
				} else {
					_, err = (&SubprocessReviewer{Provider: ProviderClaude, Binary: tc.binary, Logger: logger, SuppressStderr: true}).Review(tc.ctx, "prompt", dir)
				}
				if err == nil || IsNotStarted(err) != tc.want {
					t.Fatalf("err = %v, never started = %t, want %t", err, IsNotStarted(err), tc.want)
				}
				if tc.want && !strings.Contains(err.Error(), "could not be started") {
					t.Errorf("err = %v", err)
				}
			})
		}
	}
	if IsNotStarted(errors.New("exited")) || IsNotStarted(nil) {
		t.Error("an unrelated error proves nothing")
	}
}

func TestCommandTimePartialAfterStderrWaitDelay(t *testing.T) {
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "child.pid")
	t.Cleanup(func() {
		if pid, err := os.ReadFile(pidFile); err == nil {
			killFixtureChild(pid)
		}
	})
	writeHarnessData(t, dir, "with-child", "stderr")
	writeHarnessData(t, dir, "go", "")
	writeHarnessData(t, dir, "result", claudeFirstTest+"\n"+claudeFirstEnd+"\n"+coderSuccessJSON+"\n")
	binary := writeFakeBinary(t, dir, "claude", "cancel-drain")
	coder := &SubprocessCoder{
		Provider: ProviderClaude, Binary: binary, SuppressStderr: true,
		execution: harnessExecution{
			command: harnessCommandWithShortWait,
			now:     func() time.Time { return time.Unix(100, 0) },
		},
	}
	res, err := coder.Run(context.Background(), "prompt", dir)
	if !errors.Is(err, exec.ErrWaitDelay) {
		t.Fatalf("error = %v, want pipe wait delay", err)
	}
	if res == nil || !equalPtr(res.Metrics.CommandTime, &CommandTime{TestCommands: 1, Partial: true}) {
		t.Fatalf("result = %+v, want a partial measurement with one test command", res)
	}
}
