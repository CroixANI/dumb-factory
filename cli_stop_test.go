package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"dumb-factory/internal/testcmd"
)

const onceCLIStopGrace = 10 * time.Second

func finalCLILine(t *testing.T, out string) string {
	t.Helper()
	lines := strings.Split(strings.TrimSpace(out), "\n")
	last := lines[len(lines)-1]
	if !strings.Contains(last, onceExitMessage) || strings.Count(out, onceExitMessage) != 1 ||
		indexOf(lines[:len(lines)-1], "runtime directory") < 0 {
		t.Fatalf("the --once report is not the final line after cleanup:\n%s", out)
	}
	return last
}

func requireCLIText(t *testing.T, text string, parts ...string) {
	t.Helper()
	for _, part := range parts {
		if !strings.Contains(text, part) {
			t.Errorf("missing %q in:\n%s", part, text)
		}
	}
}

func assertForcedOnceStop(t *testing.T, dir, out string) {
	t.Helper()
	requireCLIText(t, finalCLILine(t, out), "dispatched=1 succeeded=0 failed=0 stopped=1 shutdown=forced", "exit_code=1", "level=ERROR")
	requireCLIText(t, out, shutdownRequestedMessage, shutdownForcedMessage, "retained coder edits for manual recovery")
	if events := testcmd.Read(filepath.Join(dir, "events")); events != "discovery\n" {
		t.Errorf("a forced stop removed the worktree or ran idle work: %q", events)
	}
	worktree := strings.TrimSpace(testcmd.Read(filepath.Join(dir, "worktree")))
	if edit := filepath.Join(worktree, "edit.txt"); !testcmd.Exists(edit) || testcmd.Read(edit) != "retained" {
		t.Errorf("retained edit did not survive the forced stop in %s", worktree)
	}
}

func TestOnceCLIDrainDeliversFinishedTurn(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires Linux XDG paths")
	}
	dir := t.TempDir()
	writeOnceFixtures(t, dir, 1)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := onceCLICommand(ctx, dir, "canceled", "--once")
	out, err := runUntilCoderReady(ctx, t, cmd, dir, nil, cliDrain)
	if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != exitOK {
		t.Fatalf("exit: %v\n%s", err, out)
	}
	text := string(out)
	requireCLIText(t, finalCLILine(t, text), "dispatched=1 succeeded=0 failed=0 stopped=1 shutdown=drained", "exit_code=0")
	requireCLIText(t, text, "PR published during shutdown; it waits for human review", "pr_url=https://github.com/o/r/pull/42")
	if strings.Contains(text, shutdownForcedMessage) || strings.Contains(text, "level=ERROR") {
		t.Errorf("a drain reported a forced stop or an error:\n%s", text)
	}
	if events := testcmd.Read(filepath.Join(dir, "events")); strings.Count(events, "discovery") != 1 || strings.Contains(events, "pulls-") {
		t.Errorf("the drain discovered again or ran idle work: %q", events)
	}
}

type cliStop int

const (
	cliDrain cliStop = iota
	cliForce
)

func runUntilCoderReady(ctx context.Context, t *testing.T, cmd *exec.Cmd, dir string, onReady func(), how cliStop) ([]byte, error) {
	t.Helper()
	ready := filepath.Join(dir, "ready")

	var output syncBuffer
	cmd.Stdout, cmd.Stderr = &output, &output
	if cmd.WaitDelay == 0 {
		cmd.WaitDelay = 2 * time.Second
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}

	waitCh := make(chan error, 1)
	go func() { waitCh <- cmd.Wait() }()

	var (
		waitErr error
		reaped  bool
	)
	awaitExit := func(within time.Duration) bool {
		select {
		case waitErr = <-waitCh:
			reaped = true
		case <-time.After(within):
		}
		return reaped
	}
	stop := func(graceful bool) {
		if reaped {
			return
		}
		if graceful {
			_ = cmd.Process.Signal(os.Interrupt)
			deadline := time.Now().Add(onceCLIStopGrace)
			for !strings.Contains(output.text(), shutdownRequestedMessage) && time.Now().Before(deadline) {
				if awaitExit(10 * time.Millisecond) {
					return
				}
			}
			if how == cliForce {
				_ = cmd.Process.Signal(syscall.SIGTERM)
			} else {
				testcmd.Write(filepath.Join(dir, "release"), "release\n")
			}
			if awaitExit(time.Until(deadline)) {
				return
			}
		}
		_ = cmd.Process.Kill()
		waitErr = <-waitCh
		reaped = true
	}
	defer stop(true)
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			if !testcmd.Exists(ready) {
				continue
			}
			if onReady != nil {
				onReady()
			}
			stop(true)
			return []byte(output.text()), waitErr
		case werr := <-waitCh:
			reaped, waitErr = true, werr
			t.Fatalf("CLI exited before coder was ready: %v\n%s", werr, output.text())
		case <-ctx.Done():
			stop(false)
			t.Fatalf("coder did not become ready: %v\n%s", ctx.Err(), output.text())
		}
	}
}
