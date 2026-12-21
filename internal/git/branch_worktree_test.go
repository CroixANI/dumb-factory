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

	"dumb-factory/internal/hostcmd"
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
// `git -C <dir> worktree add ...` has finished ($wt_path is the new path).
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
    # The new path is the second to last argument.
    for a in "$@"; do wt_path=$wt_prev; wt_prev=$a; done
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

// installRawGitWrapper puts a git script first on PATH that runs before: shell
// that may exit, then the real git.
func installRawGitWrapper(t *testing.T, before string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("Git wrapper requires a POSIX shell and signals")
	}
	gitBinary, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git binary not available")
	}
	script := "#!/bin/sh\n" + before + "\nexec \"$DUMB_FACTORY_TEST_REAL_GIT\" \"$@\"\n"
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
			if re.Path != b.Path() || re.Unproven || !strings.Contains(err.Error(), b.Path()) || !strings.Contains(err.Error(), "local ref") {
				t.Errorf("error is not actionable: %v", err)
			}
			// No unconditional advice to unlock or remove it by hand.
			if strings.Contains(err.Error(), "git worktree unlock") || strings.Contains(err.Error(), "git worktree remove") {
				t.Errorf("error advises a destructive command: %v", err)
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
			// The path is protected before anything else is looked at; under
			// another name the branch is busy.
			if _, _, err := f.m.PrepareBranch(context.Background(), name, repairBranch); !errors.Is(err, ErrWorktreeRetained) {
				t.Errorf("PrepareBranch = %v", err)
			}
			if _, _, err := f.m.PrepareBranch(context.Background(), name+"-other", repairBranch); !errors.Is(err, ErrBranchBusy) {
				t.Errorf("PrepareBranch under another name = %v", err)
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
	runGit(t, f.clone, "worktree", "remove", "-f", "-f", b.Path())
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
	// The add completes, but shutdown arrives before git reports it. A hook
	// the add started could still be running, so the checkout is not released.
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
	re := retainedOf(t, err)
	if re.Unproven || !strings.Contains(re.Reason, "hook") {
		t.Errorf("retention = %+v, want an owned checkout kept because a hook may run", re)
	}
	path := f.m.NamedWorktreePath("fix-pr-9")
	kept := func(when string) {
		t.Helper()
		if _, statErr := os.Stat(path); statErr != nil {
			t.Fatalf("%s: checkout removed: %v", when, statErr)
		}
		if e := worktreeEntryOf(t, f.clone, path); !e.locked || !strings.HasPrefix(e.lockReason, lockReasonPrefix) {
			t.Errorf("%s: lock = %v %q", when, e.locked, e.lockReason)
		}
	}
	kept("after the canceled add")
	if err := f.m.Close(); !errors.Is(err, ErrWorktreeRetained) {
		t.Fatalf("Close = %v, want retention", err)
	}
	kept("after Close")
}

func TestPrepareVerifiedBranchCancellationDuringTheFastForward(t *testing.T) {
	f := newVerifiedFixture(t)
	runGit(t, f.clone, "fetch", "-q", "origin")
	runGit(t, f.clone, "branch", repairBranch, "main")
	older := refSHA(t, f.clone, "refs/heads/"+repairBranch)
	installRawGitWrapper(t, `if [ "$3" = "merge" ]; then
    kill -INT "$PPID"
    kill -STOP "$$"
fi`)
	signalCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	ctx, cancel := context.WithTimeout(signalCtx, 20*time.Second)
	defer cancel()

	_, err := f.m.PrepareVerifiedBranch(ctx, "fix-pr-9", repairBranch, f.head)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	_ = retainedOf(t, err)
	path := f.m.NamedWorktreePath("fix-pr-9")
	for _, when := range []string{"after the canceled merge", "after Close"} {
		if when == "after Close" {
			if err := f.m.Close(); !errors.Is(err, ErrWorktreeRetained) {
				t.Fatalf("Close = %v, want retention", err)
			}
		}
		if _, statErr := os.Stat(path); statErr != nil {
			t.Fatalf("%s: checkout removed: %v", when, statErr)
		}
		if !listsWorktree(t, f.clone, path) {
			t.Errorf("%s: registration removed", when)
		}
		if got := refSHA(t, f.clone, "refs/heads/"+repairBranch); got != older {
			t.Errorf("%s: branch moved to %s", when, got)
		}
	}
}

func TestPrepareVerifiedBranchKeepsAPartialCheckoutWithWork(t *testing.T) {
	f := newVerifiedFixture(t)
	installGitWrapper(t, `    echo "fatal: simulated failure" >&2
    echo "x" > "$wt_path/leftover.txt"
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
	installGitWrapper(t, `    "$DUMB_FACTORY_TEST_REAL_GIT" -C "$wt_path" checkout -q --detach`)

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

func TestReleaseRetainsIgnoredAndHiddenWork(t *testing.T) {
	const secret = "local patch, not in git\n"
	cases := []struct {
		name  string
		rel   string // file whose bytes must survive
		want  string
		work  func(t *testing.T, f verifiedFixture, dir string)
		fixed func(t *testing.T, dir string)
	}{
		{"ignored file", "settings.local", secret,
			func(t *testing.T, f verifiedFixture, dir string) {
				writeTestFile(t, f.clone, ".git/info/exclude", "*.local\nbuild/\n")
				writeTestFile(t, dir, "settings.local", secret)
			},
			func(_ *testing.T, dir string) { _ = os.Remove(filepath.Join(dir, "settings.local")) }},
		{"ignored directory", "build/out/x.bin", secret,
			func(t *testing.T, f verifiedFixture, dir string) {
				writeTestFile(t, f.clone, ".git/info/exclude", "*.local\nbuild/\n")
				writeTestFile(t, dir, "build/out/x.bin", secret)
			},
			func(_ *testing.T, dir string) { _ = os.RemoveAll(filepath.Join(dir, "build")) }},
		{"edit hidden by assume-unchanged", tasksFile, tasksTicked,
			func(t *testing.T, _ verifiedFixture, dir string) {
				runGit(t, dir, "update-index", "--assume-unchanged", tasksFile)
				writeTestFile(t, dir, tasksFile, tasksTicked)
			},
			func(t *testing.T, dir string) {
				runGit(t, dir, "update-index", "--no-assume-unchanged", tasksFile)
				runGit(t, dir, "checkout", "-q", "--", tasksFile)
			}},
		{"edit hidden by skip-worktree", tasksFile, tasksTicked,
			func(t *testing.T, _ verifiedFixture, dir string) {
				runGit(t, dir, "update-index", "--skip-worktree", tasksFile)
				writeTestFile(t, dir, tasksFile, tasksTicked)
			},
			func(t *testing.T, dir string) {
				runGit(t, dir, "update-index", "--no-skip-worktree", tasksFile)
				runGit(t, dir, "checkout", "-q", "--", tasksFile)
			}},
		{"flag set without an edit", tasksFile, tasksOpen,
			func(t *testing.T, _ verifiedFixture, dir string) {
				runGit(t, dir, "update-index", "--assume-unchanged", tasksFile)
			},
			func(t *testing.T, dir string) { runGit(t, dir, "update-index", "--no-assume-unchanged", tasksFile) }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newVerifiedFixture(t)
			b := mustPrepare(t, f.m, "fix-pr-9", repairBranch, f.head)
			c.work(t, f, b.Path())
			if status := runGit(t, b.Path(), "status", "--porcelain"); c.name != "ignored directory" && c.name != "ignored file" && status != "" {
				t.Fatalf("fixture error: plain status shows %q", status)
			}

			_, err := b.Release()
			_ = retainedOf(t, err)
			if got := readTestFile(t, b.Path(), c.rel); got != c.want {
				t.Errorf("after Release %s = %q, want %q", c.rel, got, c.want)
			}
			if err := f.m.Close(); !errors.Is(err, ErrWorktreeRetained) {
				t.Errorf("Close = %v, want retention", err)
			}
			if got := readTestFile(t, b.Path(), c.rel); got != c.want {
				t.Errorf("after Close %s = %q, want %q", c.rel, got, c.want)
			}

			c.fixed(t, b.Path())
			if _, err := b.Release(); err != nil {
				t.Fatalf("Release after the work was dealt with: %v", err)
			}
			assertNoPath(t, b.Path())
		})
	}
}

func TestProtectedWorktreeIsFoundThroughAnAlias(t *testing.T) {
	f := newVerifiedFixture(t)
	b := mustPrepare(t, f.m, "fix-pr-9", repairBranch, f.head)
	writeTestFile(t, b.Path(), "work.txt", "in progress\n")
	// On a case-insensitive file system "FIX-PR-9" is this directory; a link
	// gives every system a second name for it.
	alias := f.m.NamedWorktreePath("FIX-PR-9")
	if err := os.Symlink(b.Path(), alias); err != nil {
		t.Skipf("cannot create a link: %v", err)
	}

	if err := f.m.CleanupNamed("FIX-PR-9"); !errors.Is(err, ErrWorktreeLeased) {
		t.Errorf("CleanupNamed(alias) of an active lease = %v", err)
	}
	if _, err := f.m.PrepareNamed(context.Background(), "FIX-PR-9"); !errors.Is(err, ErrWorktreeLeased) {
		t.Errorf("PrepareNamed(alias) of an active lease = %v", err)
	}
	if _, err := b.Release(); !errors.Is(err, ErrWorktreeRetained) {
		t.Fatalf("Release = %v", err)
	}
	if err := f.m.CleanupNamed("FIX-PR-9"); !errors.Is(err, ErrWorktreeRetained) {
		t.Errorf("CleanupNamed(alias) of a retained checkout = %v", err)
	}
	if err := f.m.Close(); !errors.Is(err, ErrWorktreeRetained) {
		t.Errorf("Close = %v", err)
	}
	if got := readTestFile(t, b.Path(), "work.txt"); got != "in progress\n" {
		t.Errorf("work = %q", got)
	}
}

func TestRemoveTreeExceptRecognizesAliases(t *testing.T) {
	root := t.TempDir()
	writeTestFile(t, root, "real/keep/work.txt", "work\n")
	writeTestFile(t, root, "real/drop.txt", "x\n")
	writeTestFile(t, root, "other/x.txt", "x\n")
	if err := os.Symlink(filepath.Join(root, "real"), filepath.Join(root, "link")); err != nil {
		t.Skipf("cannot create a link: %v", err)
	}
	// The kept path is spelled through the link.
	if err := removeTreeExcept(root, []string{filepath.Join(root, "link", "keep")}); err != nil {
		t.Fatal(err)
	}
	if got := readTestFile(t, root, "real/keep/work.txt"); got != "work\n" {
		t.Errorf("kept work = %q", got)
	}
	assertNoPath(t, filepath.Join(root, "real", "drop.txt"))
	assertNoPath(t, filepath.Join(root, "other"))
}

func TestVanishedWorktreeKeepsItsRegisteredDetachedCommit(t *testing.T) {
	// A detached commit is reachable only from the worktree's HEAD; deleting
	// the directory must not let any prune drop it.
	setup := func(t *testing.T) (verifiedFixture, *BranchWorktree, string) {
		f := newVerifiedFixture(t)
		b := mustPrepare(t, f.m, "fix-pr-9", repairBranch, f.head)
		runGit(t, b.Path(), "checkout", "-q", "--detach")
		lost := commitIn(t, b.Path(), "lost.txt", "lost\n")
		if err := os.RemoveAll(b.Path()); err != nil {
			t.Fatal(err)
		}
		return f, b, lost
	}
	t.Run("Release", func(t *testing.T) {
		f, b, lost := setup(t)
		ref, err := b.Release()
		if err != nil || ref == "" || refSHA(t, f.clone, ref) != lost {
			t.Fatalf("Release = %q, %v", ref, err)
		}
		if listsWorktree(t, f.clone, b.Path()) {
			t.Error("stale metadata left")
		}
	})
	t.Run("Close", func(t *testing.T) {
		f, _, lost := setup(t)
		err := f.m.Close()
		var pe *PreservedError
		if !errors.Is(err, ErrCommitsPreserved) || !errors.As(err, &pe) || refSHA(t, f.clone, pe.Ref) != lost {
			t.Fatalf("Close = %v, want the preserved ref of %s", err, lost)
		}
	})
	// A locked registration is never pruned, so no cleanup can drop the
	// detached commit before Release saves it.
	kept := func(t *testing.T, f verifiedFixture, b *BranchWorktree, lost string) {
		t.Helper()
		if !listsWorktree(t, f.clone, b.Path()) {
			t.Error("registration of the vanished worktree was pruned")
		}
		if got := runGit(t, f.clone, "cat-file", "-t", lost); got != "commit" {
			t.Errorf("commit gone: %q", got)
		}
	}
	t.Run("Prune", func(t *testing.T) {
		f, b, lost := setup(t)
		if err := f.m.Prune(); err != nil {
			t.Fatalf("Prune: %v", err)
		}
		kept(t, f, b, lost)
	})
	t.Run("another cleanup", func(t *testing.T) {
		f, b, lost := setup(t)
		if err := f.m.CleanupNamed("some-other-name"); err != nil {
			t.Fatalf("CleanupNamed: %v", err)
		}
		kept(t, f, b, lost)
	})
	t.Run("restart", func(t *testing.T) {
		f, b, lost := setup(t)
		// A new process has an empty lease map and prunes at startup.
		restarted := newTestManager(t, f.clone)
		if err := restarted.Prune(); err != nil {
			t.Fatalf("Prune after restart: %v", err)
		}
		kept(t, f, b, lost)
		// Manual recovery: unlock, look at it, then prune.
		runGit(t, f.clone, "worktree", "unlock", b.Path())
		runGit(t, f.clone, "branch", "rescued", lost)
		runGit(t, f.clone, "worktree", "prune")
		if listsWorktree(t, f.clone, b.Path()) {
			t.Error("registration survived the manual prune")
		}
	})
	t.Run("unreadable branch fails closed", func(t *testing.T) {
		f, b, _ := setup(t)
		// A failed read of the branch is not the same as a missing branch.
		installRawGitWrapper(t, `if [ "$3" = "show-ref" ]; then echo "fatal: injected" >&2; exit 2; fi`)
		if _, err := b.Release(); !errors.Is(err, ErrWorktreeRetained) {
			t.Fatalf("Release = %v, want retention", err)
		}
		if !listsWorktree(t, f.clone, b.Path()) {
			t.Error("metadata pruned although the branch could not be read")
		}
	})
}

func TestPrepareVerifiedBranchFindsABranchInTheMiddleOfAnOperation(t *testing.T) {
	cases := map[string]struct{ rel, content string }{
		"rebase":       {"rebase-merge/head-name", "refs/heads/" + repairBranch + "\n"},
		"patch rebase": {"rebase-apply/head-name", "refs/heads/" + repairBranch + "\n"},
		"bisect":       {"BISECT_START", repairBranch + "\n"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			f := newVerifiedFixture(t)
			runGit(t, f.clone, "fetch", "-q", "origin")
			runGit(t, f.clone, "branch", repairBranch, "main")
			older := refSHA(t, f.clone, "refs/heads/"+repairBranch)
			// Another worktree has detached HEAD while it works on the branch.
			other := f.m.NamedWorktreePath("rebasing")
			runGit(t, f.clone, "worktree", "add", "-q", "--detach", other, "main")
			gitDir := runGit(t, other, "rev-parse", "--absolute-git-dir")
			writeTestFile(t, gitDir, c.rel, c.content)

			_, err := f.m.PrepareVerifiedBranch(context.Background(), "fix-pr-9", repairBranch, f.head)
			if !errors.Is(err, ErrBranchBusy) || !strings.Contains(err.Error(), other) {
				t.Fatalf("err = %v, want ErrBranchBusy naming %s", err, other)
			}
			if got := refSHA(t, f.clone, "refs/heads/"+repairBranch); got != older {
				t.Errorf("local branch moved to %s, want %s", got, older)
			}
			assertNoPath(t, f.m.NamedWorktreePath("fix-pr-9"))
		})
	}
}

func TestCleanupBudgetStartsAfterTheLockIsHeld(t *testing.T) {
	t.Run("budget is created under the lock", func(t *testing.T) {
		f := newVerifiedFixture(t)
		calls := 0
		f.m.cleanupContext = func() (context.Context, context.CancelFunc) {
			calls++
			select {
			case f.m.mu <- struct{}{}:
				f.m.mu.Unlock()
				t.Error("cleanup budget started before the lock was held")
			default:
			}
			return hostcmd.CleanupContext()
		}
		b := mustPrepare(t, f.m, "one", repairBranch, f.head)
		if _, err := b.Release(); err != nil {
			t.Fatal(err)
		}
		if err := f.m.Close(); err != nil {
			t.Fatal(err)
		}
		if calls != 2 {
			t.Errorf("cleanup budgets = %d, want one each for Release and Close", calls)
		}
	})

	t.Run("a long wait for the lock does not spend it", func(t *testing.T) {
		f := newVerifiedFixture(t)
		f.m.cleanupContext = func() (context.Context, context.CancelFunc) {
			return context.WithTimeout(context.Background(), 2*time.Second)
		}
		b := mustPrepare(t, f.m, "two", repairBranch, f.head)
		// Another slot holds the manager lock for longer than the budget.
		f.m.mu.Lock()
		done := make(chan error, 1)
		go func() {
			_, err := b.Release()
			done <- err
		}()
		time.Sleep(2500 * time.Millisecond)
		f.m.mu.Unlock()
		if err := <-done; err != nil {
			t.Fatalf("Release after a long wait: %v", err)
		}
		assertNoPath(t, b.Path())
	})
}

func TestCloseReportsPreservedCommitsOfACleanCheckout(t *testing.T) {
	f := newVerifiedFixture(t)
	b := mustPrepare(t, f.m, "fix-pr-9", repairBranch, f.head)
	fix := commitIn(t, b.Path(), "fix.txt", "fix\n")

	err := f.m.Close()
	var pe *PreservedError
	if !errors.Is(err, ErrCommitsPreserved) || !errors.As(err, &pe) {
		t.Fatalf("Close = %v, want a *PreservedError", err)
	}
	if pe.Path != b.Path() || pe.Branch != repairBranch || refSHA(t, f.clone, pe.Ref) != fix ||
		!strings.Contains(err.Error(), pe.Ref) || errors.Is(err, ErrWorktreeRetained) {
		t.Errorf("error = %v (%+v)", err, pe)
	}
	// The clean checkout itself is gone.
	assertNoPath(t, b.Path())
	assertNoPath(t, f.m.RuntimeRoot())
}

func worktreeEntryOf(t *testing.T, repo, path string) worktreeEntry {
	t.Helper()
	for _, e := range parseWorktreeList(runGit(t, repo, "worktree", "list", "--porcelain")) {
		if samePath(e.path, path) {
			return e
		}
	}
	t.Fatalf("%s is not registered", path)
	return worktreeEntry{}
}

func TestVerifiedWorktreeIsLockedAgainstMovesAndForeignLocksSurvive(t *testing.T) {
	f := newVerifiedFixture(t)
	b := mustPrepare(t, f.m, "fix-pr-9", repairBranch, f.head)
	if e := worktreeEntryOf(t, f.clone, b.Path()); !e.locked || e.lockReason != b.lockReason {
		t.Fatalf("lock = %v %q, want ours", e.locked, e.lockReason)
	}
	writeTestFile(t, b.Path(), "scratch.txt", "dirty\n")

	// Git itself refuses to move or remove a locked worktree, so the lease
	// cannot be made to point at a missing path while its work lives elsewhere.
	sibling := filepath.Join(f.m.WorktreesDir(), "moved")
	cmd := exec.Command("git", "-C", f.clone, "worktree", "move", b.Path(), sibling)
	cmd.Env = testGitEnv()
	if out, err := cmd.CombinedOutput(); err == nil {
		t.Fatalf("git worktree move succeeded: %s", out)
	}
	assertNoPath(t, sibling)
	if err := f.m.Close(); !errors.Is(err, ErrWorktreeRetained) {
		t.Fatalf("Close = %v, want retention", err)
	}
	if got := readTestFile(t, b.Path(), "scratch.txt"); got != "dirty\n" {
		t.Errorf("scratch = %q", got)
	}

	// A lock somebody else set is never lifted, even on a clean checkout.
	if err := os.Remove(filepath.Join(b.Path(), "scratch.txt")); err != nil {
		t.Fatal(err)
	}
	runGit(t, f.clone, "worktree", "unlock", b.Path())
	runGit(t, f.clone, "worktree", "lock", "--reason", "mine, not yours", b.Path())
	_, err := b.Release()
	_ = retainedOf(t, err)
	if e := worktreeEntryOf(t, f.clone, b.Path()); !e.locked || e.lockReason != "mine, not yours" {
		t.Errorf("foreign lock changed: %v %q", e.locked, e.lockReason)
	}
	if _, statErr := os.Stat(b.Path()); statErr != nil {
		t.Errorf("checkout removed: %v", statErr)
	}
	// Once the lock is gone, our own lock no longer vouches for the checkout,
	// and the marker alone never authorizes a cleanup that did not start with
	// this attempt's unlock: it stays, unproven.
	runGit(t, f.clone, "worktree", "unlock", b.Path())
	_, err = b.Release()
	if re := retainedOf(t, err); !re.Unproven {
		t.Errorf("retention is not marked unproven: %v", err)
	}
	if _, statErr := os.Stat(b.Path()); statErr != nil {
		t.Errorf("checkout removed: %v", statErr)
	}
}

func TestPrepareVerifiedBranchNeverMovesABranchSomeoneJustCheckedOut(t *testing.T) {
	f := newVerifiedFixture(t)
	runGit(t, f.clone, "fetch", "-q", "origin")
	runGit(t, f.clone, "branch", repairBranch, "main")
	older := refSHA(t, f.clone, "refs/heads/"+repairBranch)
	// The user switches the primary checkout to the branch after the busy
	// check but before the worktree is added.
	installRawGitWrapper(t, `if [ "$3" = "worktree" ] && [ "$4" = "add" ]; then
    "$DUMB_FACTORY_TEST_REAL_GIT" -C "$2" switch -q `+repairBranch+`
fi`)

	_, err := f.m.PrepareVerifiedBranch(context.Background(), "fix-pr-9", repairBranch, f.head)
	if err == nil {
		t.Fatal("prepared a branch that the primary checkout holds")
	}
	if got := refSHA(t, f.clone, "refs/heads/"+repairBranch); got != older {
		t.Errorf("branch moved to %s under the user's checkout", got)
	}
	if got := runGit(t, f.clone, "rev-parse", "HEAD"); got != older {
		t.Errorf("user's HEAD = %s, want %s", got, older)
	}
	if got := runGit(t, f.clone, "status", "--porcelain"); got != "" {
		t.Errorf("user's index or tree changed:\n%s", got)
	}
	assertNoPath(t, f.m.NamedWorktreePath("fix-pr-9"))
}

func TestPrepareVerifiedBranchRejectsASymbolicBranch(t *testing.T) {
	f := newVerifiedFixture(t)
	runGit(t, f.clone, "fetch", "-q", "origin")
	main := refSHA(t, f.clone, "refs/heads/main")
	runGit(t, f.clone, "symbolic-ref", "refs/heads/"+repairBranch, "refs/heads/main")

	_, err := f.m.PrepareVerifiedBranch(context.Background(), "fix-pr-9", repairBranch, f.head)
	if !errors.Is(err, ErrBranchSymbolic) {
		t.Fatalf("err = %v, want ErrBranchSymbolic", err)
	}
	if got := refSHA(t, f.clone, "refs/heads/main"); got != main {
		t.Errorf("main moved to %s", got)
	}
	if got := runGit(t, f.clone, "symbolic-ref", "refs/heads/"+repairBranch); got != "refs/heads/main" {
		t.Errorf("branch now points at %q", got)
	}
	assertNoPath(t, f.m.NamedWorktreePath("fix-pr-9"))
}

func TestFailedVerificationSurfacesCommitsMadeByAHook(t *testing.T) {
	f := newVerifiedFixture(t)
	// A post-checkout hook commits, so the new checkout is not at the head.
	installGitWrapper(t, `    "$DUMB_FACTORY_TEST_REAL_GIT" -C "$wt_path" commit -q --allow-empty -m hook`)

	_, err := f.m.PrepareVerifiedBranch(context.Background(), "fix-pr-9", repairBranch, f.head)
	var pe *PreservedError
	if !errors.Is(err, ErrCheckoutMismatch) || !errors.Is(err, ErrCommitsPreserved) || !errors.As(err, &pe) {
		t.Fatalf("err = %v, want the mismatch together with the preserved commits", err)
	}
	if got := runGit(t, f.clone, "rev-parse", pe.Ref); got == f.head {
		t.Errorf("preserved ref %s does not hold the hook's commit", pe.Ref)
	}
	if got := runGit(t, f.clone, "rev-list", "--count", f.head+".."+pe.Ref); got != "1" {
		t.Errorf("ref is %s commits ahead of the head, want 1", got)
	}
	assertNoPath(t, f.m.NamedWorktreePath("fix-pr-9"))
}

func TestFailedAddNeverRemovesACheckoutThatAppearedInTheRace(t *testing.T) {
	f := newVerifiedFixture(t)
	runGit(t, f.clone, "fetch", "-q", "origin")
	runGit(t, f.clone, "branch", repairBranch, "main")
	older := refSHA(t, f.clone, "refs/heads/"+repairBranch)
	path := f.m.NamedWorktreePath("fix-pr-9")
	// Someone else's clean checkout of the same branch appears at the very path
	// just before our add, which therefore fails.
	installRawGitWrapper(t, `if [ "$3" = "worktree" ] && [ "$4" = "add" ]; then
    "$DUMB_FACTORY_TEST_REAL_GIT" -C "$2" worktree add -q "`+path+`" `+repairBranch+`
fi`)

	_, err := f.m.PrepareVerifiedBranch(context.Background(), "fix-pr-9", repairBranch, f.head)
	re := retainedOf(t, err)
	if re.Path != path || !strings.Contains(err.Error(), "git worktree add") {
		t.Fatalf("err = %v, want the add failure and the protected path", err)
	}
	protected := func(when string) {
		t.Helper()
		if _, statErr := os.Stat(path); statErr != nil {
			t.Fatalf("%s: competing checkout removed: %v", when, statErr)
		}
		e := worktreeEntryOf(t, f.clone, path)
		if e.locked || e.branch != "refs/heads/"+repairBranch {
			t.Errorf("%s: competing registration changed: %+v", when, e)
		}
		if got := refSHA(t, f.clone, "refs/heads/"+repairBranch); got != older {
			t.Errorf("%s: branch moved to %s", when, got)
		}
	}
	protected("after the failed add")

	// Not even Close, which removes the rest of the runtime directory, touches
	// it, and the name cannot be prepared again.
	if err := f.m.Close(); !errors.Is(err, ErrWorktreeRetained) {
		t.Fatalf("Close = %v, want retention", err)
	}
	protected("after Close")
	if _, err := f.m.PrepareVerifiedBranch(context.Background(), "fix-pr-9", repairBranch, f.head); !errors.Is(err, ErrWorktreeRetained) {
		t.Errorf("retry = %v, want retention", err)
	}
	protected("after the retry")
}

func TestFastForwardIsRefusedWhenAHookSwitchedTheCheckoutToAnotherBranch(t *testing.T) {
	f := newVerifiedFixture(t)
	runGit(t, f.clone, "fetch", "-q", "origin")
	runGit(t, f.clone, "branch", repairBranch, "main")
	runGit(t, f.clone, "branch", "other", "main")
	older := refSHA(t, f.clone, "refs/heads/"+repairBranch)
	// A post-checkout hook leaves the new checkout on another branch that is at
	// the same ancestor, so a merge there would advance the wrong ref.
	installGitWrapper(t, `    "$DUMB_FACTORY_TEST_REAL_GIT" -C "$wt_path" switch -q other`)

	_, err := f.m.PrepareVerifiedBranch(context.Background(), "fix-pr-9", repairBranch, f.head)
	if !errors.Is(err, ErrCheckoutMismatch) {
		t.Fatalf("err = %v, want ErrCheckoutMismatch", err)
	}
	for _, ref := range []string{"refs/heads/other", "refs/heads/" + repairBranch} {
		if got := refSHA(t, f.clone, ref); got != older {
			t.Errorf("%s moved to %s, want %s", ref, got, older)
		}
	}
	// What git created is kept and named, not removed or moved.
	_ = retainedOf(t, err)
	if _, statErr := os.Stat(f.m.NamedWorktreePath("fix-pr-9")); statErr != nil {
		t.Errorf("checkout removed: %v", statErr)
	}
}

func TestFastForwardIsRefusedWhenTheCheckoutIsNotWhatWasCreated(t *testing.T) {
	cases := map[string]string{
		"dirty":           `    echo x > "$wt_path/scratch.txt"`,
		"another commit":  `    "$DUMB_FACTORY_TEST_REAL_GIT" -C "$wt_path" commit -q --allow-empty -m hook`,
		"foreign lock":    `    "$DUMB_FACTORY_TEST_REAL_GIT" -C "$wt_path" worktree unlock . && "$DUMB_FACTORY_TEST_REAL_GIT" -C "$wt_path" worktree lock --reason foreign .`,
		"lock lifted":     `    "$DUMB_FACTORY_TEST_REAL_GIT" -C "$wt_path" worktree unlock .`,
		"detached branch": `    "$DUMB_FACTORY_TEST_REAL_GIT" -C "$wt_path" checkout -q --detach`,
	}
	for name, after := range cases {
		t.Run(name, func(t *testing.T) {
			f := newVerifiedFixture(t)
			runGit(t, f.clone, "fetch", "-q", "origin")
			runGit(t, f.clone, "branch", repairBranch, "main")
			installGitWrapper(t, after)

			_, err := f.m.PrepareVerifiedBranch(context.Background(), "fix-pr-9", repairBranch, f.head)
			// A lock changed right after the add can no longer vouch for the
			// checkout: it is kept as unproven. Anything else is a mismatch.
			var re *RetainedError
			if name == "foreign lock" || name == "lock lifted" {
				if !errors.As(err, &re) || !re.Unproven {
					t.Fatalf("err = %v, want an unproven retention", err)
				}
			} else if !errors.Is(err, ErrCheckoutMismatch) {
				t.Fatalf("err = %v, want ErrCheckoutMismatch", err)
			}
			// Nothing was merged: the branch never reached the verified head.
			if got := refSHA(t, f.clone, "refs/heads/"+repairBranch); got == f.head {
				t.Errorf("branch was fast-forwarded to %s over an unverified checkout", got)
			}
		})
	}
}

// switchedBack prepares a checkout, makes a commit while HEAD is detached and
// puts HEAD back on the branch, so the commit is reachable only from the
// reflog of the worktree's HEAD.
func switchedBack(t *testing.T) (verifiedFixture, *BranchWorktree, string) {
	t.Helper()
	f := newVerifiedFixture(t)
	b := mustPrepare(t, f.m, "fix-pr-9", repairBranch, f.head)
	runGit(t, b.Path(), "checkout", "-q", "--detach")
	lost := commitIn(t, b.Path(), "lost.txt", "lost\n")
	runGit(t, b.Path(), "switch", "-q", repairBranch)
	return f, b, lost
}

func TestUnpublishedDetachedCommitsSurviveSwitchingBack(t *testing.T) {
	holds := func(t *testing.T, f verifiedFixture, ref, lost string) {
		t.Helper()
		if !strings.HasPrefix(ref, preservedRefPrefix) || refSHA(t, f.clone, ref) != lost {
			t.Fatalf("ref %q does not hold %s", ref, lost)
		}
	}
	t.Run("Release", func(t *testing.T) {
		f, b, lost := switchedBack(t)
		ref, err := b.Release()
		if err != nil {
			t.Fatalf("Release: %v", err)
		}
		holds(t, f, ref, lost)
		assertNoPath(t, b.Path())
		if refSHA(t, f.clone, "refs/heads/"+repairBranch) != f.head {
			t.Error("the branch moved")
		}
	})
	t.Run("Close", func(t *testing.T) {
		f, _, lost := switchedBack(t)
		err := f.m.Close()
		var pe *PreservedError
		if !errors.Is(err, ErrCommitsPreserved) || !errors.As(err, &pe) {
			t.Fatalf("Close = %v, want a *PreservedError", err)
		}
		holds(t, f, pe.Ref, lost)
	})
	t.Run("directory gone", func(t *testing.T) {
		f, b, lost := switchedBack(t)
		if err := os.RemoveAll(b.Path()); err != nil {
			t.Fatal(err)
		}
		ref, err := b.Release()
		if err != nil {
			t.Fatalf("Release: %v", err)
		}
		holds(t, f, ref, lost)
		if listsWorktree(t, f.clone, b.Path()) {
			t.Error("stale metadata left")
		}
	})
	t.Run("published commits need no ref", func(t *testing.T) {
		f := newVerifiedFixture(t)
		b := mustPrepare(t, f.m, "fix-pr-9", repairBranch, f.head)
		runGit(t, b.Path(), "checkout", "-q", "--detach")
		commitIn(t, b.Path(), "pub.txt", "pub\n")
		runGit(t, b.Path(), "push", "-q", "origin", "HEAD:refs/heads/"+repairBranch)
		runGit(t, b.Path(), "switch", "-q", repairBranch)
		runGit(t, b.Path(), "merge", "-q", "--ff-only", "origin/"+repairBranch)
		if ref, err := b.Release(); err != nil || ref != "" {
			t.Fatalf("Release = %q, %v", ref, err)
		}
	})
	t.Run("an unreadable reflog keeps the checkout", func(t *testing.T) {
		f, b, _ := switchedBack(t)
		// A reflog this code does not understand is a gap, not an empty log.
		logs := filepath.Join(runGit(t, b.Path(), "rev-parse", "--absolute-git-dir"), "logs", "HEAD")
		if err := os.WriteFile(logs, []byte("not a reflog line\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		_, err := b.Release()
		_ = retainedOf(t, err)
		if _, statErr := os.Stat(b.Path()); statErr != nil {
			t.Errorf("checkout removed: %v", statErr)
		}
		if !listsWorktree(t, f.clone, b.Path()) {
			t.Error("registration removed")
		}
	})
	t.Run("a disabled reflog keeps the checkout", func(t *testing.T) {
		f := newVerifiedFixture(t)
		runGit(t, f.clone, "config", "core.logAllRefUpdates", "false")
		b := mustPrepare(t, f.m, "fix-pr-9", repairBranch, f.head)
		_, err := b.Release()
		_ = retainedOf(t, err)
		if _, statErr := os.Stat(b.Path()); statErr != nil {
			t.Errorf("checkout removed: %v", statErr)
		}
	})
}

func TestCloseKeepsRetainedWorkAndOnlyReleaseRetries(t *testing.T) {
	f := newVerifiedFixture(t)
	b := mustPrepare(t, f.m, "fix-pr-9", repairBranch, f.head)
	writeTestFile(t, b.Path(), "scratch.txt", "x\n")
	if _, err := b.Release(); !errors.Is(err, ErrWorktreeRetained) {
		t.Fatalf("Release = %v, want retention", err)
	}
	// The work was dealt with, but only an explicit Release acts on it.
	if err := os.Remove(filepath.Join(b.Path(), "scratch.txt")); err != nil {
		t.Fatal(err)
	}
	if err := f.m.Close(); !errors.Is(err, ErrWorktreeRetained) {
		t.Fatalf("Close = %v, want retention", err)
	}
	if _, statErr := os.Stat(b.Path()); statErr != nil {
		t.Fatalf("Close removed a retained checkout: %v", statErr)
	}
	if !listsWorktree(t, f.clone, b.Path()) {
		t.Fatal("Close dropped the registration of a retained checkout")
	}
	if _, err := b.Release(); err != nil {
		t.Fatalf("explicit Release: %v", err)
	}
	assertNoPath(t, b.Path())
}

func TestPrepareBranchNeverAdvancesALeasedBranchInADetachedRebase(t *testing.T) {
	cases := map[string]struct{ rel, content string }{
		"rebase":       {"rebase-merge/head-name", "refs/heads/" + repairBranch + "\n"},
		"patch rebase": {"rebase-apply/head-name", "refs/heads/" + repairBranch + "\n"},
		"bisect":       {"BISECT_START", repairBranch + "\n"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			f := newVerifiedFixture(t)
			b := mustPrepare(t, f.m, "fix-pr-9", repairBranch, f.head)
			defer releaseQuietly(b)
			// Origin moves on, so the local branch is an ancestor PrepareBranch
			// would fast-forward; the leased worktree is detached meanwhile.
			pushBranchFile(t, f.remote, repairBranch, "more.txt", "more\n")
			runGit(t, b.Path(), "checkout", "-q", "--detach")
			writeTestFile(t, runGit(t, b.Path(), "rev-parse", "--absolute-git-dir"), c.rel, c.content)

			_, _, err := f.m.PrepareBranch(context.Background(), "second", repairBranch)
			if !errors.Is(err, ErrBranchBusy) || !strings.Contains(err.Error(), b.Path()) {
				t.Fatalf("err = %v, want ErrBranchBusy naming %s", err, b.Path())
			}
			if got := refSHA(t, f.clone, "refs/heads/"+repairBranch); got != f.head {
				t.Errorf("leased branch moved to %s, want %s", got, f.head)
			}
			assertNoPath(t, f.m.NamedWorktreePath("second"))
		})
	}
}

// useCleanupContexts makes the first cleanup budget come from first and the
// later ones from the real function.
func useCleanupContexts(m *WorktreeManager, first func() (context.Context, context.CancelFunc)) {
	calls := 0
	m.cleanupContext = func() (context.Context, context.CancelFunc) {
		calls++
		if calls == 1 {
			return first()
		}
		return hostcmd.CleanupContext()
	}
}

func TestReleaseRestoresItsLockWhenTheRemovalIsCanceled(t *testing.T) {
	// The cleanup budget is canceled while `git worktree remove` runs, after
	// Release lifted the lock.
	// Only the first removal is canceled, so a later Release can finish.
	cancelDuringRemove := func(t *testing.T) string {
		marker := filepath.Join(t.TempDir(), "canceled")
		return `if [ "$3" = "worktree" ] && [ "$4" = "remove" ] && [ ! -e "` + marker + `" ]; then
    touch "` + marker + `"
    kill -INT "$PPID"
    kill -STOP "$$"
fi`
	}
	setup := func(t *testing.T, script string) (verifiedFixture, *BranchWorktree) {
		t.Helper()
		f := newVerifiedFixture(t)
		b := mustPrepare(t, f.m, "fix-pr-9", repairBranch, f.head)
		installRawGitWrapper(t, script)
		signalCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
		t.Cleanup(stop)
		useCleanupContexts(f.m, func() (context.Context, context.CancelFunc) {
			return context.WithTimeout(signalCtx, 20*time.Second)
		})
		return f, b
	}

	t.Run("the lock is back and the next Release finishes", func(t *testing.T) {
		f, b := setup(t, cancelDuringRemove(t))
		_, err := b.Release()
		_ = retainedOf(t, err)
		if !errors.Is(err, context.Canceled) {
			t.Errorf("err = %v, want the cancellation", err)
		}
		if e := worktreeEntryOf(t, f.clone, b.Path()); !e.locked || e.lockReason != b.lockReason {
			t.Errorf("lock = %v %q, want ours restored", e.locked, e.lockReason)
		}
		if _, err := b.Release(); err != nil {
			t.Fatalf("second Release: %v", err)
		}
		assertNoPath(t, b.Path())
	})

	t.Run("a removal that finished before the cancellation is a release", func(t *testing.T) {
		f, b := setup(t, `if [ "$3" = "worktree" ] && [ "$4" = "remove" ]; then
    "$DUMB_FACTORY_TEST_REAL_GIT" "$@"
    kill -INT "$PPID"
    kill -STOP "$$"
fi`)
		if _, err := b.Release(); err != nil {
			t.Fatalf("Release = %v, want the finished removal to count", err)
		}
		assertNoPath(t, b.Path())
		if listsWorktree(t, f.clone, b.Path()) {
			t.Error("registration left")
		}
	})

	t.Run("a lock somebody else set meanwhile is never replaced", func(t *testing.T) {
		f, b := setup(t, `if [ "$3" = "worktree" ] && [ "$4" = "remove" ]; then
    "$DUMB_FACTORY_TEST_REAL_GIT" -C "$2" worktree lock --reason "someone else" "$5"
    echo "fatal: injected" >&2
    exit 1
fi`)
		_, err := b.Release()
		_ = retainedOf(t, err)
		if e := worktreeEntryOf(t, f.clone, b.Path()); !e.locked || e.lockReason != "someone else" {
			t.Errorf("lock = %v %q, want the foreign lock untouched", e.locked, e.lockReason)
		}
	})

	t.Run("a lock that cannot be restored is reported", func(t *testing.T) {
		f, b := setup(t, `if [ "$3" = "worktree" ] && { [ "$4" = "remove" ] || [ "$4" = "lock" ]; }; then
    echo "fatal: injected" >&2
    exit 1
fi`)
		_, err := b.Release()
		_ = retainedOf(t, err)
		if !strings.Contains(err.Error(), "restore the lock") {
			t.Errorf("err = %v, want the failed restore reported", err)
		}
		if e := worktreeEntryOf(t, f.clone, b.Path()); e.locked {
			t.Errorf("lock unexpectedly present: %q", e.lockReason)
		}
	})
}

// replaceCheckout removes the clean checkout of b the way its owner would, and
// registers someone else's clean, unlocked checkout of the same branch at the
// same path.
func replaceCheckout(t *testing.T, f verifiedFixture, b *BranchWorktree) {
	t.Helper()
	runGit(t, f.clone, "worktree", "unlock", b.Path())
	runGit(t, f.clone, "worktree", "remove", b.Path())
	runGit(t, f.clone, "worktree", "add", "-q", b.Path(), repairBranch)
	writeTestFile(t, b.Path(), "theirs.txt", "not ours\n")
	runGit(t, b.Path(), "add", "theirs.txt")
	runGit(t, b.Path(), "commit", "-q", "-m", "theirs")
}

func assertReplacementSurvives(t *testing.T, f verifiedFixture, b *BranchWorktree, when string) {
	t.Helper()
	if got := readTestFile(t, b.Path(), "theirs.txt"); got != "not ours\n" {
		t.Fatalf("%s: replacement changed: %q", when, got)
	}
	e := worktreeEntryOf(t, f.clone, b.Path())
	if e.locked {
		t.Errorf("%s: replacement was locked: %q", when, e.lockReason)
	}
	if e.branch != "refs/heads/"+repairBranch {
		t.Errorf("%s: replacement registration changed: %+v", when, e)
	}
}

func TestAnUnlockedReplacementCheckoutSurvivesReleaseAndClose(t *testing.T) {
	t.Run("Close", func(t *testing.T) {
		f := newVerifiedFixture(t)
		b := mustPrepare(t, f.m, "fix-pr-9", repairBranch, f.head)
		replaceCheckout(t, f, b)
		err := f.m.Close()
		if re := retainedOf(t, err); !re.Unproven {
			t.Errorf("replacement is not reported as unproven: %v", err)
		}
		assertReplacementSurvives(t, f, b, "after Close")
	})
	t.Run("Release", func(t *testing.T) {
		f := newVerifiedFixture(t)
		b := mustPrepare(t, f.m, "fix-pr-9", repairBranch, f.head)
		replaceCheckout(t, f, b)
		_, err := b.Release()
		if re := retainedOf(t, err); !re.Unproven || strings.Contains(err.Error(), "call Release again") {
			t.Errorf("err = %v, want an unproven retention without advice to retry or remove", err)
		}
		assertReplacementSurvives(t, f, b, "after Release")
		// The lease keeps protecting it from the unverified lifecycle.
		if err := f.m.CleanupNamed("fix-pr-9"); !errors.Is(err, ErrWorktreeRetained) {
			t.Errorf("CleanupNamed = %v, want retention", err)
		}
		assertReplacementSurvives(t, f, b, "after CleanupNamed")
	})
	t.Run("a lock lifted by somebody else leaves it unproven", func(t *testing.T) {
		f := newVerifiedFixture(t)
		b := mustPrepare(t, f.m, "fix-pr-9", repairBranch, f.head)
		// Without our lock the marker alone is not a proof for a cleanup
		// that did not start with our own unlock.
		runGit(t, f.clone, "worktree", "unlock", b.Path())
		_, err := b.Release()
		if re := retainedOf(t, err); !re.Unproven {
			t.Errorf("retention is not marked unproven: %v", err)
		}
		if _, statErr := os.Stat(b.Path()); statErr != nil {
			t.Errorf("checkout removed: %v", statErr)
		}
	})
}

func TestReconcileNeverLocksAReplacementRegistration(t *testing.T) {
	f := newVerifiedFixture(t)
	b := mustPrepare(t, f.m, "fix-pr-9", repairBranch, f.head)
	// The removal reports a failure, but by then our checkout is gone and
	// somebody else's registration sits at the path.
	installRawGitWrapper(t, `if [ "$3" = "worktree" ] && [ "$4" = "remove" ]; then
    "$DUMB_FACTORY_TEST_REAL_GIT" "$@"
    "$DUMB_FACTORY_TEST_REAL_GIT" -C "$2" worktree add -q "$5" `+repairBranch+`
    echo "theirs" > "$5/theirs.txt"
    echo "fatal: injected" >&2
    exit 1
fi`)
	_, err := b.Release()
	_ = retainedOf(t, err)
	if re := retainedOf(t, err); !re.Unproven || !strings.Contains(err.Error(), "not touching it") {
		t.Errorf("err = %v, want an unproven retention", err)
	}
	if e := worktreeEntryOf(t, f.clone, b.Path()); e.locked {
		t.Errorf("replacement locked with %q", e.lockReason)
	}
	if got := readTestFile(t, b.Path(), "theirs.txt"); got != "theirs\n" {
		t.Errorf("replacement changed: %q", got)
	}
}

func TestPrepareBranchIgnoresStaleUnrelatedWorktrees(t *testing.T) {
	f := newVerifiedFixture(t)
	// An unrelated attached worktree whose directory is stale: its path now
	// holds a plain file. Legacy PrepareBranch never looked inside it.
	stale := f.m.NamedWorktreePath("unrelated")
	runGit(t, f.clone, "worktree", "add", "-q", "-b", "unrelated", stale, "main")
	if err := os.Rename(stale, filepath.Join(t.TempDir(), "moved")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stale, []byte("a file where the worktree was\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, head, err := f.m.PrepareBranch(context.Background(), "second", repairBranch)
	if err != nil || head != f.head {
		t.Fatalf("PrepareBranch = %q, %v, want the stale unrelated worktree to be ignored", head, err)
	}
}

func TestPrepareBranchFindsMarkersInAnyRegisteredWorktree(t *testing.T) {
	// The state comes from git's metadata, so it is found whatever HEAD or the
	// directory of the worktree looks like.
	cases := map[string]func(t *testing.T, f verifiedFixture){
		"attached HEAD (a bisect that outlived its checkout)": func(t *testing.T, f verifiedFixture) {
			other := f.m.NamedWorktreePath("bisecting")
			runGit(t, f.clone, "worktree", "add", "-q", "-b", "scratch", other, "main")
			writeTestFile(t, runGit(t, other, "rev-parse", "--absolute-git-dir"), "BISECT_START", repairBranch+"\n")
		},
		"directory gone": func(t *testing.T, f verifiedFixture) {
			other := f.m.NamedWorktreePath("rebasing")
			runGit(t, f.clone, "worktree", "add", "-q", "--detach", other, "main")
			writeTestFile(t, runGit(t, other, "rev-parse", "--absolute-git-dir"), "rebase-merge/head-name", "refs/heads/"+repairBranch+"\n")
			if err := os.RemoveAll(other); err != nil {
				t.Fatal(err)
			}
		},
		"main worktree": func(t *testing.T, f verifiedFixture) {
			runGit(t, f.clone, "checkout", "-q", "--detach")
			writeTestFile(t, filepath.Join(f.clone, ".git"), "rebase-apply/head-name", "refs/heads/"+repairBranch+"\n")
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			f := newVerifiedFixture(t)
			runGit(t, f.clone, "fetch", "-q", "origin")
			runGit(t, f.clone, "branch", repairBranch, "main")
			older := refSHA(t, f.clone, "refs/heads/"+repairBranch)
			setup(t, f)
			_, _, err := f.m.PrepareBranch(context.Background(), "second", repairBranch)
			if !errors.Is(err, ErrBranchBusy) {
				t.Fatalf("err = %v, want ErrBranchBusy", err)
			}
			if got := refSHA(t, f.clone, "refs/heads/"+repairBranch); got != older {
				t.Errorf("branch moved to %s", got)
			}
		})
	}
}

func TestLinkedGitDirsResolveARelativeGitdirAgainstItsOwnDirectory(t *testing.T) {
	common := filepath.Join(t.TempDir(), "repo", ".git")
	dir := filepath.Join(common, "worktrees", "wt")
	// Git can record the path of the worktree relative to the directory that
	// holds the gitdir file.
	writeTestFile(t, dir, "gitdir", filepath.FromSlash("../../../../wt/.git")+"\n")
	absWorktree := filepath.Join(t.TempDir(), "abs")
	writeTestFile(t, filepath.Join(common, "worktrees", "abs"), "gitdir", filepath.Join(absWorktree, ".git")+"\n")
	got, err := readLinkedGitDirs(common)
	if err != nil {
		t.Fatal(err)
	}
	byDir := map[string]string{}
	for _, l := range got {
		byDir[l.dir] = l.worktree
	}
	if w := byDir[dir]; w != filepath.Join(filepath.Dir(filepath.Dir(common)), "wt") {
		t.Errorf("relative gitdir resolved to %q", w)
	}
	if w := byDir[filepath.Join(common, "worktrees", "abs")]; w != absWorktree {
		t.Errorf("absolute gitdir resolved to %q", w)
	}
}

func TestVerifiedWorktreeWithRelativeGitdirFiles(t *testing.T) {
	f := newVerifiedFixture(t)
	runGit(t, f.clone, "config", "worktree.useRelativePaths", "true")
	b, err := f.m.PrepareVerifiedBranch(context.Background(), "fix-pr-9", repairBranch, f.head)
	if err != nil {
		t.Skipf("this git cannot record relative worktree paths: %v", err)
	}
	dirs, err := readLinkedGitDirs(filepath.Join(f.clone, ".git"))
	if err != nil || len(dirs) != 1 || !samePath(dirs[0].worktree, b.Path()) {
		t.Fatalf("linked dirs = %v, %v, want the worktree at %s", dirs, err, b.Path())
	}
	if _, err := b.Release(); err != nil {
		t.Fatalf("Release: %v", err)
	}
	assertNoPath(t, b.Path())
}

func TestReconcileMarksWhatItCannotProveAsUnproven(t *testing.T) {
	// The removal reports a failure after it did remove our checkout. What is
	// left at the path afterwards is never touched, and the retention carries
	// no advice to retry or to remove it.
	flag := func(t *testing.T) string { return filepath.Join(t.TempDir(), "removed") }
	cases := map[string]struct {
		script       func(flag string) string
		wantLock     string // lock of what is registered at the path afterwards
		wantRegister bool
	}{
		"locked replacement": {
			script: func(string) string {
				return `"$DUMB_FACTORY_TEST_REAL_GIT" "$@"
    "$DUMB_FACTORY_TEST_REAL_GIT" -C "$2" worktree add -q --lock --reason "someone else" "$5" ` + repairBranch
			},
			wantLock: "someone else", wantRegister: true,
		},
		"unlocked replacement": {
			script: func(string) string {
				return `"$DUMB_FACTORY_TEST_REAL_GIT" "$@"
    "$DUMB_FACTORY_TEST_REAL_GIT" -C "$2" worktree add -q "$5" ` + repairBranch
			},
			wantRegister: true,
		},
		"registrations cannot be read": {
			script: func(flag string) string {
				return `"$DUMB_FACTORY_TEST_REAL_GIT" "$@"
    touch "` + flag + `"`
			},
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			f := newVerifiedFixture(t)
			b := mustPrepare(t, f.m, "fix-pr-9", repairBranch, f.head)
			marker := flag(t)
			installRawGitWrapper(t, `if [ "$3" = "worktree" ] && [ "$4" = "list" ] && [ -e "`+marker+`" ]; then
    echo "fatal: injected" >&2
    exit 2
fi
if [ "$3" = "worktree" ] && [ "$4" = "remove" ]; then
    `+c.script(marker)+`
    echo "fatal: injected" >&2
    exit 1
fi`)
			_, err := b.Release()
			re := retainedOf(t, err)
			if !re.Unproven {
				t.Errorf("retention is not marked unproven: %v", err)
			}
			advice := *re
			advice.Cause = nil // the failed command may be named there
			for _, unsafe := range []string{"call Release again", "git worktree unlock", "git worktree remove", "local ref"} {
				if strings.Contains(advice.Error(), unsafe) {
					t.Errorf("error advises %q: %v", unsafe, advice.Error())
				}
			}
			if c.wantRegister {
				e := worktreeEntryOf(t, f.clone, b.Path())
				if e.locked != (c.wantLock != "") || e.lockReason != c.wantLock {
					t.Errorf("registration at the path changed: locked=%v %q, want %q", e.locked, e.lockReason, c.wantLock)
				}
			}
			// Close keeps it untouched.
			if err := f.m.Close(); !errors.Is(err, ErrWorktreeRetained) {
				t.Errorf("Close = %v, want retention", err)
			}
			if c.wantRegister {
				if _, statErr := os.Stat(b.Path()); statErr != nil {
					t.Errorf("Close removed what is at the path: %v", statErr)
				}
			}
		})
	}
}

func TestAFailedMarkerWriteKeepsTheOriginalLock(t *testing.T) {
	f := newVerifiedFixture(t)
	// A directory sits where the owner marker is to be written.
	installGitWrapper(t, `    mkdir "$("$DUMB_FACTORY_TEST_REAL_GIT" -C "$wt_path" rev-parse --absolute-git-dir)/`+ownerMarker+`"`)

	_, err := f.m.PrepareVerifiedBranch(context.Background(), "fix-pr-9", repairBranch, f.head)
	re := retainedOf(t, err)
	if !re.Unproven || !strings.Contains(err.Error(), "owner") {
		t.Errorf("err = %v, want the marker failure kept as unproven", err)
	}
	// Without a verified marker the lock is the only proof left: it stays.
	path := f.m.NamedWorktreePath("fix-pr-9")
	if e := worktreeEntryOf(t, f.clone, path); !e.locked || !strings.HasPrefix(e.lockReason, lockReasonPrefix) {
		t.Errorf("lock = %v %q, want the original lock kept", e.locked, e.lockReason)
	}
	if _, statErr := os.Stat(re.Path); statErr != nil {
		t.Errorf("checkout removed: %v", statErr)
	}
	if err := f.m.Close(); !errors.Is(err, ErrWorktreeRetained) {
		t.Errorf("Close = %v, want retention", err)
	}
	if e := worktreeEntryOf(t, f.clone, path); !e.locked {
		t.Error("Close lifted the lock")
	}
}

func TestAReplacementThatAppearsAfterTheUnlockIsNotRemoved(t *testing.T) {
	f := newVerifiedFixture(t)
	b := mustPrepare(t, f.m, "fix-pr-9", repairBranch, f.head)
	// Right after our unlock, the registration is replaced by someone else's
	// clean checkout, which git itself would remove without complaint.
	installRawGitWrapper(t, `if [ "$3" = "worktree" ] && [ "$4" = "unlock" ]; then
    "$DUMB_FACTORY_TEST_REAL_GIT" "$@" || exit $?
    "$DUMB_FACTORY_TEST_REAL_GIT" -C "$2" worktree remove "$5"
    "$DUMB_FACTORY_TEST_REAL_GIT" -C "$2" worktree add -q "$5" `+repairBranch+`
    exit 0
fi`)
	_, err := b.Release()
	if re := retainedOf(t, err); !re.Unproven {
		t.Errorf("retention is not marked unproven: %v", err)
	}
	if _, statErr := os.Stat(b.Path()); statErr != nil {
		t.Fatalf("replacement removed: %v", statErr)
	}
	if e := worktreeEntryOf(t, f.clone, b.Path()); e.locked {
		t.Errorf("replacement was locked with %q", e.lockReason)
	}
}

// gitMayFail runs git in dir and returns its error instead of failing the test.
func gitMayFail(t *testing.T, dir string, args ...string) error {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = testGitEnv()
	return cmd.Run()
}

func TestABranchReservedByRebaseUpdateRefsIsBusy(t *testing.T) {
	f := newVerifiedFixture(t)
	runGit(t, f.clone, "fetch", "-q", "origin")
	runGit(t, f.clone, "branch", repairBranch, "refs/remotes/origin/"+repairBranch)
	// A stacked topic: repairBranch is the first commit of the range that
	// `rebase --update-refs` rebases, and it conflicts with a new main.
	stack := f.m.NamedWorktreePath("stack")
	runGit(t, f.clone, "worktree", "add", "-q", "-b", "topic", stack, repairBranch)
	commitIn(t, stack, "t2.txt", "t2\n")
	commitIn(t, f.clone, tasksFile, "conflicting\n")
	if err := gitMayFail(t, stack, "rebase", "--update-refs", "main"); err == nil {
		t.Fatal("the rebase did not stop on a conflict")
	}
	refs := filepath.Join(runGit(t, stack, "rev-parse", "--absolute-git-dir"), "rebase-merge", "update-refs")
	if _, err := os.Stat(refs); err != nil {
		t.Skipf("this git does not record rebase --update-refs: %v", err)
	}
	// Origin moves on, so a fast-forward of the reserved branch is possible.
	head := pushBranchFile(t, f.remote, repairBranch, "more.txt", "more\n")
	before := refSHA(t, f.clone, "refs/heads/"+repairBranch)

	_, _, err := f.m.PrepareBranch(context.Background(), "second", repairBranch)
	if !errors.Is(err, ErrBranchBusy) || !strings.Contains(err.Error(), stack) {
		t.Fatalf("PrepareBranch = %v, want ErrBranchBusy naming %s", err, stack)
	}
	_, err = f.m.PrepareVerifiedBranch(context.Background(), "verified", repairBranch, head)
	if !errors.Is(err, ErrBranchBusy) {
		t.Fatalf("PrepareVerifiedBranch = %v, want ErrBranchBusy", err)
	}
	if got := refSHA(t, f.clone, "refs/heads/"+repairBranch); got != before {
		t.Errorf("reserved branch moved to %s", got)
	}
}

func TestACommitOnlyAnOldReflogIdReachesIsPreserved(t *testing.T) {
	f, b, lost := switchedBack(t)
	// Deleting an entry without --rewrite leaves its commit only as the old id
	// of the next entry.
	runGit(t, b.Path(), "reflog", "delete", "HEAD@{1}")
	if strings.Contains(runGit(t, b.Path(), "reflog", "show", "--format=%H", "HEAD"), lost) {
		t.Skip("git kept the commit as a new id of an entry")
	}
	ref, err := b.Release()
	if err != nil {
		t.Fatalf("Release: %v", err)
	}
	if !strings.HasPrefix(ref, preservedRefPrefix) || refSHA(t, f.clone, ref) != lost {
		t.Fatalf("ref %q does not hold %s", ref, lost)
	}
}

func TestReflogCommitsReadsBothIdsOfEveryEntry(t *testing.T) {
	zero := strings.Repeat("0", 40)
	id := func(c string) string { return strings.Repeat(c, 40) }
	dir := t.TempDir()
	writeTestFile(t, dir, "logs/HEAD",
		zero+" "+id("a")+" T <t@e> 1 +0000\tcheckout: x\n"+
			id("a")+" "+id("b")+" T <t@e> 2 +0000\tcommit: y\n")
	got, err := reflogCommits(dir)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{id("b"), id("a"), id("a")}; strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("commits = %v, want %v", got, want)
	}
	for name, content := range map[string]string{"garbage": "nonsense\n", "only zeros": zero + " " + zero + " T\tx\n", "empty": ""} {
		d := t.TempDir()
		writeTestFile(t, d, "logs/HEAD", content)
		if _, err := reflogCommits(d); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	if _, err := reflogCommits(t.TempDir()); err == nil {
		t.Error("a missing reflog is not an error")
	}
}

func TestReleaseOfAVanishedWorktreeDoesNotPruneUnrelatedRegistrations(t *testing.T) {
	f := newVerifiedFixture(t)
	b := mustPrepare(t, f.m, "fix-pr-9", repairBranch, f.head)
	// An unrelated, unlocked worktree that vanished with a detached commit
	// that only its registration and reflog still hold.
	other := f.m.NamedWorktreePath("unrelated")
	runGit(t, f.clone, "worktree", "add", "-q", "--detach", other, "main")
	otherCommit := commitIn(t, other, "u.txt", "u\n")
	otherDir := runGit(t, other, "rev-parse", "--absolute-git-dir")
	if err := os.RemoveAll(other); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(b.Path()); err != nil {
		t.Fatal(err)
	}

	if _, err := b.Release(); err != nil {
		t.Fatalf("Release: %v", err)
	}
	if listsWorktree(t, f.clone, b.Path()) {
		t.Error("our registration was not removed")
	}
	if !listsWorktree(t, f.clone, other) {
		t.Error("the unrelated registration was pruned")
	}
	if _, err := os.Stat(filepath.Join(otherDir, "logs", "HEAD")); err != nil {
		t.Errorf("the unrelated reflog is gone: %v", err)
	}
	if got := runGit(t, f.clone, "cat-file", "-t", otherCommit); got != "commit" {
		t.Errorf("unrelated commit: %q", got)
	}
}

func TestCloseWithoutPruneKeepsUnrelatedMissingRegistration(t *testing.T) {
	f := newVerifiedFixture(t)
	b := mustPrepare(t, f.m, "fix-pr-9", repairBranch, f.head)
	other := filepath.Join(t.TempDir(), "unrelated")
	runGit(t, f.clone, "worktree", "add", "-q", "--detach", other, "main")
	otherCommit := commitIn(t, other, "unpublished.txt", "unpublished\n")
	otherDir := runGit(t, other, "rev-parse", "--absolute-git-dir")
	if err := os.RemoveAll(other); err != nil {
		t.Fatal(err)
	}

	if err := f.m.CloseWithoutPrune(); err != nil {
		t.Fatal(err)
	}
	assertNoPath(t, f.m.RuntimeRoot())
	if listsWorktree(t, f.clone, b.Path()) {
		t.Error("managed worktree is still registered")
	}
	if entry := worktreeEntryOf(t, f.clone, other); entry.head != otherCommit || !entry.detached || entry.locked {
		t.Errorf("unrelated registration changed: %+v", entry)
	}
	if _, err := os.Stat(filepath.Join(otherDir, "logs", "HEAD")); err != nil {
		t.Errorf("unrelated reflog is gone: %v", err)
	}
}

func TestCloseDoesNotPruneWhileACheckoutIsKept(t *testing.T) {
	f := newVerifiedFixture(t)
	b := mustPrepare(t, f.m, "fix-pr-9", repairBranch, f.head)
	// Someone else's registration sits at the path, and its directory is gone.
	replaceCheckout(t, f, b)
	if err := os.RemoveAll(b.Path()); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Release(); !errors.Is(err, ErrWorktreeRetained) {
		t.Fatalf("Release = %v, want retention", err)
	}
	if err := f.m.Close(); !errors.Is(err, ErrWorktreeRetained) {
		t.Fatalf("Close = %v, want retention", err)
	}
	if !listsWorktree(t, f.clone, b.Path()) {
		t.Error("Close pruned the registration of a kept checkout")
	}
}

func TestTheOwnerMarkerIsNotWrittenToAReplacementAfterTheAdd(t *testing.T) {
	f := newVerifiedFixture(t)
	r := `"$DUMB_FACTORY_TEST_REAL_GIT" -C "` + f.clone + `"`
	// After the add succeeded, somebody else's locked registration replaces it.
	installGitWrapper(t, `    `+r+` worktree unlock "$wt_path"
    `+r+` worktree remove "$wt_path"
    `+r+` worktree add -q --lock --reason theirs "$wt_path" `+repairBranch)

	_, err := f.m.PrepareVerifiedBranch(context.Background(), "fix-pr-9", repairBranch, f.head)
	if re := retainedOf(t, err); !re.Unproven {
		t.Errorf("retention is not marked unproven: %v", err)
	}
	path := f.m.NamedWorktreePath("fix-pr-9")
	if e := worktreeEntryOf(t, f.clone, path); !e.locked || e.lockReason != "theirs" {
		t.Errorf("replacement changed: locked=%v %q", e.locked, e.lockReason)
	}
	marker := filepath.Join(runGit(t, path, "rev-parse", "--absolute-git-dir"), ownerMarker)
	if _, statErr := os.Stat(marker); !errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("the replacement received our marker: %v", statErr)
	}
	if err := f.m.Close(); !errors.Is(err, ErrWorktreeRetained) {
		t.Errorf("Close = %v, want retention", err)
	}
	if _, statErr := os.Stat(path); statErr != nil {
		t.Errorf("the replacement was removed: %v", statErr)
	}
}

func TestTheLockIsReadAgainRightBeforeTheUnlock(t *testing.T) {
	// ls-files is the last of the slow checks before the unlock; the change
	// happens right after it, with the first read of the registration stale.
	setup := func(t *testing.T, mutate func(r, path string) string) (verifiedFixture, *BranchWorktree) {
		f := newVerifiedFixture(t)
		b := mustPrepare(t, f.m, "fix-pr-9", repairBranch, f.head)
		r := `"$DUMB_FACTORY_TEST_REAL_GIT" -C "` + f.clone + `"`
		installRawGitWrapper(t, `if [ "$3" = "ls-files" ]; then
    "$DUMB_FACTORY_TEST_REAL_GIT" "$@"
    rc=$?
    `+mutate(r, b.Path())+`
    exit $rc
fi`)
		return f, b
	}

	t.Run("an operator relocks it with another reason", func(t *testing.T) {
		f, b := setup(t, func(r, path string) string {
			return r + ` worktree unlock "` + path + `"; ` + r + ` worktree lock --reason operator "` + path + `"`
		})
		_, err := b.Release()
		if re := retainedOf(t, err); !re.Unproven {
			t.Errorf("retention is not marked unproven: %v", err)
		}
		if e := worktreeEntryOf(t, f.clone, b.Path()); !e.locked || e.lockReason != "operator" {
			t.Errorf("lock = %v %q, want the operator's lock untouched", e.locked, e.lockReason)
		}
		if _, statErr := os.Stat(b.Path()); statErr != nil {
			t.Errorf("checkout removed: %v", statErr)
		}
	})

	t.Run("another registration is substituted", func(t *testing.T) {
		f, b := setup(t, func(r, path string) string {
			return r + ` worktree unlock "` + path + `"; ` + r + ` worktree remove "` + path + `"; ` +
				r + ` worktree add -q --lock --reason theirs "` + path + `" ` + repairBranch
		})
		_, err := b.Release()
		if re := retainedOf(t, err); !re.Unproven {
			t.Errorf("retention is not marked unproven: %v", err)
		}
		if e := worktreeEntryOf(t, f.clone, b.Path()); !e.locked || e.lockReason != "theirs" {
			t.Errorf("lock = %v %q, want the replacement's lock untouched", e.locked, e.lockReason)
		}
		if _, statErr := os.Stat(b.Path()); statErr != nil {
			t.Errorf("replacement removed: %v", statErr)
		}
	})

	t.Run("the registration vanished", func(t *testing.T) {
		f, b := setup(t, func(r, path string) string {
			return r + ` worktree unlock "` + path + `"; ` + r + ` worktree remove "` + path + `"`
		})
		if _, err := b.Release(); err != nil {
			t.Fatalf("Release = %v, want the finished removal to count", err)
		}
		if listsWorktree(t, f.clone, b.Path()) {
			t.Error("registration left")
		}
	})
}

func TestAProcessLeftRunningByAGitCommandKeepsTheCheckout(t *testing.T) {
	if testing.Short() {
		t.Skip("waits for the output pipe delay of the host command runner")
	}
	f := newVerifiedFixture(t)
	// The add succeeds and git exits, but a background process (a hook, say)
	// still holds its output pipe, so the runner reports exec.ErrWaitDelay.
	installGitWrapper(t, `    sleep 8 &`)

	_, err := f.m.PrepareVerifiedBranch(context.Background(), "fix-pr-9", repairBranch, f.head)
	if !errors.Is(err, exec.ErrWaitDelay) {
		t.Fatalf("err = %v, want exec.ErrWaitDelay", err)
	}
	if re := retainedOf(t, err); re.Unproven {
		t.Errorf("our own checkout is reported as unproven: %v", err)
	}
	path := f.m.NamedWorktreePath("fix-pr-9")
	if err := f.m.Close(); !errors.Is(err, ErrWorktreeRetained) {
		t.Fatalf("Close = %v, want retention", err)
	}
	if _, statErr := os.Stat(path); statErr != nil {
		t.Errorf("checkout removed: %v", statErr)
	}
	if e := worktreeEntryOf(t, f.clone, path); !e.locked {
		t.Error("Close lifted the lock")
	}
}

func TestAMarkerIsNeverOverwrittenOrTrustedWithoutOurLock(t *testing.T) {
	t.Run("an existing marker is not overwritten", func(t *testing.T) {
		f := newVerifiedFixture(t)
		installGitWrapper(t, `    echo "somebody else" > "$("$DUMB_FACTORY_TEST_REAL_GIT" -C "$wt_path" rev-parse --absolute-git-dir)/`+ownerMarker+`"`)
		_, err := f.m.PrepareVerifiedBranch(context.Background(), "fix-pr-9", repairBranch, f.head)
		if re := retainedOf(t, err); !re.Unproven {
			t.Errorf("retention is not marked unproven: %v", err)
		}
		path := f.m.NamedWorktreePath("fix-pr-9")
		marker := filepath.Join(runGit(t, path, "rev-parse", "--absolute-git-dir"), ownerMarker)
		if data, err := os.ReadFile(marker); err != nil || strings.TrimSpace(string(data)) != "somebody else" {
			t.Errorf("marker = %q, %v, want it left alone", data, err)
		}
	})
	t.Run("a forged marker authorizes nothing", func(t *testing.T) {
		f := newVerifiedFixture(t)
		b := mustPrepare(t, f.m, "fix-pr-9", repairBranch, f.head)
		replaceCheckout(t, f, b)
		// The replacement's private directory holds a marker with our token.
		dir := runGit(t, b.Path(), "rev-parse", "--absolute-git-dir")
		writeTestFile(t, dir, ownerMarker, b.token+"\n")
		_, err := b.Release()
		if re := retainedOf(t, err); !re.Unproven {
			t.Errorf("retention is not marked unproven: %v", err)
		}
		assertReplacementSurvives(t, f, b, "after Release")
		if err := f.m.Close(); !errors.Is(err, ErrWorktreeRetained) {
			t.Errorf("Close = %v, want retention", err)
		}
		assertReplacementSurvives(t, f, b, "after Close")
	})
}

func TestAFailedAddOrMergeWithASurvivingCheckoutIsRetained(t *testing.T) {
	survives := func(t *testing.T, f verifiedFixture) {
		t.Helper()
		path := f.m.NamedWorktreePath("fix-pr-9")
		if err := f.m.Close(); !errors.Is(err, ErrWorktreeRetained) {
			t.Fatalf("Close = %v, want retention", err)
		}
		if _, statErr := os.Stat(path); statErr != nil {
			t.Errorf("checkout removed: %v", statErr)
		}
		if e := worktreeEntryOf(t, f.clone, path); !e.locked {
			t.Error("Close lifted the lock")
		}
	}
	t.Run("a plain non-zero exit of the merge", func(t *testing.T) {
		f := newVerifiedFixture(t)
		runGit(t, f.clone, "fetch", "-q", "origin")
		runGit(t, f.clone, "branch", repairBranch, "main")
		installRawGitWrapper(t, `if [ "$3" = "merge" ]; then echo "fatal: injected" >&2; exit 1; fi`)
		_, err := f.m.PrepareVerifiedBranch(context.Background(), "fix-pr-9", repairBranch, f.head)
		if re := retainedOf(t, err); re.Unproven || !strings.Contains(re.Reason, "hook") {
			t.Errorf("retention = %+v, want an owned checkout kept because a hook may run", re)
		}
		survives(t, f)
	})
	t.Run("a non-zero exit that hides a background hook", func(t *testing.T) {
		if testing.Short() {
			t.Skip("waits for the output pipe delay of the host command runner")
		}
		f := newVerifiedFixture(t)
		// The runner reports the exit status, not exec.ErrWaitDelay.
		installGitWrapper(t, `    sleep 8 &
    echo "fatal: injected" >&2
    exit 1`)
		_, err := f.m.PrepareVerifiedBranch(context.Background(), "fix-pr-9", repairBranch, f.head)
		if errors.Is(err, exec.ErrWaitDelay) {
			t.Fatalf("err = %v, want the masked form", err)
		}
		_ = retainedOf(t, err)
		survives(t, f)
	})
}

func TestADirectoryReplacedAfterAPlainMoveIsNeverTouched(t *testing.T) {
	replacement := func(t *testing.T, f verifiedFixture, path, tip string) {
		t.Helper()
		runGit(t, filepath.Dir(path), "clone", "-q", f.remote, path)
		runGit(t, path, "checkout", "-q", "-b", repairBranch, tip)
	}
	intact := func(t *testing.T, path, tip string) {
		t.Helper()
		if got := runGit(t, path, "rev-parse", "HEAD"); got != tip {
			t.Errorf("replacement HEAD = %s, want %s", got, tip)
		}
		if got := runGit(t, path, "status", "--porcelain"); got != "" {
			t.Errorf("replacement changed:\n%s", got)
		}
		if _, err := os.Stat(filepath.Join(path, ".git", "HEAD")); err != nil {
			t.Errorf("replacement repository gone: %v", err)
		}
	}

	t.Run("Release", func(t *testing.T) {
		f := newVerifiedFixture(t)
		b := mustPrepare(t, f.m, "fix-pr-9", repairBranch, f.head)
		if err := os.Rename(b.Path(), filepath.Join(t.TempDir(), "moved")); err != nil {
			t.Fatal(err)
		}
		replacement(t, f, b.Path(), f.head)

		_, err := b.Release()
		if re := retainedOf(t, err); !re.Unproven {
			t.Errorf("retention is not marked unproven: %v", err)
		}
		intact(t, b.Path(), f.head)
		if e := worktreeEntryOf(t, f.clone, b.Path()); !e.locked || e.lockReason != b.lockReason {
			t.Errorf("our registration changed: locked=%v %q", e.locked, e.lockReason)
		}
		if err := f.m.Close(); !errors.Is(err, ErrWorktreeRetained) {
			t.Errorf("Close = %v, want retention", err)
		}
		intact(t, b.Path(), f.head)
	})

	// The new checkout is moved away and a clone with the same branch at the
	// same commit takes its place, either before the owner marker is written or
	// just after it, and in both cases before the merge.
	swap := func(t *testing.T, f verifiedFixture, older string) string {
		moved := filepath.Join(t.TempDir(), "moved")
		realGit := `"$DUMB_FACTORY_TEST_REAL_GIT"`
		return `mv "$wt_path" "` + moved + `"
    ` + realGit + ` clone -q "` + f.remote + `" "$wt_path"
    ` + realGit + ` -C "$wt_path" checkout -q -b ` + repairBranch + ` ` + older
	}
	prepare := func(t *testing.T) (verifiedFixture, string) {
		f := newVerifiedFixture(t)
		runGit(t, f.clone, "fetch", "-q", "origin")
		runGit(t, f.clone, "branch", repairBranch, "main")
		return f, refSHA(t, f.clone, "refs/heads/"+repairBranch)
	}
	check := func(t *testing.T, f verifiedFixture, older string) {
		t.Helper()
		_, err := f.m.PrepareVerifiedBranch(context.Background(), "fix-pr-9", repairBranch, f.head)
		if re := retainedOf(t, err); !re.Unproven {
			t.Errorf("retention is not marked unproven: %v", err)
		}
		intact(t, f.m.NamedWorktreePath("fix-pr-9"), older)
		if got := refSHA(t, f.clone, "refs/heads/"+repairBranch); got != older {
			t.Errorf("branch moved to %s", got)
		}
	}

	t.Run("before the owner marker", func(t *testing.T) {
		f, older := prepare(t)
		installGitWrapper(t, "    "+swap(t, f, older))
		check(t, f, older)
	})

	t.Run("between the marker and the fast-forward", func(t *testing.T) {
		f, older := prepare(t)
		path := f.m.NamedWorktreePath("fix-pr-9")
		flag := filepath.Join(t.TempDir(), "swapped")
		realGit := `"$DUMB_FACTORY_TEST_REAL_GIT"`
		// The first look at the checkout's git directory is the marker's; the
		// swap follows it, so the next one is the pre-merge verification.
		installRawGitWrapper(t, `if [ "$3" = "rev-parse" ] && [ "$4" = "--absolute-git-dir" ] && [ "$2" = "`+path+`" ] && [ ! -e "`+flag+`" ]; then
    touch "`+flag+`"
    out=$(`+realGit+` "$@")
    rc=$?
    wt_path="$2"
    `+strings.ReplaceAll(swap(t, f, older), "$wt_path", "$2")+`
    echo "$out"
    exit $rc
fi`)
		check(t, f, older)
	})
}

func TestAFailedListIsRetainedAsUnproven(t *testing.T) {
	f := newVerifiedFixture(t)
	b := mustPrepare(t, f.m, "fix-pr-9", repairBranch, f.head)
	installRawGitWrapper(t, `if [ "$3" = "worktree" ] && [ "$4" = "list" ]; then echo "fatal: injected" >&2; exit 2; fi`)
	_, err := b.Release()
	re := retainedOf(t, err)
	if !re.Unproven {
		t.Errorf("retention is not marked unproven: %v", err)
	}
	advice := *re
	advice.Cause = nil
	if strings.Contains(advice.Error(), "call Release again") || strings.Contains(advice.Error(), "local ref") {
		t.Errorf("error advises a step: %v", advice.Error())
	}
	if _, statErr := os.Stat(b.Path()); statErr != nil {
		t.Errorf("checkout removed: %v", statErr)
	}
}

func TestAProtectedPathIsCheckedEvenWhenItsDirectoryIsMissing(t *testing.T) {
	f := newVerifiedFixture(t)
	pushBranchFile(t, f.remote, "feat/issue-8-y", "y.txt", "y\n")
	b := mustPrepare(t, f.m, "fix-pr-9", repairBranch, f.head)
	writeTestFile(t, b.Path(), "scratch.txt", "x\n")
	if _, err := b.Release(); !errors.Is(err, ErrWorktreeRetained) {
		t.Fatalf("Release = %v, want retention", err)
	}
	if err := os.RemoveAll(b.Path()); err != nil {
		t.Fatal(err)
	}

	if _, err := f.m.PrepareNamed(context.Background(), "fix-pr-9"); !errors.Is(err, ErrWorktreeRetained) {
		t.Errorf("PrepareNamed = %v, want retention", err)
	}
	_, _, err := f.m.PrepareBranch(context.Background(), "fix-pr-9", "feat/issue-8-y")
	if !errors.Is(err, ErrWorktreeRetained) {
		t.Errorf("PrepareBranch = %v, want retention", err)
	}
	// No local ref moved before the refusal.
	if refExists(t, f.clone, "refs/heads/feat/issue-8-y") {
		t.Error("PrepareBranch created a local branch before it refused the path")
	}
	if !listsWorktree(t, f.clone, b.Path()) {
		t.Error("registration removed")
	}
}

// TestRetainKeepsACleanCheckoutThroughClose checks the explicit retention for a
// writer that may still run: even a clean checkout is neither removed nor
// pruned by Close, and the registration, its lock and the files stay.
func TestRetainKeepsACleanCheckoutThroughClose(t *testing.T) {
	f := newVerifiedFixture(t)
	b := mustPrepare(t, f.m, "fix-pr-9", repairBranch, f.head)

	re := b.Retain("the harness was canceled and a child may still write")
	if re == nil || re.Path != b.Path() || re.Branch != repairBranch || !errors.Is(re, ErrWorktreeRetained) || re.Unproven {
		t.Fatalf("Retain = %+v", re)
	}
	if again := b.Retain("another reason"); again != re {
		t.Errorf("a repeated Retain returned %+v, want the first retention", again)
	}
	if err := f.m.Close(); !errors.Is(err, ErrWorktreeRetained) {
		t.Fatalf("Close = %v, want retention", err)
	}
	if got := readTestFile(t, b.Path(), tasksFile); got != tasksOpen {
		t.Errorf("Close touched the checkout: %q", got)
	}
	if !listsWorktree(t, f.clone, b.Path()) {
		t.Error("Close dropped the registration of a retained checkout")
	}
	// The owner can still release it once nothing writes there.
	if _, err := b.Release(); err != nil {
		t.Fatalf("Release after the writers stopped: %v", err)
	}
	assertNoPath(t, b.Path())
	if b.Retain("late") != nil {
		t.Error("Retain on a released checkout returned a retention")
	}
}
