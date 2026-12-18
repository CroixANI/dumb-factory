package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
)

func TestStartupRepositoryIdentity(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("uses Linux state/cache paths and shell stubs")
	}
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git not available")
	}

	const httpsOrigin = "https://github.com/o/r.git"
	const sshOrigin = "git@github.com:O/R.git"
	const wrongOrigin = "https://fixture-user:fixture-secret@github.com/other/r.git"
	const malformedOrigin = "https://fixture-user:fixture-secret@github.com:invalid/o/r.git"
	for _, tc := range []struct {
		name        string
		noCheckout  bool
		fetchURLs   []string
		pushURLs    []string
		wantFailure string
	}{
		{name: "missing checkout", noCheckout: true, wantFailure: "resolve Git worktree root"},
		{name: "missing origin", wantFailure: "read origin fetch URLs"},
		{name: "wrong checkout", fetchURLs: []string{wrongOrigin}, pushURLs: []string{sshOrigin}, wantFailure: "origin fetch URL does not match"},
		{name: "additional fetch URL", fetchURLs: []string{httpsOrigin, wrongOrigin}, pushURLs: []string{sshOrigin}, wantFailure: "origin fetch URL does not match"},
		{name: "additional push URL", fetchURLs: []string{httpsOrigin}, pushURLs: []string{sshOrigin, wrongOrigin}, wantFailure: "origin push URL does not match"},
		{name: "malformed URL", fetchURLs: []string{malformedOrigin}, wantFailure: "origin fetch URL must identify a repository on github.com"},
		{name: "matching URLs from a subdirectory", fetchURLs: []string{httpsOrigin}, pushURLs: []string{sshOrigin}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			checkout := filepath.Join(dir, "checkout")
			cwd := filepath.Join(checkout, "subdir")
			if err := os.MkdirAll(cwd, 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
			t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
			t.Setenv("GIT_CEILING_DIRECTORIES", dir)
			if !tc.noCheckout {
				gitFixture(t, checkout, "init", "-q", "-b", "main")
				for _, url := range tc.fetchURLs {
					gitFixture(t, checkout, "config", "--add", "remote.origin.url", url)
				}
				for _, url := range tc.pushURLs {
					gitFixture(t, checkout, "config", "--add", "remote.origin.pushurl", url)
				}
			}

			writeFixture(t, dir, "config.json", `{"repo":"o/r","coder":"claude","log_dir":"logs","auto_close_milestone":true}`)
			writeStartupStub(t, dir, "git", `
if [ "$1" = -C ]; then dir=$2; shift 2; else dir=$PWD; fi
printf '%s\n' "git $*" >> "$STARTUP_CALLS"
case "$*" in
  "rev-parse --show-toplevel"|"remote get-url --all origin"|"remote get-url --push --all origin"|"worktree prune")
    exec "$STARTUP_GIT" -C "$dir" "$@" ;;
esac
exit 1
`)
			writeStartupStub(t, dir, "gh", `
printf '%s\n' "gh $1 $2" >> "$STARTUP_CALLS"
case "$1 $2" in
  "api graphql") echo '{"data":{"repository":{"pullRequests":{"pageInfo":{"hasNextPage":false},"nodes":[]}}}}' ;;
  "api repos/o/r/"*) echo '[]' ;;
  *) exit 1 ;;
esac
`)
			writeStartupStub(t, dir, "claude", `echo claude >> "$STARTUP_CALLS"; exit 1`)
			state, cache := t.TempDir(), t.TempDir()
			callsPath := filepath.Join(dir, "calls")
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestStartupHelperProcess$") //nolint:gosec // re-executes the test binary
			cmd.Dir = cwd
			cmd.Env = append(os.Environ(),
				"STARTUP_CONFIG="+filepath.Join(dir, "config.json"),
				"STARTUP_CALLS="+callsPath,
				"STARTUP_GIT="+gitPath,
				"PATH="+dir,
				"XDG_STATE_HOME="+state,
				"XDG_CACHE_HOME="+cache,
			)
			out, err := cmd.CombinedOutput()
			wantCode := exitOK
			if tc.wantFailure != "" {
				wantCode = exitFailure
			}
			if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != wantCode {
				t.Fatalf("exit: %v, want %d\n%s", err, wantCode, out)
			}
			calls, err := os.ReadFile(callsPath)
			if err != nil {
				t.Fatal(err)
			}
			repoState, err := store.RepoDir(state, "o", "r")
			if err != nil {
				t.Fatal(err)
			}
			if tc.wantFailure == "" {
				const startupCalls = "git rev-parse --show-toplevel\ngit remote get-url --all origin\ngit remote get-url --push --all origin\ngit worktree prune\ngh api graphql\n"
				if !strings.HasPrefix(string(calls), startupCalls) || strings.Contains(string(calls), "claude") {
					t.Errorf("unexpected startup calls:\n%s", calls)
				}
				if _, err := os.Stat(filepath.Join(repoState, "state.json")); err != nil {
					t.Errorf("verified startup did not write telemetry: %v", err)
				}
				return
			}

			if !strings.Contains(string(out), tc.wantFailure) || !strings.Contains(string(out), "repo=o/r") ||
				strings.Contains(string(out), "fixture-user") || strings.Contains(string(out), "fixture-secret") {
				t.Errorf("unexpected failure diagnostic:\n%s", out)
			}
			for _, call := range strings.Split(strings.TrimSpace(string(calls)), "\n") {
				switch call {
				case "git rev-parse --show-toplevel", "git remote get-url --all origin", "git remote get-url --push --all origin":
				default:
					t.Errorf("startup ran %q after failed verification", call)
				}
			}
			if entries := dirNames(t, cache); len(entries) != 0 {
				t.Errorf("startup created runtime files: %v", entries)
			}
			if entries := dirNames(t, repoState); strings.Join(entries, ",") != store.LockFileName {
				t.Errorf("startup wrote state beyond the lock: %v", entries)
			}
		})
	}
}

func writeStartupStub(t *testing.T, dir, name, script string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+script), 0o700); err != nil { //nolint:gosec // test stub must be executable
		t.Fatal(err)
	}
}

func TestStartupHelperProcess(t *testing.T) {
	cfgPath := os.Getenv("STARTUP_CONFIG")
	if cfgPath == "" {
		t.Skip("helper process only")
	}
	os.Args = []string{"dumb-factory", "--config", cfgPath, "--once", "--debug"}
	code := run()
	// Reacquire before exiting so OS cleanup cannot mask a missing Release.
	lock, err := store.AcquireRepoLock(os.Getenv("XDG_STATE_HOME"), "o", "r")
	if err != nil {
		fmt.Fprintln(os.Stderr, "startup did not release ownership:", err)
		os.Exit(3)
	}
	if err := lock.Release(); err != nil {
		fmt.Fprintln(os.Stderr, "release reacquired ownership:", err)
		os.Exit(3)
	}
	os.Exit(code)
}

func TestStartupRepositoryCheckCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := runner.VerifyRepository(ctx, t.TempDir(), "o/r"); !errors.Is(err, context.Canceled) {
		t.Errorf("verify repository with canceled context: %v", err)
	}
}
