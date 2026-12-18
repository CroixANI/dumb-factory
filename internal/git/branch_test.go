package git

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

const repairBranch = "feat/issue-7-x"

// pushRemoteBranch commits on repairBranch in a separate clone of remote and
// pushes it, returning the pushed commit.
func pushRemoteBranch(t *testing.T, remote, file string) string {
	t.Helper()
	other := filepath.Join(t.TempDir(), "other")
	runGit(t, filepath.Dir(other), "clone", "-q", remote, other)
	if out := runGit(t, other, "ls-remote", "--heads", "origin", repairBranch); out != "" {
		runGit(t, other, "checkout", "-q", "-b", repairBranch, "origin/"+repairBranch)
	} else {
		runGit(t, other, "checkout", "-q", "-b", repairBranch)
	}
	if err := os.WriteFile(filepath.Join(other, file), []byte(file+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, other, "add", file)
	runGit(t, other, "commit", "-q", "-m", "work "+file)
	runGit(t, other, "push", "-q", "origin", repairBranch)
	return runGit(t, other, "rev-parse", "HEAD")
}

func TestPrepareBranchChecksOutPublishedHead(t *testing.T) {
	requireGit(t)
	clone, remote := newRepoWithRemote(t)
	pushed := pushRemoteBranch(t, remote, "a.txt")
	m := newTestManager(t, clone)

	dir, head, err := m.PrepareBranch(context.Background(), "repair-pr-9", repairBranch)
	if err != nil {
		t.Fatalf("PrepareBranch: %v", err)
	}
	if head != pushed {
		t.Fatalf("head = %s, want %s", head, pushed)
	}
	if got := runGit(t, dir, "symbolic-ref", "--short", "HEAD"); got != repairBranch {
		t.Fatalf("checked out %q", got)
	}
	if err := m.CleanupNamed("repair-pr-9"); err != nil {
		t.Fatal(err)
	}

	// A later push fast-forwards the stale local branch.
	newer := pushRemoteBranch(t, remote, "b.txt")
	_, head, err = m.PrepareBranch(context.Background(), "repair-pr-9", repairBranch)
	if err != nil {
		t.Fatalf("PrepareBranch after remote push: %v", err)
	}
	if head != newer || runGit(t, clone, "rev-parse", "refs/heads/"+repairBranch) != newer {
		t.Fatalf("local branch not fast-forwarded to %s", newer)
	}
}

func TestPrepareBranchRefusesBusyBranch(t *testing.T) {
	requireGit(t)
	clone, remote := newRepoWithRemote(t)
	pushRemoteBranch(t, remote, "a.txt")
	m := newTestManager(t, clone)
	if _, _, err := m.PrepareBranch(context.Background(), "first", repairBranch); err != nil {
		t.Fatal(err)
	}
	// A second writer on the same branch is a duplicate worker.
	if _, _, err := m.PrepareBranch(context.Background(), "second", repairBranch); !errors.Is(err, ErrBranchBusy) {
		t.Fatalf("err = %v, want ErrBranchBusy", err)
	}
}

func TestPrepareBranchNeverResetsLocalCommits(t *testing.T) {
	requireGit(t)
	clone, remote := newRepoWithRemote(t)
	pushRemoteBranch(t, remote, "a.txt")
	runGit(t, clone, "fetch", "-q", "origin")
	runGit(t, clone, "checkout", "-q", "-b", repairBranch, "origin/"+repairBranch)
	if err := os.WriteFile(filepath.Join(clone, "local.txt"), []byte("local\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, clone, "add", "local.txt")
	runGit(t, clone, "-c", "user.name=T", "-c", "user.email=t@example.com", "commit", "-q", "-m", "local only")
	local := runGit(t, clone, "rev-parse", "HEAD")
	runGit(t, clone, "checkout", "-q", "main")

	m := newTestManager(t, clone)
	_, _, err := m.PrepareBranch(context.Background(), "repair-pr-9", repairBranch)
	if !errors.Is(err, ErrBranchDiverged) {
		t.Fatalf("err = %v, want ErrBranchDiverged", err)
	}
	if got := runGit(t, clone, "rev-parse", "refs/heads/"+repairBranch); got != local {
		t.Fatalf("local branch moved to %s", got)
	}
}

func TestPrepareBranchPreservesCancellation(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Git wrapper requires a POSIX shell and signals")
	}
	requireGit(t)
	gitBinary, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	clone, remote := newRepoWithRemote(t)
	local := pushRemoteBranch(t, remote, "a.txt")
	runGit(t, clone, "fetch", "-q", "origin")
	runGit(t, clone, "branch", repairBranch, "origin/"+repairBranch)
	pushRemoteBranch(t, remote, "b.txt")
	m := newTestManager(t, clone)

	wrapper := t.TempDir()
	const script = `#!/bin/sh
if [ "$3" = "$DUMB_FACTORY_TEST_CANCEL_GIT" ]; then
    kill -INT "$PPID"
    kill -STOP "$$"
fi
exec "$DUMB_FACTORY_TEST_REAL_GIT" "$@"
`
	if err := os.WriteFile(filepath.Join(wrapper, "git"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", wrapper+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("DUMB_FACTORY_TEST_REAL_GIT", gitBinary)
	for _, command := range []string{"check-ref-format", "merge-base"} {
		t.Run(command, func(t *testing.T) {
			t.Setenv("DUMB_FACTORY_TEST_CANCEL_GIT", command)
			signalCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
			defer stop()
			ctx, cancel := context.WithTimeout(signalCtx, 10*time.Second)
			defer cancel()
			const name = "repair-pr-9"
			_, _, err := m.PrepareBranch(ctx, name, repairBranch)
			if !errors.Is(err, context.Canceled) || errors.Is(err, ErrBranchDiverged) {
				t.Fatalf("PrepareBranch: %v, want cancellation without divergence", err)
			}
			if _, err := os.Stat(m.NamedWorktreePath(name)); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("worktree exists after cancellation: %v", err)
			}
			if got := runGit(t, clone, "rev-parse", "refs/heads/"+repairBranch); got != local {
				t.Errorf("local branch moved to %s, want %s", got, local)
			}
		})
	}
}

func TestPrepareBranchRejectsInvalidInput(t *testing.T) {
	requireGit(t)
	clone, _ := newRepoWithRemote(t)
	m := newTestManager(t, clone)
	for _, b := range []string{"-x", "a..b", ""} {
		if _, _, err := m.PrepareBranch(context.Background(), "n", b); err == nil {
			t.Errorf("branch %q accepted", b)
		}
	}
	if _, _, err := m.PrepareBranch(context.Background(), " ", repairBranch); err == nil {
		t.Error("empty worktree name accepted")
	}
	if _, _, err := m.PrepareBranch(context.Background(), "n", "missing-branch"); err == nil {
		t.Error("unknown remote branch accepted")
	}
}
