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
)

const reviewApproveJSON = `{"type":"result","subtype":"success","is_error":false,"structured_output":{"verdict":"approve","summary":"ok","comments":[]}}`

// raceScript is a harness that waits for the "go" file, prints payload and
// exits 0. With child it first leaves a background child that inherited the
// output pipes.
func raceScript(payload, goFile, pidFile string, child bool) string {
	spawn := ""
	if child {
		spawn = fmt.Sprintf("sleep 30 &\necho $! > '%s'\n", pidFile)
	}
	return fmt.Sprintf(`#!/bin/sh
cat >/dev/null
echo '{"type":"system","subtype":"init"}'
%swhile [ ! -e '%s' ]; do sleep 0.02; done
cat <<'EOF'
%s
EOF
exit 0
`, spawn, goFile, payload)
}

// injectSuccessfulCancel makes the cancellation of every harness command report
// success without killing anything and release the fake harness, so the process
// exits 0 by itself after the context ended: the exit that races a successful
// cancellation.
func injectSuccessfulCancel(t *testing.T, goFile string) {
	t.Helper()
	old := newHarnessCommand
	newHarnessCommand = func(ctx context.Context, inv *harnessInvocation, prompt, workDir string) *exec.Cmd {
		cmd := harnessCommand(ctx, inv, prompt, workDir)
		cmd.Cancel = func() error { return os.WriteFile(goFile, nil, 0o600) }
		return cmd
	}
	t.Cleanup(func() { newHarnessCommand = old })
}

// TestSubprocessHarnessSuccessRacingCancellationNeedsACompleteDrain runs the
// real coder and reviewer through a clean exit that races a successful
// cancellation. With every pipe drained it stays a success, as does a quota
// failure without a child. A child that still held a pipe when exec closed it
// by force is hidden by the cancellation, which exec reports instead of the
// forced close, so neither a result nor a quota may pass as complete.
func TestSubprocessHarnessSuccessRacingCancellationNeedsACompleteDrain(t *testing.T) {
	skipWithoutShell(t)
	old := harnessWaitDelay
	harnessWaitDelay = 200 * time.Millisecond
	t.Cleanup(func() { harnessWaitDelay = old })
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	for _, role := range []string{"coder", "reviewer"} {
		for _, quota := range []bool{false, true} {
			for _, child := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/quota=%t/child=%t", role, quota, child), func(t *testing.T) {
					dir := t.TempDir()
					goFile, pidFile := filepath.Join(dir, "go"), filepath.Join(dir, "child.pid")
					injectSuccessfulCancel(t, goFile)
					payload := coderSuccessJSON
					switch {
					case quota:
						payload = redactedClaudeLimitEnvelope
					case role == "reviewer":
						payload = reviewApproveJSON
					}
					binary := writeFakeBinary(t, dir, "fake.sh", raceScript(payload, goFile, pidFile, child))
					t.Cleanup(func() {
						if pid, err := os.ReadFile(pidFile); err == nil {
							_ = exec.Command("kill", strings.TrimSpace(string(pid))).Run()
						}
					})

					ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
					defer cancel()
					progress := func(Progress) { cancel() }
					var err error
					if role == "coder" {
						_, err = (&SubprocessCoder{Provider: ProviderClaude, Binary: binary, Logger: logger, SuppressStderr: true, OnProgress: progress}).Run(ctx, "prompt", dir)
					} else {
						_, err = (&SubprocessReviewer{Provider: ProviderClaude, Binary: binary, Logger: logger, SuppressStderr: true, OnProgress: progress}).Review(ctx, "prompt", dir)
					}
					if !errors.Is(ctx.Err(), context.Canceled) {
						t.Fatalf("context = %v, want the cancellation that raced the exit", ctx.Err())
					}
					qe, isQuota := AsQuotaError(err)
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

// TestSubprocessHarnessProvesAProcessThatNeverStarted checks the explicit
// evidence of a harness that could not be started, for the real coder and
// reviewer, and that nothing else claims it.
func TestSubprocessHarnessProvesAProcessThatNeverStarted(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	dir := t.TempDir()
	notExecutable := filepath.Join(dir, "not-executable")
	if err := os.WriteFile(notExecutable, []byte("#!/bin/sh\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	crash := ""
	if _, err := exec.LookPath("sh"); err == nil {
		crash = writeFakeBinary(t, dir, "crash.sh", "#!/bin/sh\nexit 7\n")
	}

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
		} {
			t.Run(role+"/"+tc.name, func(t *testing.T) {
				if tc.binary == "" {
					t.Skip("needs a shell")
				}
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
