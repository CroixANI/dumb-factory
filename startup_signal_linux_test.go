//go:build linux

package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"dumb-factory/internal/store"
)

func TestStartupGroupInterruptDuringRepositoryVerification(t *testing.T) {
	dir := t.TempDir()
	state, cache := t.TempDir(), t.TempDir()
	calls := filepath.Join(dir, "calls")
	writeFixture(t, dir, "config.json", `{"repo":"o/r","coder":"claude","log_dir":"logs"}`)
	writeStartupStub(t, dir, "git", `
echo "git $*" >> "$STARTUP_CALLS"
[ "$PPID" = "$STARTUP_HELPER_PID" ] || exit 1
/bin/kill -INT -- "-$STARTUP_HELPER_PID"
exec /bin/sleep 5
`)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestStartupHelperProcess$") //nolint:gosec // isolated helper process
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Dir = dir
	cmd.Env = append(startupGitEnv(dir),
		"STARTUP_CONFIG="+filepath.Join(dir, "config.json"),
		"STARTUP_CALLS="+calls,
		"PATH="+dir,
		"XDG_STATE_HOME="+state,
		"XDG_CACHE_HOME="+cache,
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("exit: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "shutdown requested during repository verification") {
		t.Errorf("unexpected shutdown diagnostic:\n%s", out)
	}
	got, err := os.ReadFile(calls)
	if err != nil || string(got) != "git rev-parse --show-toplevel\n" {
		t.Errorf("unexpected calls: %q, %v", got, err)
	}
	if entries := dirNames(t, cache); len(entries) != 0 {
		t.Errorf("startup created runtime files: %v", entries)
	}
	repoState, err := store.RepoDir(state, "o", "r")
	if err != nil {
		t.Fatal(err)
	}
	if entries := dirNames(t, repoState); strings.Join(entries, ",") != store.LockFileName {
		t.Errorf("startup wrote state beyond the lock: %v", entries)
	}
}
