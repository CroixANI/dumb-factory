package git

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	tasksFile   = "openspec/changes/demo/tasks.md"
	tasksOpen   = "- [x] 1.1 Done\n- [ ] 1.2 Open\n"
	tasksTicked = "- [x] 1.1 Done\n- [x] 1.2 Open\n"
)

// isolateGit keeps the manager's git commands away from user configuration.
func isolateGit(t *testing.T) {
	t.Helper()
	requireGit(t)
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_AUTHOR_NAME", "Test")
	t.Setenv("GIT_AUTHOR_EMAIL", "test@example.com")
	t.Setenv("GIT_COMMITTER_NAME", "Test")
	t.Setenv("GIT_COMMITTER_EMAIL", "test@example.com")
}

func writeTestFile(t *testing.T, dir, rel, content string) {
	t.Helper()
	p := filepath.Join(dir, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func readTestFile(t *testing.T, dir, rel string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, rel))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// commitIn commits one file in dir and returns the new HEAD.
func commitIn(t *testing.T, dir, rel, content string) string {
	t.Helper()
	writeTestFile(t, dir, rel, content)
	runGit(t, dir, "add", rel)
	runGit(t, dir, "commit", "-q", "-m", "change "+rel)
	return runGit(t, dir, "rev-parse", "HEAD")
}

// pushBranchFile commits one file on branch in a separate clone of remote,
// pushes it and returns the pushed commit.
func pushBranchFile(t *testing.T, remote, branch, rel, content string) string {
	t.Helper()
	other := filepath.Join(t.TempDir(), "other")
	runGit(t, filepath.Dir(other), "clone", "-q", remote, other)
	if runGit(t, other, "ls-remote", "--heads", "origin", branch) != "" {
		runGit(t, other, "checkout", "-q", "-b", branch, "origin/"+branch)
	} else {
		runGit(t, other, "checkout", "-q", "-b", branch)
	}
	sha := commitIn(t, other, rel, content)
	runGit(t, other, "push", "-q", "origin", branch)
	return sha
}

func refSHA(t *testing.T, repo, ref string) string {
	t.Helper()
	return runGit(t, repo, "rev-parse", "--verify", ref)
}

func refExists(t *testing.T, repo, ref string) bool {
	t.Helper()
	cmd := exec.Command("git", "-C", repo, "rev-parse", "--verify", "--quiet", ref)
	cmd.Env = testGitEnv()
	return cmd.Run() == nil
}

func preservedRefs(t *testing.T, repo string) []string {
	t.Helper()
	out := runGit(t, repo, "for-each-ref", "--format=%(refname)", "refs/dumb-factory")
	if out == "" {
		return nil
	}
	return strings.Split(out, "\n")
}

func listsWorktree(t *testing.T, repo, path string) bool {
	t.Helper()
	for _, e := range parseWorktreeList(runGit(t, repo, "worktree", "list", "--porcelain")) {
		if samePath(e.path, path) {
			return true
		}
	}
	return false
}

func assertNoPath(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("%s exists: %v", path, err)
	}
}

// releaseQuietly releases b in a defer where the outcome does not matter.
func releaseQuietly(b *BranchWorktree) { _, _ = b.Release() }

func mustPrepare(t *testing.T, m *WorktreeManager, name, branch, head string) *BranchWorktree {
	t.Helper()
	b, err := m.PrepareVerifiedBranch(context.Background(), name, branch, head)
	if err != nil {
		t.Fatalf("PrepareVerifiedBranch(%s, %s): %v", name, branch, err)
	}
	return b
}

func retainedOf(t *testing.T, err error) *RetainedError {
	t.Helper()
	var re *RetainedError
	if !errors.Is(err, ErrWorktreeRetained) || !errors.As(err, &re) {
		t.Fatalf("err = %v, want a *RetainedError", err)
	}
	return re
}

// installGitWrapper puts a git script first on PATH. The script runs the real
// git as "$DUMB_FACTORY_TEST_REAL_GIT"; after is shell run once a real
// `git -C <dir> worktree add <path> <branch>` has finished ($5 is the path).
func installGitWrapper(t *testing.T, after string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("Git wrapper requires a POSIX shell and signals")
	}
	gitBinary, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git binary not available")
	}
	script := `#!/bin/sh
if [ "$3" = "worktree" ] && [ "$4" = "add" ]; then
    "$DUMB_FACTORY_TEST_REAL_GIT" "$@" || exit $?
` + after + `
    exit 0
fi
exec "$DUMB_FACTORY_TEST_REAL_GIT" "$@"
`
	wrapper := t.TempDir()
	if err := os.WriteFile(filepath.Join(wrapper, "git"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", wrapper+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("DUMB_FACTORY_TEST_REAL_GIT", gitBinary)
}

// verifiedFixture is a clone whose origin has repairBranch at head (one
// commit on top of main that ticks task 1.1 of an OpenSpec checklist).
type verifiedFixture struct {
	clone, remote, head string
	m                   *WorktreeManager
}

func newVerifiedFixture(t *testing.T) verifiedFixture {
	t.Helper()
	isolateGit(t)
	clone, remote := newRepoWithRemote(t)
	head := pushBranchFile(t, remote, repairBranch, tasksFile, tasksOpen)
	return verifiedFixture{clone: clone, remote: remote, head: head, m: newTestManager(t, clone)}
}

func TestPrepareVerifiedBranchChecksOutExpectedHead(t *testing.T) {
	f := newVerifiedFixture(t)
	// Origin's other branches and main moving do not matter; an upper-case id
	// is the same commit.
	b, err := f.m.PrepareVerifiedBranch(context.Background(), "fix-pr-9", repairBranch, strings.ToUpper(f.head))
	if err != nil {
		t.Fatalf("PrepareVerifiedBranch: %v", err)
	}
	if b.Path() != f.m.NamedWorktreePath("fix-pr-9") || b.Branch() != repairBranch || b.HeadSHA() != f.head {
		t.Fatalf("lease = %s %s %s", b.Path(), b.Branch(), b.HeadSHA())
	}
	if got := runGit(t, b.Path(), "symbolic-ref", "HEAD"); got != "refs/heads/"+repairBranch {
		t.Errorf("attached to %q", got)
	}
	if got := runGit(t, b.Path(), "rev-parse", "HEAD"); got != f.head {
		t.Errorf("HEAD = %s, want %s", got, f.head)
	}
	if got := refSHA(t, f.clone, "refs/heads/"+repairBranch); got != f.head {
		t.Errorf("local branch = %s, want %s", got, f.head)
	}
	if cfg := runGit(t, f.clone, "config", "--local", "--list"); strings.Contains(cfg, "branch."+repairBranch) {
		t.Errorf("branch has upstream configuration:\n%s", cfg)
	}
	if got := readTestFile(t, b.Path(), tasksFile); got != tasksOpen {
		t.Errorf("checklist = %q", got)
	}

	ref, err := b.Release()
	if err != nil || ref != "" {
		t.Fatalf("Release = %q, %v", ref, err)
	}
	assertNoPath(t, b.Path())
	if listsWorktree(t, f.clone, b.Path()) {
		t.Error("worktree still registered after release")
	}
	if !refExists(t, f.clone, "refs/heads/"+repairBranch) {
		t.Error("branch removed by release")
	}
	if refs := preservedRefs(t, f.clone); len(refs) != 0 {
		t.Errorf("unexpected preserved refs %v", refs)
	}
	// A second release is a no-op, and the name can be used again.
	if ref, err := b.Release(); err != nil || ref != "" {
		t.Fatalf("second Release = %q, %v", ref, err)
	}
	mustPrepare(t, f.m, "fix-pr-9", repairBranch, f.head)
}

func TestPrepareVerifiedBranchMovesLocalBranchOnlyForward(t *testing.T) {
	f := newVerifiedFixture(t)

	t.Run("missing", func(t *testing.T) {
		b := mustPrepare(t, f.m, "missing", repairBranch, f.head)
		defer releaseQuietly(b)
		if got := refSHA(t, f.clone, "refs/heads/"+repairBranch); got != f.head {
			t.Errorf("created at %s, want %s", got, f.head)
		}
	})

	t.Run("equal", func(t *testing.T) {
		runGit(t, f.clone, "branch", "-f", repairBranch, f.head)
		b := mustPrepare(t, f.m, "equal", repairBranch, f.head)
		defer releaseQuietly(b)
	})

	t.Run("fast-forward", func(t *testing.T) {
		runGit(t, f.clone, "fetch", "-q", "origin")
		runGit(t, f.clone, "branch", "-f", repairBranch, "main")
		newer := pushBranchFile(t, f.remote, repairBranch, "second.txt", "2\n")
		b := mustPrepare(t, f.m, "ff", repairBranch, newer)
		defer releaseQuietly(b)
		if got := refSHA(t, f.clone, "refs/heads/"+repairBranch); got != newer {
			t.Errorf("local branch = %s, want %s", got, newer)
		}
		// The earlier commit's marks come with the checkout.
		if got := readTestFile(t, b.Path(), tasksFile); got != tasksOpen {
			t.Errorf("checklist = %q", got)
		}
	})
}

func TestPrepareVerifiedBranchRefusesAheadAndDiverged(t *testing.T) {
	f := newVerifiedFixture(t)
	runGit(t, f.clone, "fetch", "-q", "origin")

	t.Run("ahead keeps marks", func(t *testing.T) {
		runGit(t, f.clone, "checkout", "-q", "-b", repairBranch, f.head)
		ahead := commitIn(t, f.clone, tasksFile, tasksTicked)
		runGit(t, f.clone, "checkout", "-q", "main")
		_, err := f.m.PrepareVerifiedBranch(context.Background(), "ahead", repairBranch, f.head)
		if !errors.Is(err, ErrBranchDiverged) {
			t.Fatalf("err = %v, want ErrBranchDiverged", err)
		}
		if got := refSHA(t, f.clone, "refs/heads/"+repairBranch); got != ahead {
			t.Errorf("local branch moved to %s", got)
		}
		assertNoPath(t, f.m.NamedWorktreePath("ahead"))
		runGit(t, f.clone, "branch", "-q", "-D", repairBranch)
	})

	t.Run("diverged", func(t *testing.T) {
		runGit(t, f.clone, "checkout", "-q", "-b", repairBranch, "main")
		other := commitIn(t, f.clone, "local.txt", "local\n")
		runGit(t, f.clone, "checkout", "-q", "main")
		_, err := f.m.PrepareVerifiedBranch(context.Background(), "diverged", repairBranch, f.head)
		if !errors.Is(err, ErrBranchDiverged) {
			t.Fatalf("err = %v, want ErrBranchDiverged", err)
		}
		if got := refSHA(t, f.clone, "refs/heads/"+repairBranch); got != other {
			t.Errorf("local branch moved to %s", got)
		}
		assertNoPath(t, f.m.NamedWorktreePath("diverged"))
	})
}

func TestPrepareVerifiedBranchRefusesStaleHead(t *testing.T) {
	f := newVerifiedFixture(t)
	runGit(t, f.clone, "fetch", "-q", "origin")
	runGit(t, f.clone, "branch", repairBranch, f.head)
	newer := pushBranchFile(t, f.remote, repairBranch, "second.txt", "2\n")

	for name, expected := range map[string]string{
		"reviewed head superseded": f.head,
		"unknown commit":           strings.Repeat("ab", 20),
	} {
		t.Run(name, func(t *testing.T) {
			_, err := f.m.PrepareVerifiedBranch(context.Background(), "stale", repairBranch, expected)
			if !errors.Is(err, ErrStaleHead) {
				t.Fatalf("err = %v, want ErrStaleHead", err)
			}
			// A fast-forward was possible, but a stale caller moves nothing.
			if got := refSHA(t, f.clone, "refs/heads/"+repairBranch); got != f.head {
				t.Errorf("local branch moved to %s", got)
			}
			assertNoPath(t, f.m.NamedWorktreePath("stale"))
		})
	}
	// The fetched head itself still works.
	releaseQuietly(mustPrepare(t, f.m, "fresh", repairBranch, newer))
}

func TestPrepareVerifiedBranchRefusesBusyBranch(t *testing.T) {
	f := newVerifiedFixture(t)
	runGit(t, f.clone, "fetch", "-q", "origin")
	runGit(t, f.clone, "checkout", "-q", "-b", repairBranch, "main")
	older := refSHA(t, f.clone, "refs/heads/"+repairBranch)

	// Checked out in the primary checkout: busy, and not fast-forwarded.
	_, err := f.m.PrepareVerifiedBranch(context.Background(), "primary", repairBranch, f.head)
	if !errors.Is(err, ErrBranchBusy) {
		t.Fatalf("err = %v, want ErrBranchBusy", err)
	}
	if got := refSHA(t, f.clone, "refs/heads/"+repairBranch); got != older {
		t.Errorf("busy branch moved to %s", got)
	}
	runGit(t, f.clone, "checkout", "-q", "main")

	// Held by another slot's lease: busy, and the message names the holder.
	first := mustPrepare(t, f.m, "first", repairBranch, f.head)
	defer releaseQuietly(first)
	_, err = f.m.PrepareVerifiedBranch(context.Background(), "second", repairBranch, f.head)
	if !errors.Is(err, ErrBranchBusy) || !strings.Contains(err.Error(), first.Path()) {
		t.Fatalf("err = %v, want ErrBranchBusy naming %s", err, first.Path())
	}
	assertNoPath(t, f.m.NamedWorktreePath("second"))
}

func TestPrepareVerifiedBranchNeverReplacesAnOccupiedPath(t *testing.T) {
	f := newVerifiedFixture(t)
	runGit(t, f.clone, "fetch", "-q", "origin")
	runGit(t, f.clone, "branch", repairBranch, "main")
	older := refSHA(t, f.clone, "refs/heads/"+repairBranch)

	t.Run("existing directory", func(t *testing.T) {
		path := f.m.NamedWorktreePath("taken")
		writeTestFile(t, path, "precious.txt", "keep\n")
		_, err := f.m.PrepareVerifiedBranch(context.Background(), "taken", repairBranch, f.head)
		if !errors.Is(err, ErrWorktreePathOccupied) {
			t.Fatalf("err = %v, want ErrWorktreePathOccupied", err)
		}
		if got := readTestFile(t, path, "precious.txt"); got != "keep\n" {
			t.Errorf("file = %q", got)
		}
		if got := refSHA(t, f.clone, "refs/heads/"+repairBranch); got != older {
			t.Errorf("branch moved to %s despite the occupied path", got)
		}
	})

	t.Run("registered but missing", func(t *testing.T) {
		path := f.m.NamedWorktreePath("ghost")
		runGit(t, f.clone, "worktree", "add", "-q", "--detach", path, "main")
		if err := os.RemoveAll(path); err != nil {
			t.Fatal(err)
		}
		_, err := f.m.PrepareVerifiedBranch(context.Background(), "ghost", repairBranch, f.head)
		if !errors.Is(err, ErrWorktreePathOccupied) {
			t.Fatalf("err = %v, want ErrWorktreePathOccupied", err)
		}
	})

	t.Run("active lease of another branch", func(t *testing.T) {
		other := pushBranchFile(t, f.remote, "feat/issue-8-y", "y.txt", "y\n")
		lease := mustPrepare(t, f.m, "shared", "feat/issue-8-y", other)
		writeTestFile(t, lease.Path(), "work.txt", "in progress\n")
		_, err := f.m.PrepareVerifiedBranch(context.Background(), "shared", repairBranch, f.head)
		if !errors.Is(err, ErrWorktreeLeased) {
			t.Fatalf("err = %v, want ErrWorktreeLeased", err)
		}
		// The unverified lifecycle cannot force-remove or replace it either.
		if err := f.m.CleanupNamed("shared"); !errors.Is(err, ErrWorktreeLeased) {
			t.Errorf("CleanupNamed = %v, want ErrWorktreeLeased", err)
		}
		if _, err := f.m.PrepareNamed(context.Background(), "shared"); !errors.Is(err, ErrWorktreeLeased) {
			t.Errorf("PrepareNamed = %v, want ErrWorktreeLeased", err)
		}
		if got := readTestFile(t, lease.Path(), "work.txt"); got != "in progress\n" {
			t.Errorf("work = %q", got)
		}
		if _, err := lease.Release(); !errors.Is(err, ErrWorktreeRetained) {
			t.Errorf("Release = %v, want retention of untracked work", err)
		}
	})
}

func TestPrepareVerifiedBranchRejectsInvalidInput(t *testing.T) {
	f := newVerifiedFixture(t)
	for _, c := range []struct{ name, branch, head string }{
		{"n", "-x", f.head},
		{"n", "a..b", f.head},
		{"n", "", f.head},
		{"n", "main", f.head},
		{"n", "refs/heads/" + repairBranch, f.head},
		{"n", "a b", f.head},
		{"n", repairBranch, ""},
		{"n", repairBranch, f.head[:12]},
		{"n", repairBranch, strings.Repeat("g", 40)},
		{"", repairBranch, f.head},
		{" ", repairBranch, f.head},
		{"a/b", repairBranch, f.head},
		{"..", repairBranch, f.head},
		{"has space", repairBranch, f.head},
		{"n", "missing-branch", f.head},
	} {
		if b, err := f.m.PrepareVerifiedBranch(context.Background(), c.name, c.branch, c.head); err == nil {
			releaseQuietly(b)
			t.Errorf("accepted name=%q branch=%q head=%q", c.name, c.branch, c.head)
		}
	}
	if entries, _ := os.ReadDir(f.m.WorktreesDir()); len(entries) != 0 {
		t.Errorf("worktrees dir not empty: %v", entries)
	}
	if refExists(t, f.clone, "refs/heads/"+repairBranch) {
		t.Error("rejected input created a branch")
	}
}

func TestVerifiedBranchKeepsOpenSpecMarksAndLocalWork(t *testing.T) {
	f := newVerifiedFixture(t)
	b := mustPrepare(t, f.m, "fix-pr-9", repairBranch, f.head)
	// The coder ticks the next task and commits, then makes one more edit.
	ticked := commitIn(t, b.Path(), tasksFile, tasksTicked)
	writeTestFile(t, b.Path(), tasksFile, tasksTicked+"- [ ] 1.3 New\n")

	ref, err := b.Release()
	re := retainedOf(t, err)
	if ref == "" || re.PreservedRef != ref || refSHA(t, f.clone, ref) != ticked {
		t.Fatalf("preserved ref %q does not hold %s", ref, ticked)
	}
	if got := readTestFile(t, b.Path(), tasksFile); got != tasksTicked+"- [ ] 1.3 New\n" {
		t.Errorf("uncommitted edit lost: %q", got)
	}
	// The unpublished commit also keeps its marks in the local branch, so a
	// fresh prepare of the old remote head refuses instead of resetting.
	runGit(t, b.Path(), "checkout", "-q", "--", tasksFile)
	if _, err := b.Release(); err != nil {
		t.Fatalf("Release after cleanup: %v", err)
	}
	_, err = f.m.PrepareVerifiedBranch(context.Background(), "again", repairBranch, f.head)
	if !errors.Is(err, ErrBranchDiverged) {
		t.Fatalf("err = %v, want ErrBranchDiverged", err)
	}
	if show := runGit(t, f.clone, "show", "refs/heads/"+repairBranch+":"+tasksFile); show+"\n" != tasksTicked {
		t.Errorf("local marks = %q", show)
	}
}

func TestReleaseRetainsWorkItCannotProveSafe(t *testing.T) {
	cases := []struct {
		name  string
		work  func(t *testing.T, dir string)
		fixed func(t *testing.T, dir string)
	}{
		{"untracked file",
			func(t *testing.T, dir string) { writeTestFile(t, dir, "new.txt", "x\n") },
			func(_ *testing.T, dir string) { _ = os.Remove(filepath.Join(dir, "new.txt")) }},
		{"untracked file in a new directory",
			func(t *testing.T, dir string) { writeTestFile(t, dir, "deep/er/new.txt", "x\n") },
			func(_ *testing.T, dir string) { _ = os.RemoveAll(filepath.Join(dir, "deep")) }},
		{"staged new file",
			func(t *testing.T, dir string) {
				writeTestFile(t, dir, "new.txt", "x\n")
				runGit(t, dir, "add", "new.txt")
			},
			func(t *testing.T, dir string) { runGit(t, dir, "rm", "-q", "-f", "new.txt") }},
		{"modified tracked file",
			func(t *testing.T, dir string) { writeTestFile(t, dir, tasksFile, tasksTicked) },
			func(t *testing.T, dir string) { runGit(t, dir, "checkout", "-q", "--", tasksFile) }},
		{"staged modification",
			func(t *testing.T, dir string) {
				writeTestFile(t, dir, tasksFile, tasksTicked)
				runGit(t, dir, "add", tasksFile)
			},
			func(t *testing.T, dir string) { runGit(t, dir, "reset", "-q", "--hard") }},
		{"staged deletion",
			func(t *testing.T, dir string) { runGit(t, dir, "rm", "-q", tasksFile) },
			func(t *testing.T, dir string) { runGit(t, dir, "reset", "-q", "--hard") }},
		{"merge in progress",
			func(t *testing.T, dir string) {
				gitDir := runGit(t, dir, "rev-parse", "--absolute-git-dir")
				writeTestFile(t, gitDir, "MERGE_HEAD", runGit(t, dir, "rev-parse", "main")+"\n")
			},
			func(t *testing.T, dir string) {
				_ = os.Remove(filepath.Join(runGit(t, dir, "rev-parse", "--absolute-git-dir"), "MERGE_HEAD"))
			}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newVerifiedFixture(t)
			name := "fix-pr-9"
			b := mustPrepare(t, f.m, name, repairBranch, f.head)
			c.work(t, b.Path())

			_, err := b.Release()
			re := retainedOf(t, err)
			if re.Path != b.Path() || !strings.Contains(err.Error(), b.Path()) || !strings.Contains(err.Error(), "git worktree remove") {
				t.Errorf("error is not actionable: %v", err)
			}
			if _, statErr := os.Stat(b.Path()); statErr != nil {
				t.Fatalf("checkout removed: %v", statErr)
			}
			if !listsWorktree(t, f.clone, b.Path()) {
				t.Error("worktree metadata removed")
			}

			// Retries never force: every route to the path refuses it.
			if _, err := b.Release(); !errors.Is(err, ErrWorktreeRetained) {
				t.Errorf("retry Release = %v", err)
			}
			if err := f.m.CleanupNamed(name); !errors.Is(err, ErrWorktreeRetained) {
				t.Errorf("CleanupNamed = %v", err)
			}
			if _, err := f.m.PrepareNamed(context.Background(), name); !errors.Is(err, ErrWorktreeRetained) {
				t.Errorf("PrepareNamed = %v", err)
			}
			if _, _, err := f.m.PrepareBranch(context.Background(), name, repairBranch); !errors.Is(err, ErrBranchBusy) {
				t.Errorf("PrepareBranch = %v", err)
			}
			if _, err := f.m.PrepareVerifiedBranch(context.Background(), name, repairBranch, f.head); !errors.Is(err, ErrWorktreeRetained) {
				t.Errorf("PrepareVerifiedBranch = %v", err)
			}

			// Close keeps the checkout, the directories to it and the metadata.
			err = f.m.Close()
			if re := retainedOf(t, err); re.Path != b.Path() {
				t.Errorf("Close names %q", re.Path)
			}
			if _, statErr := os.Stat(b.Path()); statErr != nil {
				t.Fatalf("Close removed the retained checkout: %v", statErr)
			}
			if !listsWorktree(t, f.clone, b.Path()) {
				t.Error("Close pruned the retained worktree")
			}

			// Once the work is dealt with, the same release removes it.
			c.fixed(t, b.Path())
			if _, err := b.Release(); err != nil {
				t.Fatalf("Release after the work was dealt with: %v", err)
			}
			assertNoPath(t, b.Path())
			if err := f.m.Close(); err != nil {
				t.Errorf("Close: %v", err)
			}
			assertNoPath(t, f.m.RuntimeRoot())
		})
	}
}

func TestReleasePreservesUnpublishedCommits(t *testing.T) {
	t.Run("clean checkout is removed", func(t *testing.T) {
		f := newVerifiedFixture(t)
		b := mustPrepare(t, f.m, "fix-pr-9", repairBranch, f.head)
		fix := commitIn(t, b.Path(), "fix.txt", "fix\n")

		ref, err := b.Release()
		if err != nil {
			t.Fatalf("Release: %v", err)
		}
		if !strings.HasPrefix(ref, preservedRefPrefix) || refSHA(t, f.clone, ref) != fix {
			t.Fatalf("ref %q does not hold %s", ref, fix)
		}
		if refSHA(t, f.clone, "refs/heads/"+repairBranch) != fix {
			t.Error("branch lost the commit")
		}
		assertNoPath(t, b.Path())
		if got := preservedRefs(t, f.clone); len(got) != 1 || got[0] != ref {
			t.Errorf("preserved refs = %v", got)
		}
	})

	t.Run("published commit needs no ref", func(t *testing.T) {
		f := newVerifiedFixture(t)
		b := mustPrepare(t, f.m, "fix-pr-9", repairBranch, f.head)
		commitIn(t, b.Path(), "fix.txt", "fix\n")
		runGit(t, b.Path(), "push", "-q", "origin", repairBranch)
		if ref, err := b.Release(); err != nil || ref != "" {
			t.Fatalf("Release = %q, %v", ref, err)
		}
	})

	t.Run("dirty checkout is retained with the ref", func(t *testing.T) {
		f := newVerifiedFixture(t)
		b := mustPrepare(t, f.m, "fix-pr-9", repairBranch, f.head)
		fix := commitIn(t, b.Path(), "fix.txt", "fix\n")
		writeTestFile(t, b.Path(), "scratch.txt", "x\n")
		ref, err := b.Release()
		re := retainedOf(t, err)
		if ref == "" || re.PreservedRef != ref || refSHA(t, f.clone, ref) != fix || !strings.Contains(err.Error(), ref) {
			t.Fatalf("ref %q, err %v", ref, err)
		}
	})

	t.Run("detached HEAD is retained with the ref", func(t *testing.T) {
		f := newVerifiedFixture(t)
		b := mustPrepare(t, f.m, "fix-pr-9", repairBranch, f.head)
		runGit(t, b.Path(), "checkout", "-q", "--detach")
		lost := commitIn(t, b.Path(), "lost.txt", "lost\n")
		ref, err := b.Release()
		_ = retainedOf(t, err)
		if ref == "" || refSHA(t, f.clone, ref) != lost {
			t.Fatalf("ref %q does not hold %s", ref, lost)
		}
		if _, statErr := os.Stat(b.Path()); statErr != nil {
			t.Fatal(statErr)
		}
	})
}

func TestReleaseRetainsAFolderThatIsNotItsWorktree(t *testing.T) {
	f := newVerifiedFixture(t)
	b := mustPrepare(t, f.m, "fix-pr-9", repairBranch, f.head)
	// Something replaced the checkout with an unrelated directory.
	runGit(t, f.clone, "worktree", "remove", "--force", b.Path())
	writeTestFile(t, b.Path(), "other.txt", "not ours\n")
	if _, err := b.Release(); !errors.Is(err, ErrWorktreeRetained) {
		t.Fatalf("Release = %v, want retention", err)
	}
	if got := readTestFile(t, b.Path(), "other.txt"); got != "not ours\n" {
		t.Errorf("file = %q", got)
	}
	if err := f.m.Close(); !errors.Is(err, ErrWorktreeRetained) {
		t.Errorf("Close = %v", err)
	}
	if got := readTestFile(t, b.Path(), "other.txt"); got != "not ours\n" {
		t.Errorf("Close removed the file: %q", got)
	}
}

func TestReleaseAfterTheDirectoryVanished(t *testing.T) {
	f := newVerifiedFixture(t)
	b := mustPrepare(t, f.m, "fix-pr-9", repairBranch, f.head)
	fix := commitIn(t, b.Path(), "fix.txt", "fix\n")
	if err := os.RemoveAll(b.Path()); err != nil {
		t.Fatal(err)
	}
	ref, err := b.Release()
	if err != nil {
		t.Fatalf("Release: %v", err)
	}
	if ref == "" || refSHA(t, f.clone, ref) != fix {
		t.Errorf("ref %q does not hold %s", ref, fix)
	}
	if listsWorktree(t, f.clone, b.Path()) {
		t.Error("stale metadata left")
	}
}

func TestReleaseRunsAfterCancellation(t *testing.T) {
	f := newVerifiedFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	b, err := f.m.PrepareVerifiedBranch(ctx, "fix-pr-9", repairBranch, f.head)
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	if _, err := b.Release(); err != nil {
		t.Fatalf("Release after cancellation: %v", err)
	}
	assertNoPath(t, b.Path())
}

func TestPrepareVerifiedBranchCanceledBeforeAnyChange(t *testing.T) {
	f := newVerifiedFixture(t)
	runGit(t, f.clone, "fetch", "-q", "origin")
	runGit(t, f.clone, "branch", repairBranch, "main")
	older := refSHA(t, f.clone, "refs/heads/"+repairBranch)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := f.m.PrepareVerifiedBranch(ctx, "fix-pr-9", repairBranch, f.head)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if got := refSHA(t, f.clone, "refs/heads/"+repairBranch); got != older {
		t.Errorf("branch moved to %s", got)
	}
	assertNoPath(t, f.m.NamedWorktreePath("fix-pr-9"))
}

func TestPrepareVerifiedBranchCancellationDuringAdd(t *testing.T) {
	f := newVerifiedFixture(t)
	// The add completes, but shutdown arrives before git reports it.
	installGitWrapper(t, `    kill -INT "$PPID"
    kill -STOP "$$"`)
	signalCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	ctx, cancel := context.WithTimeout(signalCtx, 20*time.Second)
	defer cancel()

	_, err := f.m.PrepareVerifiedBranch(ctx, "fix-pr-9", repairBranch, f.head)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	// The clean checkout nobody can use is removed by the bounded cleanup,
	// which does not depend on the canceled context.
	assertNoPath(t, f.m.NamedWorktreePath("fix-pr-9"))
	if listsWorktree(t, f.clone, f.m.NamedWorktreePath("fix-pr-9")) {
		t.Error("worktree metadata left behind")
	}
	if err := f.m.Close(); err != nil {
		t.Errorf("Close: %v", err)
	}
}

func TestPrepareVerifiedBranchKeepsAPartialCheckoutWithWork(t *testing.T) {
	f := newVerifiedFixture(t)
	installGitWrapper(t, `    echo "fatal: simulated failure" >&2
    echo "x" > "$5/leftover.txt"
    exit 1`)

	_, err := f.m.PrepareVerifiedBranch(context.Background(), "fix-pr-9", repairBranch, f.head)
	if err == nil || !strings.Contains(err.Error(), "simulated failure") {
		t.Fatalf("err = %v, want the add failure", err)
	}
	re := retainedOf(t, err)
	if _, statErr := os.Stat(filepath.Join(re.Path, "leftover.txt")); statErr != nil {
		t.Fatalf("partial checkout removed: %v", statErr)
	}
	// It survives Close and cannot be replaced.
	if err := f.m.Close(); !errors.Is(err, ErrWorktreeRetained) {
		t.Errorf("Close = %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(re.Path, "leftover.txt")); statErr != nil {
		t.Errorf("Close removed the partial checkout: %v", statErr)
	}
	if _, err := f.m.PrepareVerifiedBranch(context.Background(), "fix-pr-9", repairBranch, f.head); !errors.Is(err, ErrWorktreeRetained) {
		t.Errorf("retry = %v, want retention", err)
	}
}

func TestPrepareVerifiedBranchVerifiesTheAttachedBranch(t *testing.T) {
	f := newVerifiedFixture(t)
	installGitWrapper(t, `    "$DUMB_FACTORY_TEST_REAL_GIT" -C "$5" checkout -q --detach`)

	_, err := f.m.PrepareVerifiedBranch(context.Background(), "fix-pr-9", repairBranch, f.head)
	if !errors.Is(err, ErrCheckoutMismatch) {
		t.Fatalf("err = %v, want ErrCheckoutMismatch", err)
	}
	// A checkout that is not what was asked for is never handed out and never
	// force-removed: it stays and is named.
	_ = retainedOf(t, err)
	if _, statErr := os.Stat(f.m.NamedWorktreePath("fix-pr-9")); statErr != nil {
		t.Errorf("checkout removed: %v", statErr)
	}
}

func TestCloseReleasesActiveLeasesAndKeepsRetainedOnes(t *testing.T) {
	f := newVerifiedFixture(t)
	other := pushBranchFile(t, f.remote, "feat/issue-8-y", "y.txt", "y\n")

	// An unverified worktree is still removed by force, as before.
	oldStyle, err := f.m.PrepareNamed(context.Background(), "archive-milestone-3")
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, oldStyle, "scratch.txt", "x\n")

	clean := mustPrepare(t, f.m, "clean", repairBranch, f.head)
	dirty := mustPrepare(t, f.m, "dirty", "feat/issue-8-y", other)
	writeTestFile(t, dirty.Path(), "work.txt", "in progress\n")

	err = f.m.Close()
	re := retainedOf(t, err)
	if re.Path != dirty.Path() {
		t.Errorf("retained %q, want %q", re.Path, dirty.Path())
	}
	assertNoPath(t, clean.Path())
	assertNoPath(t, oldStyle)
	if got := readTestFile(t, dirty.Path(), "work.txt"); got != "in progress\n" {
		t.Errorf("work = %q", got)
	}
	if listsWorktree(t, f.clone, clean.Path()) || !listsWorktree(t, f.clone, dirty.Path()) {
		t.Error("worktree metadata does not match what was kept")
	}
	if entries, _ := os.ReadDir(f.m.WorktreesDir()); len(entries) != 1 {
		t.Errorf("worktrees dir = %v, want only the retained checkout", entries)
	}
}

func TestPrepareVerifiedBranchSlotsRunConcurrently(t *testing.T) {
	f := newVerifiedFixture(t)
	const slots = 4
	heads := make([]string, slots)
	branches := make([]string, slots)
	for i := range heads {
		branches[i] = fmt.Sprintf("feat/issue-%d-x", 20+i)
		heads[i] = pushBranchFile(t, f.remote, branches[i], fmt.Sprintf("f%d.txt", i), "x\n")
	}

	leases := make([]*BranchWorktree, slots)
	var wg sync.WaitGroup
	for i := 0; i < slots; i++ {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			b, err := f.m.PrepareVerifiedBranch(context.Background(), fmt.Sprintf("slot-%d", i), branches[i], heads[i])
			if err != nil {
				t.Errorf("slot %d: %v", i, err)
				return
			}
			leases[i] = b
		}()
	}
	// Two more workers race for one of the same branches under other names.
	var wins, busy int
	var mu sync.Mutex
	var extra []*BranchWorktree
	for i := 0; i < 2; i++ {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			b, err := f.m.PrepareVerifiedBranch(context.Background(), fmt.Sprintf("dup-%d", i), repairBranch, f.head)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				wins++
				extra = append(extra, b)
			case errors.Is(err, ErrBranchBusy):
				busy++
			default:
				t.Errorf("dup %d: %v", i, err)
			}
		}()
	}
	wg.Wait()
	if wins != 1 || busy != 1 {
		t.Errorf("same-branch race: %d won, %d busy", wins, busy)
	}

	for i, b := range append(leases, extra...) {
		if b == nil {
			continue
		}
		i, b := i, b
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := b.Release(); err != nil {
				t.Errorf("release %d: %v", i, err)
			}
		}()
	}
	wg.Wait()
	if list := runGit(t, f.clone, "worktree", "list", "--porcelain"); strings.Count(list, "worktree ") != 1 {
		t.Errorf("worktrees left:\n%s", list)
	}
	if err := f.m.Close(); err != nil {
		t.Errorf("Close: %v", err)
	}
}

func TestParseWorktreeList(t *testing.T) {
	list := "worktree /repo\nHEAD abc\nbranch refs/heads/main\n\nworktree /w/one\nHEAD def\ndetached\n\nworktree /w/two\r\nbranch refs/heads/feat/x\r\n"
	got := parseWorktreeList(list)
	if len(got) != 3 || got[0].branch != "refs/heads/main" || !got[1].detached || got[1].branch != "" ||
		got[2].path != "/w/two" || got[2].branch != "refs/heads/feat/x" {
		t.Fatalf("parsed %+v", got)
	}
	if p, ok := branchHolder(got, "refs/heads/feat/x"); !ok || p != "/w/two" {
		t.Errorf("holder = %q, %v", p, ok)
	}
	if _, ok := branchHolder(got, "refs/heads/none"); ok {
		t.Error("found a holder of an unused branch")
	}
}
