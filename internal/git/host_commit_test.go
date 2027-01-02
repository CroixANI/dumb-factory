package git

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/git/gittest"
)

func TestHostCommit(t *testing.T) {
	t.Parallel()
	clone, _ := gittest.NewOriginClone(t)
	m, err := newWorktreeManager(clone, t.TempDir(), "o", "r", time.Now(), 1)
	if err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	dir, err := m.Prepare(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) string { return gittest.Git(t, dir, false, args...) }
	git("remote", "set-url", "origin", "https://github.com/o/r.git")
	base := git("rev-parse", "HEAD")
	session := m.EditSession("o/r", "work/issue-1-", "codex")
	branch, commit, err := session.Begin(ctx, dir)
	if err != nil || !strings.HasPrefix(branch, "work/issue-1-") {
		t.Fatalf("begin %q: %v", branch, err)
	}
	gittest.WriteFile(t, dir, "README.md", "edited\n")
	if resumed, _, err := session.Begin(ctx, dir); err != nil || resumed != branch {
		t.Fatalf("resume: %q %v", resumed, err)
	}
	gittest.WriteFile(t, dir, "new file", "new\n")
	for _, files := range [][]string{nil, {"README.md"}, {"new file", "new file"}, {"../escape"}, {".env"}, {"file.key"}, {".git/config"}, {"*"}} {
		if commit(ctx, files, "") == nil {
			t.Fatalf("accepted %v", files)
		}
	}
	if git("rev-parse", "HEAD") != base || git("diff", "--cached", "--name-only") != "" {
		t.Fatal("unexpected changes")
	}
	if err := commit(ctx, []string{"README.md", "new file"}, ""); err != nil {
		t.Fatal(err)
	}
	if git("rev-parse", "HEAD^") != base || git("status", "--porcelain") != "" {
		t.Fatal("incorrect commit")
	}
	if commit(ctx, []string{"README.md"}, "") == nil {
		t.Fatal("replayed commit")
	}
	fixBranch, fix, err := m.EditSession("o/r", "", "claude").Begin(ctx, dir)
	if err != nil || fixBranch != branch {
		t.Fatalf("fix %q: %v", fixBranch, err)
	}
	if err = os.Remove(filepath.Join(dir, "new file")); err != nil {
		t.Fatal(err)
	}
	if err = fix(ctx, []string{"new file"}, ""); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(git("log", "-1", "--format=%B"), "Claude <noreply@anthropic.com>") {
		t.Fatal("wrong fix attribution")
	}
	if _, _, err := session.Begin(ctx, dir); err == nil {
		t.Fatal("resumed after HEAD changed")
	}
	_, stale, err := m.EditSession("o/r", "", "claude").Begin(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	git("switch", "-c", "other")
	gittest.WriteFile(t, dir, "README.md", "unrelated\n")
	if stale(ctx, []string{"README.md"}, "") == nil {
		t.Fatal("committed on wrong branch")
	}

	if m.Cleanup(1) == nil || m.Close() == nil {
		t.Fatal("cleanup accepted dirty edits")
	}
	if data, err := os.ReadFile(filepath.Join(dir, "README.md")); err != nil || string(data) != "unrelated\n" {
		t.Fatalf("edits lost: %v", err)
	}
}

func TestArchiveEditRetry(t *testing.T) {
	t.Parallel()
	clone, remote := gittest.NewOriginClone(t)
	m, err := newWorktreeManager(clone, t.TempDir(), "o", "r", time.Now(), 1)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	const name = "archive-milestone-8"
	const branch = "spec/archive-milestone-8"
	prepare := func() (string, func(context.Context, []string, string) error) {
		t.Helper()
		gittest.Git(t, clone, false, "remote", "set-url", "origin", remote)
		dir, err := m.PrepareNamed(ctx, name)
		if err != nil {
			t.Fatal(err)
		}
		gittest.Git(t, clone, false, "remote", "set-url", "origin", "https://github.com/o/r.git")
		got, commit, err := m.EditSession("o/r", branch, "antigravity").Begin(ctx, dir)
		if err != nil || got != branch {
			t.Fatalf("branch %q: %v", got, err)
		}
		return dir, commit
	}
	prepare()
	if err = m.CleanupNamed(name); err != nil {
		t.Fatal(err)
	}
	dir, _ := prepare()
	gittest.WriteFile(t, dir, "unfinished.md", "partial")
	if m.CleanupNamed(name) == nil {
		t.Fatal("removed unfinished edits")
	}
	dir, commit := prepare()
	paths, err := filepath.Glob(filepath.Join(filepath.Dir(m.RuntimeRoot()), "retained-*", "unfinished.md"))
	if err != nil || len(paths) != 1 {
		t.Fatalf("missing retained file: %v %v", paths, err)
	}
	gittest.WriteFile(t, dir, "done.md", "line break  \nnext\n")
	gittest.Git(t, dir, false, "config", "core.hooksPath", ".husky")
	if commit(ctx, []string{"done.md"}, "docs: archive completed work") == nil {
		t.Fatal("accepted editable hooks")
	}
	gittest.Git(t, dir, false, "config", "--unset", "core.hooksPath")
	if err = commit(ctx, []string{"done.md"}, "docs: archive completed work"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(gittest.Git(t, dir, false, "log", "-1", "--format=%B"), "Antigravity <noreply@google.com>") {
		t.Fatal("wrong attribution")
	}
	if got := gittest.Git(t, dir, false, "log", "-1", "--format=%s"); got != "docs: archive completed work" {
		t.Fatal(got)
	}
	publishedCandidate := gittest.Git(t, dir, false, "rev-parse", "HEAD")
	if err = m.CleanupNamed(name); err != nil {
		t.Fatal(err)
	}
	if refs := gittest.Git(t, clone, false, "branch", "--contains", publishedCandidate); !strings.Contains(refs, "work/retained-") {
		t.Fatal("missing recovery branch", refs)
	}
	dir, _ = prepare()
	gittest.WriteFile(t, dir, "unfinished.md", "restart")
	if err = m.Close(); err == nil {
		t.Fatal("lost dirty checkout")
	}
	oldDir := dir
	m, err = newWorktreeManager(clone, t.TempDir(), "o", "r", time.Now(), 2)
	if err != nil {
		t.Fatal(err)
	}
	dir, _ = prepare()
	if b, err := os.ReadFile(filepath.Join(oldDir, "unfinished.md")); err != nil || string(b) != "restart" {
		t.Fatalf("restart lost edits: %v", err)
	}
	gittest.WriteFile(t, dir, "other", "user work")
	gittest.CommitAll(t, dir, "manual change")
	if err = m.CleanupNamed(name); err != nil {
		t.Fatal(err)
	}
	gittest.Git(t, clone, false, "remote", "set-url", "origin", remote)
	dir, err = m.PrepareNamed(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	gittest.Git(t, clone, false, "remote", "set-url", "origin", "https://github.com/o/r.git")
	if _, _, err = m.EditSession("o/r", branch, "antigravity").Begin(ctx, dir); !errors.Is(err, ErrBranchDiverged) {
		t.Fatalf("unpublished commit not protected: %v", err)
	}
	if err = m.Close(); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(paths[0]); err != nil || string(b) != "partial" {
		t.Fatalf("lost retained edits: %v", err)
	}
}

func TestEditSessionVerifiesADataFolderReachedThroughASymlink(t *testing.T) {
	t.Parallel()
	clone, _ := gittest.NewOriginClone(t)
	target := t.TempDir()
	link := filepath.Join(t.TempDir(), "data")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symbolic links are unavailable: %v", err)
	}
	m, err := newWorktreeManager(clone, link, "o", "r", time.Now(), 1)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	dir, err := m.Prepare(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) string { return gittest.Git(t, dir, false, args...) }
	git("remote", "set-url", "origin", "https://github.com/o/r.git")
	if root := git("rev-parse", "--show-toplevel"); filepath.Clean(root) == dir {
		t.Fatalf("git reports the symlinked path %q", root)
	}
	base := git("rev-parse", "HEAD")
	session := m.EditSession("o/r", "work/issue-1-", "codex")
	branch, commit, err := session.Begin(ctx, dir)
	if err != nil || !strings.HasPrefix(branch, "work/issue-1-") {
		t.Fatalf("begin %q: %v", branch, err)
	}
	gittest.WriteFile(t, dir, "README.md", "edited\n")
	git("config", "core.hooksPath", ".husky")
	if commit(ctx, []string{"README.md"}, "") == nil {
		t.Fatal("accepted editable hooks")
	}
	git("config", "--unset", "core.hooksPath")
	if err := commit(ctx, []string{"README.md"}, ""); err != nil {
		t.Fatal(err)
	}
	if git("rev-parse", "HEAD^") != base || git("status", "--porcelain") != "" {
		t.Fatal("incorrect commit")
	}
}

func TestCleanEditSessionRetainsHiddenPartialWork(t *testing.T) {
	t.Parallel()
	clone, _ := gittest.NewOriginClone(t)
	m, err := newWorktreeManager(clone, t.TempDir(), "o", "r", time.Now(), 1)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	dir, err := m.Prepare(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	gittest.Git(t, clone, false, "remote", "set-url", "origin", "https://github.com/o/r.git")
	session := m.CleanEditSession("o/r", "work/issue-1-", "agy")
	if _, _, err := session.Begin(ctx, dir); err != nil {
		t.Fatal(err)
	}
	gittest.WriteFile(t, clone, ".git/info/exclude", "partial.txt\n")
	gittest.WriteFile(t, dir, "partial.txt", "unfinished")
	if _, _, err := m.CleanEditSession("o/r", "", "agy").Begin(ctx, dir); err == nil {
		t.Fatal("admitted a new turn over ignored edits")
	}
	if m.Cleanup(1) == nil || m.Close() == nil {
		t.Fatal("released interrupted checkout")
	}
	if data, err := os.ReadFile(filepath.Join(dir, "partial.txt")); err != nil || string(data) != "unfinished" {
		t.Fatalf("lost partial work: %q, %v", data, err)
	}
}

func TestEditSessionRefusesAnUnexpectedCheckout(t *testing.T) {
	t.Parallel()
	clone, _ := gittest.NewOriginClone(t)
	m, err := newWorktreeManager(clone, t.TempDir(), "o", "r", time.Now(), 1)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	dir, err := m.Prepare(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) string { return gittest.Git(t, dir, false, args...) }
	git("remote", "set-url", "origin", "https://github.com/o/r.git")
	base := git("rev-parse", "HEAD")
	begin := func(newBranch, branch, head string) (*EditSession, error) {
		s := m.EditSession("o/r", newBranch, "claude")
		s.Expect(branch, head)
		_, _, err := s.Begin(ctx, dir)
		return s, err
	}
	git("commit", "-q", "--allow-empty", "-m", "someone else")
	moved := git("rev-parse", "HEAD")
	if _, err := begin("work/issue-1-", "", base); !errors.Is(err, ErrCheckoutMoved) || git("branch", "--show-current") != "" {
		t.Fatalf("moved base = %v", err)
	}
	started, err := begin("work/issue-1-", "", moved)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range [][2]string{{"work/other", moved}, {started.Branch(), base}, {"", moved}} {
		if _, err := begin("", want[0], want[1]); !errors.Is(err, ErrCheckoutMoved) {
			t.Fatalf("checkout expected at %v = %v", want, err)
		}
	}
	if _, err := begin("", started.Branch(), moved); err != nil {
		t.Fatal(err)
	}
	git("commit", "-q", "--allow-empty", "-m", "again")
	if _, _, err := started.Begin(ctx, dir); !errors.Is(err, ErrCheckoutMoved) {
		t.Fatalf("continued edits on a moved head = %v", err)
	}
}

func TestUnfinishedMergeWithAnUnchangedTreeIsRefusedAndHeld(t *testing.T) {
	t.Parallel()
	clone, _ := gittest.NewOriginClone(t)
	m, err := newWorktreeManager(clone, t.TempDir(), "o", "r", time.Now(), 1)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	dir, err := m.Prepare(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) string { return gittest.Git(t, dir, false, args...) }
	git("remote", "set-url", "origin", "https://github.com/o/r.git")
	base := git("rev-parse", "HEAD")
	merge := func() {
		git("merge", "-q", "--no-ff", "--no-commit", git("commit-tree", "HEAD^{tree}", "-p", "HEAD", "-m", "someone else"))
		if status := git("status", "--porcelain"); status != "" {
			t.Fatalf("status = %q", status)
		}
	}

	merge()
	if err := m.VerifyIssueWorktree(ctx, 1, "o/r", base); err == nil || !strings.Contains(err.Error(), "unfinished merge") {
		t.Fatalf("detached checkout = %v", err)
	}
	if _, _, err := m.EditSession("o/r", "work/issue-1-", "claude").Begin(ctx, dir); !errors.Is(err, ErrCheckoutMoved) || git("branch", "--show-current") != "" {
		t.Fatalf("fresh edits = %v", err)
	}
	git("merge", "--abort")

	session := m.EditSession("o/r", "work/issue-1-", "claude")
	branch, commit, err := session.Begin(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	merge()
	for name, check := range map[string]func() error{
		"headless checkout": func() error { return m.VerifyHeadlessWorktree(ctx, dir, "o/r", branch, base) },
		"branch checkout":   func() error { return m.VerifyBranchWorktree(ctx, dir, "o/r", branch, base) },
		"issue branch": func() error {
			_, err := m.VerifyIssueBranch(ctx, 1, "o/r", branch, base)
			return err
		},
	} {
		if err := check(); err == nil || !strings.Contains(err.Error(), "unfinished merge") {
			t.Errorf("%s = %v", name, err)
		}
	}
	if _, err := session.ImplementationSnapshot(ctx, dir); !errors.Is(err, ErrCheckoutMoved) {
		t.Errorf("snapshot = %v", err)
	}
	gittest.WriteFile(t, dir, "new.txt", "edit\n")
	if err := commit(ctx, []string{"new.txt"}, "edit"); !errors.Is(err, ErrCheckoutMoved) {
		t.Errorf("commit = %v", err)
	}
	if err := os.Remove(filepath.Join(dir, "new.txt")); err != nil {
		t.Fatal(err)
	}
	if err := m.Cleanup(1); !errors.Is(err, ErrWorktreeRetained) {
		t.Errorf("cleanup = %v", err)
	}
	if err := m.Close(); !namesWorktree(t, clone, err, dir) {
		t.Errorf("close = %v", err)
	}
	if git("rev-parse", "HEAD") != base || git("rev-parse", "-q", "--verify", "MERGE_HEAD") == "" {
		t.Error("the held merge changed")
	}
}

func linkDir(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symbolic links are unavailable: %v", err)
	}
}

func TestEditSessionRefusesAPreparedDirectoryReplacedByALink(t *testing.T) {
	t.Parallel()
	clone, _ := gittest.NewOriginClone(t)
	m, err := newWorktreeManager(clone, t.TempDir(), "o", "r", time.Now(), 1)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	dir, err := m.Prepare(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	gittest.Git(t, clone, false, "remote", "set-url", "origin", "https://github.com/o/r.git")
	base := gittest.Git(t, dir, false, "rev-parse", "HEAD")
	other := filepath.Join(t.TempDir(), "other")
	gittest.Git(t, clone, false, "worktree", "add", "-q", "--detach", other, base)
	gittest.Git(t, clone, false, "worktree", "remove", "--force", dir)
	linkDir(t, other, dir)
	session := m.EditSession("o/r", "work/issue-1-", "codex")
	session.Expect("", base)
	if _, _, err := session.Begin(ctx, dir); err == nil {
		t.Fatal("began an edit session in a linked worktree")
	}
	if ref := gittest.Git(t, other, false, "rev-parse", "--abbrev-ref", "HEAD"); ref != "HEAD" {
		t.Fatalf("created branch %q in the linked worktree", ref)
	}
}

func TestEditSessionRefusesACommitAfterTheWorktreeMovedBehindALink(t *testing.T) {
	t.Parallel()
	clone, _ := gittest.NewOriginClone(t)
	m, err := newWorktreeManager(clone, t.TempDir(), "o", "r", time.Now(), 1)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	dir, err := m.Prepare(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	gittest.Git(t, clone, false, "remote", "set-url", "origin", "https://github.com/o/r.git")
	_, commit, err := m.EditSession("o/r", "work/issue-1-", "codex").Begin(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	gittest.WriteFile(t, dir, "README.md", "edited\n")
	head := gittest.Git(t, dir, false, "rev-parse", "HEAD")
	moved := filepath.Join(t.TempDir(), "moved")
	if err := os.Rename(dir, moved); err != nil {
		t.Fatal(err)
	}
	linkDir(t, moved, dir)
	if commit(ctx, []string{"README.md"}, "") == nil {
		t.Fatal("committed in a worktree moved outside the managed directory")
	}
	if got := gittest.Git(t, moved, false, "rev-parse", "HEAD"); got != head {
		t.Fatalf("moved worktree advanced to %s", got)
	}
}

func TestEditSessionRefusesAWorktreesDirectoryReplacedByALink(t *testing.T) {
	t.Parallel()
	clone, _ := gittest.NewOriginClone(t)
	m, err := newWorktreeManager(clone, t.TempDir(), "o", "r", time.Now(), 1)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	dir, err := m.Prepare(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	gittest.Git(t, clone, false, "remote", "set-url", "origin", "https://github.com/o/r.git")
	base := gittest.Git(t, dir, false, "rev-parse", "HEAD")
	elsewhere := filepath.Join(t.TempDir(), "worktrees")
	other := filepath.Join(elsewhere, filepath.Base(dir))
	gittest.Git(t, clone, false, "worktree", "add", "-q", "--detach", other, base)
	gittest.Git(t, clone, false, "worktree", "remove", "--force", dir)
	if err := os.Remove(m.WorktreesDir()); err != nil {
		t.Fatal(err)
	}
	linkDir(t, elsewhere, m.WorktreesDir())
	session := m.EditSession("o/r", "work/issue-1-", "codex")
	session.Expect("", base)
	if _, _, err := session.Begin(ctx, dir); err == nil {
		t.Fatal("began an edit session behind a linked worktrees directory")
	}
	if ref := gittest.Git(t, other, false, "rev-parse", "--abbrev-ref", "HEAD"); ref != "HEAD" {
		t.Fatalf("created branch %q in the linked worktree", ref)
	}
}

func TestEditSessionRefusesACommitAfterTheWorktreesDirectoryMovedBehindALink(t *testing.T) {
	t.Parallel()
	clone, _ := gittest.NewOriginClone(t)
	m, err := newWorktreeManager(clone, t.TempDir(), "o", "r", time.Now(), 1)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	dir, err := m.Prepare(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	gittest.Git(t, clone, false, "remote", "set-url", "origin", "https://github.com/o/r.git")
	session := m.EditSession("o/r", "work/issue-1-", "codex")
	_, commit, err := session.Begin(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	gittest.WriteFile(t, dir, "README.md", "edited\n")
	head := gittest.Git(t, dir, false, "rev-parse", "HEAD")
	moved := filepath.Join(t.TempDir(), "worktrees")
	if err := os.Rename(m.WorktreesDir(), moved); err != nil {
		t.Fatal(err)
	}
	linkDir(t, moved, m.WorktreesDir())
	if commit(ctx, []string{"README.md"}, "") == nil {
		t.Fatal("committed in a worktrees directory moved behind a link")
	}
	movedDir := filepath.Join(moved, filepath.Base(dir))
	if got := gittest.Git(t, movedDir, false, "rev-parse", "HEAD"); got != head {
		t.Fatalf("moved worktree advanced to %s", got)
	}
	if _, err := session.ImplementationSnapshot(ctx, dir); err == nil {
		t.Fatal("took a retry snapshot of a worktree moved behind a link")
	}
}

func TestImplementationSnapshotRefusesAWorktreeMovedBehindALink(t *testing.T) {
	t.Parallel()
	clone, _ := gittest.NewOriginClone(t)
	m, err := newWorktreeManager(clone, t.TempDir(), "o", "r", time.Now(), 1)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	dir, err := m.Prepare(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	gittest.Git(t, clone, false, "remote", "set-url", "origin", "https://github.com/o/r.git")
	session := m.EditSession("o/r", "work/issue-1-", "codex")
	if _, _, err := session.Begin(ctx, dir); err != nil {
		t.Fatal(err)
	}
	if _, err := session.ImplementationSnapshot(ctx, dir); err != nil {
		t.Fatal(err)
	}
	moved := filepath.Join(t.TempDir(), "moved")
	if err := os.Rename(dir, moved); err != nil {
		t.Fatal(err)
	}
	linkDir(t, moved, dir)
	gittest.WriteFile(t, moved, "untracked.txt", "outside\n")
	if snapshot, err := session.ImplementationSnapshot(ctx, dir); err == nil {
		t.Fatalf("took a retry snapshot of a moved worktree: %+v", snapshot)
	}
}
