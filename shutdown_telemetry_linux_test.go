package main

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"dumb-factory/internal/store"
)

const undrainedTelemetryMessage = "telemetry did not drain before shutdown"

func runEventLogs(stateRoot string) []string {
	logs, _ := filepath.Glob(filepath.Join(stateRoot, "dumb-factory", "o", "r", "runs", "*", store.EventsFileName))
	return logs
}

func blockEventLog(path string) (*os.File, error) {
	blocked := path + ".blocked"
	if err := syscall.Mkfifo(blocked, 0o600); err != nil {
		return nil, err
	}
	fd, err := syscall.Open(blocked, syscall.O_RDWR|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	for _, size := range []int{4096, 1} {
		for err = nil; err == nil; {
			_, err = syscall.Write(fd, make([]byte, size))
		}
		if !errors.Is(err, syscall.EAGAIN) {
			_ = syscall.Close(fd)
			return nil, err
		}
	}
	pipe := os.NewFile(uintptr(fd), blocked)
	if err := os.Rename(blocked, path); err != nil {
		_ = pipe.Close()
		return nil, err
	}
	return pipe, nil
}

func TestCLIExitWithBlockedTelemetry(t *testing.T) {
	const never, unreachable = "50ms", "1m"
	for _, tc := range []struct {
		name        string
		exitWait    string
		how         cliStop
		onUndrained func(process *os.Process, pipe *os.File)
		code        int
		shutdown    string
		drained     bool
	}{
		{name: "writer never finishes", exitWait: never, code: exitOK, shutdown: "drained"},
		{
			name: "writer finishes during the final wait", exitWait: unreachable, code: exitOK, shutdown: "drained", drained: true,
			onUndrained: func(_ *os.Process, pipe *os.File) { _, _ = io.Copy(io.Discard, pipe) },
		},
		{name: "forced stop skips the final wait", exitWait: unreachable, how: cliForce, code: exitFailure, shutdown: "forced"},
		{
			name: "second signal ends the final wait", exitWait: unreachable, code: exitOK, shutdown: "drained",
			onUndrained: func(process *os.Process, _ *os.File) { _ = process.Signal(syscall.SIGTERM) },
		},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			writeOnceFixtures(t, dir, 1)
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			cmd := onceCLICommand(ctx, dir, "canceled", "--once")
			cmd.Env = append(cmd.Env, helperTelemetryCloseEnv+"=50ms", helperTelemetryExitEnv+"="+tc.exitWait)
			block := func() {
				waitFor(t, "the run's event log", func() bool { return len(runEventLogs(dir)) == 1 })
				pipe, err := blockEventLog(runEventLogs(dir)[0])
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = pipe.Close() })
				if tc.onUndrained == nil {
					return
				}
				output := cmd.Stdout.(*syncBuffer)
				go func() {
					for ctx.Err() == nil && !strings.Contains(output.text(), undrainedTelemetryMessage) {
						time.Sleep(time.Millisecond)
					}
					tc.onUndrained(cmd.Process, pipe)
				}()
			}
			out, err := runUntilCoderReady(ctx, t, cmd, dir, block, tc.how)
			text := string(out)
			if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != tc.code {
				t.Fatalf("exit: %v, want %d\n%s", err, tc.code, text)
			}
			requireCLIText(t, finalCLILine(t, text), "shutdown="+tc.shutdown)
			requireCLIText(t, text, undrainedTelemetryMessage)
			if strings.Contains(text, telemetryCutShortMessage) == tc.drained || strings.Contains(text, telemetryLateMessage) != tc.drained {
				t.Errorf("wrong telemetry outcome, want drained=%t:\n%s", tc.drained, text)
			}
			if strings.Contains(text, "stays held") {
				t.Errorf("the log claims a lock that ends with the process:\n%s", text)
			}
			st, err := store.Open(dir, "o", "r")
			if err != nil {
				t.Fatal(err)
			}
			state, err := st.ReadState()
			if err != nil || (state.Status == store.ProcessStopped) != tc.drained {
				t.Errorf("state after exit = %q, %v, want drained=%t", state.Status, err, tc.drained)
			}
			lock, err := store.AcquireRepoLock(dir, "o", "r")
			if err != nil {
				t.Fatalf("repository lock after exit: %v", err)
			}
			_ = lock.Release()
		})
	}
}

func TestCommandsExitWithBlockedTelemetry(t *testing.T) {
	if testing.Short() {
		t.Skip("full CLI runs nightly and before release")
	}
	for _, tc := range []struct {
		name    string
		fixture func(t *testing.T) *resumeE2E
		args    []string
		want    string
	}{
		{
			name: "resume",
			fixture: func(t *testing.T) *resumeE2E {
				f := newDrainE2E(t)
				f.saveDrainRecord()
				return f
			},
			args: []string{"resume", "--pr", "116"},
			want: "disposition=completed",
		},
		{
			name:    "archive",
			fixture: newFeatureArchiveE2E,
			args:    []string{"archive", "--feature", "7", "--change", featureArchiveE2EChange},
			want:    "result=publish",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := tc.fixture(t)
			f.env = append(f.env, helperTelemetryCloseEnv+"=50ms", helperTelemetryExitEnv+"=50ms")
			p := f.start("blocked", tc.args...)
			waitFor(t, "the run's event log", func() bool { return len(runEventLogs(f.dir)) == 1 })
			pipe, err := blockEventLog(runEventLogs(f.dir)[0])
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = pipe.Close() })
			requireResumeE2EText(t, p.result(t, exitOK), undrainedTelemetryMessage, telemetryCutShortMessage, tc.want)
			lock, err := store.AcquireRepoLock(f.dir, "o", "r")
			if err != nil {
				t.Fatalf("repository lock after exit: %v", err)
			}
			_ = lock.Release()
		})
	}
}
