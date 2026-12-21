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

	"dumb-factory/internal/git"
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
	// Simulate Git's environment in a hook with a disposable path.
	t.Setenv("GIT_DIR", filepath.Join(t.TempDir(), "inherited.git"))

	const httpsOrigin = "https://github.com/o/r.git"
	const sshOrigin = "git@github.com:O/R.git"
	const wrongPath = "unrelated-checkout/r.git"
	const malformedPath = "o/invalid-remote-path.git"
	const wrongOrigin = "https://github.com/" + wrongPath
	const malformedOrigin = "https://github.com:invalid/" + malformedPath
	for _, tc := range []struct {
		name        string
		noCheckout  bool
		fetchURLs   []string
		pushURLs    []string
		pushRewrite string
		wantFailure string
	}{
		{name: "missing checkout", noCheckout: true, wantFailure: "resolve Git worktree root"},
		{name: "missing origin", wantFailure: "read origin fetch URLs"},
		{name: "wrong checkout", fetchURLs: []string{wrongOrigin}, pushURLs: []string{sshOrigin}, wantFailure: "origin fetch URL does not match"},
		{name: "additional fetch URL", fetchURLs: []string{httpsOrigin, wrongOrigin}, pushURLs: []string{sshOrigin}, wantFailure: "origin fetch URL does not match"},
		{name: "additional push URL", fetchURLs: []string{httpsOrigin}, pushURLs: []string{sshOrigin, wrongOrigin}, wantFailure: "origin push URL does not match"},
		{name: "rewritten push URL", fetchURLs: []string{httpsOrigin}, pushRewrite: wrongOrigin, wantFailure: "origin push URL does not match"},
		{name: "malformed URL", fetchURLs: []string{malformedOrigin}, wantFailure: "origin fetch URL must identify a repository on github.com"},
		{name: "matching origin from a dirty detached checkout subdirectory", fetchURLs: []string{httpsOrigin}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			checkout := filepath.Join(dir, "checkout")
			cwd := filepath.Join(checkout, "subdir")
			if err := os.MkdirAll(cwd, 0o700); err != nil {
				t.Fatal(err)
			}
			env := startupGitEnv(dir)
			fixtureGit := func(args ...string) {
				t.Helper()
				cmd := exec.Command(gitPath, args...) //nolint:gosec // local fixture git
				cmd.Dir, cmd.Env = checkout, env
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("fixture git %s: %v\n%s", args[0], err, out)
				}
			}
			if !tc.noCheckout {
				fixtureGit("init", "-q", "-b", "main", "--template=")
				for _, url := range tc.fetchURLs {
					fixtureGit("config", "--add", "remote.origin.url", url)
				}
				for _, url := range tc.pushURLs {
					fixtureGit("config", "--add", "remote.origin.pushurl", url)
				}
				if tc.pushRewrite != "" {
					fixtureGit("config", "url."+tc.pushRewrite+".pushInsteadOf", httpsOrigin)
				}
				if tc.wantFailure == "" {
					fixtureGit("-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "-qm", "Fixture", "--allow-empty")
					fixtureGit("switch", "-q", "--detach")
					writeFixture(t, checkout, "uncommitted.txt", "fixture\n")
				}
			}

			writeFixture(t, dir, "config.json", `{"repo":"o/r","coder":"claude","log_dir":"logs","auto_close_milestone":true}`)
			writeStartupStub(t, dir, "git", `
if [ "$1" = -C ]; then dir=$2; shift 2; else dir=$PWD; fi
printf '%s\n' "git $*" >> "$STARTUP_CALLS"
case "$*" in
  "rev-parse --show-toplevel") ;;
  "remote get-url --all origin"|"remote get-url --push --all origin"|"worktree prune")
    if [ ! "$dir" -ef "$STARTUP_ROOT" ]; then
      echo "unexpected git directory: $dir" >> "$STARTUP_CALLS"
      exit 1
    fi ;;
  *) exit 1 ;;
esac
exec "$STARTUP_GIT" -C "$dir" "$@"
`)
			writeStartupStub(t, dir, "gh", `
printf '%s\n' "gh $1 $2" >> "$STARTUP_CALLS"
case "$1 $2" in
  "api graphql") echo '{"data":{"repository":{"visibility":"PRIVATE","nameWithOwner":"o/r","pullRequests":{"pageInfo":{"hasNextPage":false},"nodes":[]}}}}' ;;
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
			cmd.Env = append(env,
				"STARTUP_CONFIG="+filepath.Join(dir, "config.json"),
				"STARTUP_CALLS="+callsPath,
				"STARTUP_GIT="+gitPath,
				"STARTUP_ROOT="+checkout,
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
				strings.Contains(string(out), wrongPath) || strings.Contains(string(out), malformedPath) {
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

// Isolate fixture and child Git commands from caller repositories and config.
func startupGitEnv(ceiling string) []string {
	var env []string
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "GIT_") {
			env = append(env, entry)
		}
	}
	return append(env,
		"GIT_CONFIG_GLOBAL="+os.DevNull,
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CEILING_DIRECTORIES="+ceiling,
		"GIT_ALLOW_PROTOCOL=",
	)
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
	if err := os.Setenv("STARTUP_HELPER_PID", fmt.Sprint(os.Getpid())); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(3)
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
	if _, err := git.VerifyRepository(ctx, t.TempDir(), "o/r"); !errors.Is(err, context.Canceled) {
		t.Errorf("verify repository with canceled context: %v", err)
	}
}

func TestStartupSignalDuringRepositoryVerification(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("uses Linux signals and shell stubs")
	}
	dir := t.TempDir()
	state, cache := t.TempDir(), t.TempDir()
	callsPath := filepath.Join(dir, "calls")
	writeFixture(t, dir, "config.json", `{"repo":"o/r","coder":"claude","log_dir":"logs"}`)
	writeStartupStub(t, dir, "git", `
echo "git $*" >> "$STARTUP_CALLS"
[ "$PPID" = "$STARTUP_HELPER_PID" ] || exit 1
kill -TERM "$PPID" || exit 1
exec /bin/sleep 5
`)
	writeStartupStub(t, dir, "gh", `echo gh >> "$STARTUP_CALLS"; exit 1`)
	writeStartupStub(t, dir, "claude", `echo claude >> "$STARTUP_CALLS"; exit 1`)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestStartupHelperProcess$") //nolint:gosec // isolated helper process
	cmd.Dir = dir
	cmd.Env = append(startupGitEnv(dir),
		"STARTUP_CONFIG="+filepath.Join(dir, "config.json"),
		"STARTUP_CALLS="+callsPath,
		"PATH="+dir,
		"XDG_STATE_HOME="+state,
		"XDG_CACHE_HOME="+cache,
	)
	out, err := cmd.CombinedOutput()
	if err != nil || cmd.ProcessState.ExitCode() != exitOK {
		t.Fatalf("exit: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "shutdown requested during repository verification") || strings.Contains(string(out), "failed to verify local checkout") {
		t.Errorf("unexpected shutdown diagnostic:\n%s", out)
	}
	calls, err := os.ReadFile(callsPath)
	if err != nil || string(calls) != "git rev-parse --show-toplevel\n" {
		t.Errorf("unexpected startup calls: %q, %v", calls, err)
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
