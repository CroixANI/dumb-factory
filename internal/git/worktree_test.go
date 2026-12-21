package git

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// testGitEnv isolates test git commands from the user's global/system config.
func testGitEnv() []string {
	return append(os.Environ(),
		"GIT_CONFIG_GLOBAL="+os.DevNull,
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=Test",
		"GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=Test",
		"GIT_COMMITTER_EMAIL=test@example.com",
	)
}

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = testGitEnv()
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("git %s: %v: %s", strings.Join(args, " "), err, stderr.String())
	}
	return strings.TrimSpace(stdout.String())
}

func requireGit(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git binary not available")
	}
}

// newLocalRepo creates a repository on branch main with a single commit.
func newLocalRepo(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(t, dir, "init", "-q")
	runGit(t, dir, "checkout", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, dir, "add", "README.md")
	runGit(t, dir, "commit", "-q", "-m", "initial")
}

// newRepoWithRemote creates a bare "origin" plus a clone; returns the clone
// path and the bare remote path.
func newRepoWithRemote(t *testing.T) (clone, remote string) {
	t.Helper()
	root := t.TempDir()
	seed := filepath.Join(root, "seed")
	remote = filepath.Join(root, "remote.git")
	clone = filepath.Join(root, "clone")
	newLocalRepo(t, seed)
	runGit(t, root, "clone", "-q", "--bare", seed, remote)
	runGit(t, root, "clone", "-q", remote, clone)
	return clone, remote
}

// pushNewCommitToRemote advances origin/main without updating clone.
func pushNewCommitToRemote(t *testing.T, remote string) string {
	t.Helper()
	other := filepath.Join(t.TempDir(), "other")
	runGit(t, filepath.Dir(other), "clone", "-q", remote, other)
	if err := os.WriteFile(filepath.Join(other, "new.txt"), []byte("new\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, other, "add", "new.txt")
	runGit(t, other, "commit", "-q", "-m", "second")
	runGit(t, other, "push", "-q", "origin", "main")
	return runGit(t, other, "rev-parse", "HEAD")
}

func newTestManager(t *testing.T, repoDir string) *WorktreeManager {
	t.Helper()
	m, err := newWorktreeManager(repoDir, t.TempDir(), "acme", "widgets", time.Now(), os.Getpid())
	if err != nil {
		t.Fatalf("newWorktreeManager: %v", err)
	}
	return m
}

func TestWorktreeManagersUseIndependentCleanupContexts(t *testing.T) {
	for _, tc := range []struct {
		name string
		want error
	}{
		{"live", nil},
		{"canceled", context.Canceled},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			m := newTestManager(t, t.TempDir())
			var cleanupCtx context.Context
			m.cleanupContext = func() (context.Context, context.CancelFunc) {
				ctx, cancel := context.WithCancel(context.Background())
				if tc.want != nil {
					cancel()
				}
				cleanupCtx = ctx
				return ctx, cancel
			}
			prunes := 0
			m.runGit = func(ctx context.Context, dir string, args ...string) (string, error) {
				if ctx != cleanupCtx || dir != m.repoDir || strings.Join(args, " ") != "worktree prune" {
					t.Errorf("unexpected cleanup context or command in %q: %v", dir, args)
				}
				prunes++
				return "", ctx.Err()
			}
			t.Parallel()

			for _, op := range []struct {
				name string
				run  func() error
			}{
				{"Prune", m.Prune},
				{"CleanupNamed", func() error { return m.CleanupNamed("archive") }},
				{"Close", m.Close},
			} {
				cleanupCtx = nil
				prunes = 0
				if err := op.run(); !errors.Is(err, tc.want) {
					t.Errorf("%s = %v, want %v", op.name, err, tc.want)
				}
				if cleanupCtx == nil || !errors.Is(cleanupCtx.Err(), context.Canceled) {
					t.Errorf("%s did not obtain and cancel its cleanup context", op.name)
				}
				if prunes != 1 {
					t.Errorf("%s ran worktree prune %d times, want 1", op.name, prunes)
				}
			}
		})
	}
}

func TestNewWorktreeManagerLayout(t *testing.T) {
	base := t.TempDir()
	now := time.Date(2026, 12, 16, 9, 8, 7, 0, time.UTC)
	m, err := newWorktreeManager(t.TempDir(), base, "Acme Co", "../evil", now, 4242)
	if err != nil {
		t.Fatalf("newWorktreeManager: %v", err)
	}

	wantRoot := filepath.Join(base, "dumb-factory", "Acme_Co-___evil", "20261216-090807-pid-4242")
	if m.RuntimeRoot() != wantRoot {
		t.Errorf("RuntimeRoot() = %q, want %q", m.RuntimeRoot(), wantRoot)
	}
	if want := filepath.Join(wantRoot, "worktrees"); m.WorktreesDir() != want {
		t.Errorf("WorktreesDir() = %q, want %q", m.WorktreesDir(), want)
	}
	if want := filepath.Join(wantRoot, "worktrees", "issue-7"); m.WorktreePath(7) != want {
		t.Errorf("WorktreePath(7) = %q, want %q", m.WorktreePath(7), want)
	}

	for _, dir := range []string{m.RuntimeRoot(), m.WorktreesDir()} {
		info, err := os.Stat(dir)
		if err != nil {
			t.Fatalf("stat %s: %v", dir, err)
		}
		if !info.IsDir() {
			t.Fatalf("%s is not a directory", dir)
		}
		if runtime.GOOS != "windows" && info.Mode().Perm() != 0o700 {
			t.Errorf("%s perm = %o, want 700", dir, info.Mode().Perm())
		}
	}
}

func TestRuntimeBaseDir(t *testing.T) {
	base := runtimeBaseDir()
	if base == "" {
		t.Fatal("runtimeBaseDir() returned empty path")
	}
	if want, err := os.UserCacheDir(); err == nil && want != "" && base != want {
		t.Errorf("runtimeBaseDir() = %q, want os.UserCacheDir() %q", base, want)
	}
}

func TestNewWorktreeManagerRunDirName(t *testing.T) {
	m, err := newWorktreeManager(t.TempDir(), t.TempDir(), "acme", "widgets", time.Now(), os.Getpid())
	if err != nil {
		t.Fatalf("newWorktreeManager: %v", err)
	}

	name := filepath.Base(m.RuntimeRoot())
	if !regexp.MustCompile(`^\d{8}-\d{6}-pid-\d+$`).MatchString(name) {
		t.Errorf("run directory name %q does not match <YYYYMMDD-HHMMSS>-pid-<PID>", name)
	}
	if got := filepath.Base(filepath.Dir(m.RuntimeRoot())); got != "acme-widgets" {
		t.Errorf("repo directory = %q, want acme-widgets", got)
	}
	if got := filepath.Base(filepath.Dir(filepath.Dir(m.RuntimeRoot()))); got != "dumb-factory" {
		t.Errorf("app directory = %q, want dumb-factory", got)
	}
}

func TestNewWorktreeManagerEmptyRepoDir(t *testing.T) {
	if _, err := newWorktreeManager(" ", t.TempDir(), "o", "r", time.Now(), 1); err == nil {
		t.Fatal("expected error for empty repository directory")
	}
}

func TestSanitizeSegment(t *testing.T) {
	tests := map[string]string{
		"CroixANI":     "CroixANI",
		"dumb-factory": "dumb-factory",
		"my.repo_1":    "my.repo_1",
		"":             "unknown",
		"  ":           "unknown",
		".":            "_",
		"..":           "__",
		"../x":         "___x",
		`a\b`:          "a_b",
		"a/b":          "a_b",
		"C:":           "C_",
		"trail.":       "trail_",
		"spaces here":  "spaces_here",
		"ünï":          "_n_",
	}
	for in, want := range tests {
		if got := sanitizeSegment(in); got != want {
			t.Errorf("sanitizeSegment(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestPrepareUsesLatestOriginMain(t *testing.T) {
	requireGit(t)
	clone, remote := newRepoWithRemote(t)
	newHead := pushNewCommitToRemote(t, remote)
	m := newTestManager(t, clone)

	path, err := m.Prepare(context.Background(), 11)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if path != m.WorktreePath(11) {
		t.Errorf("Prepare path = %q, want %q", path, m.WorktreePath(11))
	}
	if got := runGit(t, path, "rev-parse", "HEAD"); got != newHead {
		t.Errorf("worktree HEAD = %s, want fetched origin/main %s", got, newHead)
	}
	if branch := runGit(t, path, "rev-parse", "--abbrev-ref", "HEAD"); branch != "HEAD" {
		t.Errorf("worktree is on branch %q, want detached HEAD", branch)
	}
	if _, err := os.Stat(filepath.Join(path, "new.txt")); err != nil {
		t.Errorf("expected fetched file in worktree: %v", err)
	}
	// The primary checkout must be untouched.
	if branch := runGit(t, clone, "rev-parse", "--abbrev-ref", "HEAD"); branch != "main" {
		t.Errorf("primary checkout branch = %q, want main", branch)
	}
	// The coder can create a feature branch inside the detached worktree.
	runGit(t, path, "checkout", "-q", "-b", "feat/issue-11-x")
}

func TestPrepareFallsBackToHeadWithoutOrigin(t *testing.T) {
	requireGit(t)
	repo := filepath.Join(t.TempDir(), "repo")
	newLocalRepo(t, repo)
	head := runGit(t, repo, "rev-parse", "HEAD")
	m := newTestManager(t, repo)

	path, err := m.Prepare(context.Background(), 3)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if got := runGit(t, path, "rev-parse", "HEAD"); got != head {
		t.Errorf("worktree HEAD = %s, want local HEAD %s", got, head)
	}
}

func TestPrepareFailsWhenFetchFailsWithExistingOriginMain(t *testing.T) {
	requireGit(t)
	clone, remote := newRepoWithRemote(t)
	if err := os.RemoveAll(remote); err != nil {
		t.Fatal(err)
	}
	m := newTestManager(t, clone)

	if _, err := m.Prepare(context.Background(), 5); err == nil {
		t.Fatal("expected error when origin/main exists but cannot be fetched")
	}
}

func TestPrepareRejectsInvalidIssueNumber(t *testing.T) {
	m := newTestManager(t, t.TempDir())
	if _, err := m.Prepare(context.Background(), 0); err == nil {
		t.Fatal("expected error for issue number 0")
	}
}

func TestPrepareCanceledContext(t *testing.T) {
	requireGit(t)
	clone, _ := newRepoWithRemote(t)
	m := newTestManager(t, clone)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := m.Prepare(ctx, 9)
	if err == nil {
		t.Fatal("expected error for canceled context")
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v, want context.Canceled", err)
	}
	if _, statErr := os.Stat(m.WorktreePath(9)); !errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("worktree should not exist after canceled Prepare: %v", statErr)
	}
}

// TestPrepareCancelsStalledFetch checks that shutdown during a stalled
// `git fetch origin main` stops the fetch promptly, creates no worktree and
// leaves cleanup usable.
func TestPrepareCancelsStalledFetch(t *testing.T) {
	requireGit(t)
	if _, err := exec.LookPath("sleep"); err != nil {
		t.Skip("sleep binary not available")
	}
	clone, _ := newRepoWithRemote(t)
	// Local transports start upload-pack through the shell: make it stall
	// without holding the stderr pipe of the fetch.
	runGit(t, clone, "config", "remote.origin.uploadpack", "exec 2>/dev/null; sleep 20; :")
	m := newTestManager(t, clone)

	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(200*time.Millisecond, cancel)
	start := time.Now()
	_, err := m.Prepare(ctx, 11)
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("Prepare took %s after cancellation during fetch", elapsed)
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if _, statErr := os.Stat(m.WorktreePath(11)); !errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("worktree should not exist after canceled fetch: %v", statErr)
	}
	if err := m.Cleanup(11); err != nil {
		t.Errorf("Cleanup after canceled fetch: %v", err)
	}
}

// TestCleanupRunsAfterCancellation checks that cleanup does not depend on the
// (canceled) work context.
func TestCleanupRunsAfterCancellation(t *testing.T) {
	requireGit(t)
	clone, _ := newRepoWithRemote(t)
	m := newTestManager(t, clone)
	ctx, cancel := context.WithCancel(context.Background())
	path, err := m.Prepare(ctx, 12)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	cancel()
	if err := m.Cleanup(12); err != nil {
		t.Fatalf("Cleanup after cancellation: %v", err)
	}
	if _, statErr := os.Stat(path); !errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("worktree still exists after cleanup: %v", statErr)
	}
}

func TestPrepareReplacesExistingWorktree(t *testing.T) {
	requireGit(t)
	clone, _ := newRepoWithRemote(t)
	m := newTestManager(t, clone)

	path, err := m.Prepare(context.Background(), 4)
	if err != nil {
		t.Fatalf("first Prepare: %v", err)
	}
	if err := os.WriteFile(filepath.Join(path, "dirty.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Prepare(context.Background(), 4); err != nil {
		t.Fatalf("second Prepare: %v", err)
	}
	if _, err := os.Stat(filepath.Join(path, "dirty.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("expected fresh worktree without leftover files, stat err = %v", err)
	}
}

func TestPrepareConcurrent(t *testing.T) {
	requireGit(t)
	clone, _ := newRepoWithRemote(t)
	want := runGit(t, clone, "rev-parse", "origin/main")
	m := newTestManager(t, clone)

	issues := []int{21, 22, 23, 24, 25}
	paths := make([]string, len(issues))
	errs := make([]error, len(issues))
	var wg sync.WaitGroup
	for i, n := range issues {
		wg.Add(1)
		go func(i, n int) {
			defer wg.Done()
			paths[i], errs[i] = m.Prepare(context.Background(), n)
		}(i, n)
	}
	wg.Wait()

	for i, n := range issues {
		if errs[i] != nil {
			t.Fatalf("Prepare(%d): %v", n, errs[i])
		}
		if got := runGit(t, paths[i], "rev-parse", "HEAD"); got != want {
			t.Errorf("issue %d HEAD = %s, want %s", n, got, want)
		}
	}

	list := runGit(t, clone, "worktree", "list", "--porcelain")
	if got := strings.Count(list, "worktree "); got != len(issues)+1 {
		t.Errorf("git worktree list has %d entries, want %d:\n%s", got, len(issues)+1, list)
	}
	if got := strings.Count(list, "\ndetached"); got != len(issues) {
		t.Errorf("git worktree list has %d detached entries, want %d:\n%s", got, len(issues), list)
	}

	// Concurrent cleanup must also be safe.
	cleanupErrs := make([]error, len(issues))
	for i, n := range issues {
		wg.Add(1)
		go func(i, n int) {
			defer wg.Done()
			cleanupErrs[i] = m.Cleanup(n)
		}(i, n)
	}
	wg.Wait()
	for i, err := range cleanupErrs {
		if err != nil {
			t.Errorf("Cleanup(%d): %v", issues[i], err)
		}
	}
	list = runGit(t, clone, "worktree", "list", "--porcelain")
	if got := strings.Count(list, "worktree "); got != 1 {
		t.Errorf("after cleanup git worktree list has %d entries, want 1:\n%s", got, list)
	}
}

func TestCleanup(t *testing.T) {
	requireGit(t)
	clone, _ := newRepoWithRemote(t)
	m := newTestManager(t, clone)

	path, err := m.Prepare(context.Background(), 8)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	// Uncommitted changes must not block forced removal.
	if err := os.WriteFile(filepath.Join(path, "README.md"), []byte("changed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := m.Cleanup(8); err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("worktree still exists after Cleanup: %v", err)
	}
	if list := runGit(t, clone, "worktree", "list", "--porcelain"); strings.Contains(list, "issue-8") {
		t.Errorf("worktree metadata not removed:\n%s", list)
	}
	// Cleaning up a missing worktree is a no-op.
	if err := m.Cleanup(8); err != nil {
		t.Errorf("second Cleanup: %v", err)
	}
}

func TestCleanupFallbackRemovesBrokenWorktree(t *testing.T) {
	requireGit(t)
	clone, _ := newRepoWithRemote(t)
	m := newTestManager(t, clone)

	path, err := m.Prepare(context.Background(), 12)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	// Corrupt the worktree's .git link so `git worktree remove` fails.
	if err := os.WriteFile(filepath.Join(path, ".git"), []byte("gitdir: /nonexistent\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := m.Cleanup(12); err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("worktree still exists after fallback Cleanup: %v", err)
	}
	if list := runGit(t, clone, "worktree", "list", "--porcelain"); strings.Contains(list, "issue-12") {
		t.Errorf("worktree metadata not pruned:\n%s", list)
	}
}

func TestNamedWorktreePath(t *testing.T) {
	m := newTestManager(t, t.TempDir())
	tests := map[string]string{
		"archive-milestone-2": "archive-milestone-2",
		"../escape":           "___escape",
		"a/b":                 "a_b",
		"..":                  "__",
		"release/0.0.3":       "release_0.0.3",
	}
	for in, seg := range tests {
		got := m.NamedWorktreePath(in)
		if want := filepath.Join(m.WorktreesDir(), seg); got != want {
			t.Errorf("NamedWorktreePath(%q) = %q, want %q", in, got, want)
		}
		if filepath.Dir(got) != m.WorktreesDir() {
			t.Errorf("NamedWorktreePath(%q) = %q escapes WorktreesDir %q", in, got, m.WorktreesDir())
		}
	}
	if got, want := m.WorktreePath(7), m.NamedWorktreePath("issue-7"); got != want {
		t.Errorf("WorktreePath(7) = %q, want %q", got, want)
	}
}

func TestPrepareNamedRejectsEmptyName(t *testing.T) {
	m := newTestManager(t, t.TempDir())
	for _, name := range []string{"", "   ", "\t\n"} {
		if _, err := m.PrepareNamed(context.Background(), name); err == nil {
			t.Errorf("PrepareNamed(%q): expected error for empty name", name)
		}
		if err := m.CleanupNamed(name); err == nil {
			t.Errorf("CleanupNamed(%q): expected error for empty name", name)
		}
	}
	entries, err := os.ReadDir(m.WorktreesDir())
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf("WorktreesDir not empty after rejected names: %v", entries)
	}
}

func TestPrepareNamedAndCleanupNamed(t *testing.T) {
	requireGit(t)
	clone, remote := newRepoWithRemote(t)
	newHead := pushNewCommitToRemote(t, remote)
	m := newTestManager(t, clone)

	const name = "archive-milestone-2"
	path, err := m.PrepareNamed(context.Background(), name)
	if err != nil {
		t.Fatalf("PrepareNamed: %v", err)
	}
	if want := filepath.Join(m.WorktreesDir(), name); path != want {
		t.Errorf("PrepareNamed path = %q, want %q", path, want)
	}
	if got := runGit(t, path, "rev-parse", "HEAD"); got != newHead {
		t.Errorf("worktree HEAD = %s, want fetched origin/main %s", got, newHead)
	}
	if branch := runGit(t, path, "rev-parse", "--abbrev-ref", "HEAD"); branch != "HEAD" {
		t.Errorf("worktree is on branch %q, want detached HEAD", branch)
	}

	// Re-preparing replaces a dirty leftover worktree.
	if err := os.WriteFile(filepath.Join(path, "dirty.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := m.PrepareNamed(context.Background(), name); err != nil {
		t.Fatalf("second PrepareNamed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(path, "dirty.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("expected fresh worktree without leftover files, stat err = %v", err)
	}

	if err := m.CleanupNamed(name); err != nil {
		t.Fatalf("CleanupNamed: %v", err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("worktree still exists after CleanupNamed: %v", err)
	}
	if list := runGit(t, clone, "worktree", "list", "--porcelain"); strings.Contains(list, name) {
		t.Errorf("worktree metadata not removed:\n%s", list)
	}
	if err := m.CleanupNamed(name); err != nil {
		t.Errorf("second CleanupNamed: %v", err)
	}
}

func TestPrepareNamedSanitizesName(t *testing.T) {
	requireGit(t)
	clone, _ := newRepoWithRemote(t)
	m := newTestManager(t, clone)

	path, err := m.PrepareNamed(context.Background(), "../release/0.0.3")
	if err != nil {
		t.Fatalf("PrepareNamed: %v", err)
	}
	if want := filepath.Join(m.WorktreesDir(), "___release_0.0.3"); path != want {
		t.Errorf("PrepareNamed path = %q, want %q", path, want)
	}
	if _, err := os.Stat(filepath.Join(path, "README.md")); err != nil {
		t.Errorf("expected checked-out file in sanitized worktree: %v", err)
	}
	if err := m.CleanupNamed("../release/0.0.3"); err != nil {
		t.Fatalf("CleanupNamed: %v", err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("worktree still exists after CleanupNamed: %v", err)
	}
}

func TestPrepareNamedConcurrentWithIssues(t *testing.T) {
	requireGit(t)
	clone, _ := newRepoWithRemote(t)
	want := runGit(t, clone, "rev-parse", "origin/main")
	m := newTestManager(t, clone)

	issues := []int{41, 42, 43}
	names := []string{"archive-milestone-1", "archive-milestone-2"}
	total := len(issues) + len(names)
	paths := make([]string, total)
	errs := make([]error, total)
	var wg sync.WaitGroup
	for i, n := range issues {
		wg.Add(1)
		go func(i, n int) {
			defer wg.Done()
			paths[i], errs[i] = m.Prepare(context.Background(), n)
		}(i, n)
	}
	for j, name := range names {
		wg.Add(1)
		go func(i int, name string) {
			defer wg.Done()
			paths[i], errs[i] = m.PrepareNamed(context.Background(), name)
		}(len(issues)+j, name)
	}
	wg.Wait()

	for i := range paths {
		if errs[i] != nil {
			t.Fatalf("prepare #%d: %v", i, errs[i])
		}
		if got := runGit(t, paths[i], "rev-parse", "HEAD"); got != want {
			t.Errorf("worktree %s HEAD = %s, want %s", paths[i], got, want)
		}
	}
	list := runGit(t, clone, "worktree", "list", "--porcelain")
	if got := strings.Count(list, "\ndetached"); got != total {
		t.Errorf("git worktree list has %d detached entries, want %d:\n%s", got, total, list)
	}

	cleanupErrs := make([]error, total)
	for i, n := range issues {
		wg.Add(1)
		go func(i, n int) {
			defer wg.Done()
			cleanupErrs[i] = m.Cleanup(n)
		}(i, n)
	}
	for j, name := range names {
		wg.Add(1)
		go func(i int, name string) {
			defer wg.Done()
			cleanupErrs[i] = m.CleanupNamed(name)
		}(len(issues)+j, name)
	}
	wg.Wait()
	for i, err := range cleanupErrs {
		if err != nil {
			t.Errorf("cleanup #%d: %v", i, err)
		}
	}
	list = runGit(t, clone, "worktree", "list", "--porcelain")
	if got := strings.Count(list, "worktree "); got != 1 {
		t.Errorf("after cleanup git worktree list has %d entries, want 1:\n%s", got, list)
	}
}

func TestPrune(t *testing.T) {
	requireGit(t)
	clone, _ := newRepoWithRemote(t)

	// Simulate a crashed prior run leaving a worktree directory deleted on disk
	// but registered in .git/worktrees.
	stale := filepath.Join(t.TempDir(), "stale")
	runGit(t, clone, "worktree", "add", "-q", "--detach", stale, "HEAD")
	if err := os.RemoveAll(stale); err != nil {
		t.Fatal(err)
	}
	if list := runGit(t, clone, "worktree", "list", "--porcelain"); !strings.Contains(list, "prunable") {
		t.Fatalf("expected prunable worktree before Prune:\n%s", list)
	}

	m := newTestManager(t, clone)
	if err := m.Prune(); err != nil {
		t.Fatalf("Prune: %v", err)
	}
	list := runGit(t, clone, "worktree", "list", "--porcelain")
	if got := strings.Count(list, "worktree "); got != 1 {
		t.Errorf("after Prune git worktree list has %d entries, want 1:\n%s", got, list)
	}
}

func TestPruneErrorOutsideRepo(t *testing.T) {
	requireGit(t)
	m := newTestManager(t, filepath.Join(t.TempDir(), "missing"))
	if err := m.Prune(); err == nil {
		t.Fatal("expected Prune error for missing repository")
	}
}

func TestClose(t *testing.T) {
	requireGit(t)
	clone, _ := newRepoWithRemote(t)
	base := t.TempDir()
	m, err := newWorktreeManager(clone, base, "acme", "widgets", time.Now(), 100)
	if err != nil {
		t.Fatalf("newWorktreeManager: %v", err)
	}
	// A sibling run directory from another process must survive Close.
	sibling, err := newWorktreeManager(clone, base, "acme", "widgets", time.Now().Add(-time.Hour), 200)
	if err != nil {
		t.Fatalf("newWorktreeManager sibling: %v", err)
	}
	siblingMarker := filepath.Join(sibling.RuntimeRoot(), "progress", "marker")
	if err := os.MkdirAll(filepath.Dir(siblingMarker), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(siblingMarker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := m.Prepare(context.Background(), 30); err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if err := m.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	if _, err := os.Stat(m.RuntimeRoot()); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("runtime root still exists after Close: %v", err)
	}
	if _, err := os.Stat(siblingMarker); err != nil {
		t.Errorf("sibling run directory was touched: %v", err)
	}
	if _, err := os.Stat(filepath.Dir(m.RuntimeRoot())); err != nil {
		t.Errorf("repo-level directory removed: %v", err)
	}
	if list := runGit(t, clone, "worktree", "list", "--porcelain"); strings.Contains(list, "issue-30") {
		t.Errorf("worktree metadata not pruned on Close:\n%s", list)
	}
}
