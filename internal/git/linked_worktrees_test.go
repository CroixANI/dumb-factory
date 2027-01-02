package git_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"dumb-factory/internal/git"
	"dumb-factory/internal/git/gittest"
)

func TestLinkedWorktrees(t *testing.T) {
	t.Parallel()
	gittest.Isolate(t)
	root := t.TempDir()
	main := filepath.Join(root, "main")
	if err := os.Mkdir(main, 0o750); err != nil {
		t.Fatal(err)
	}
	gittest.Git(t, main, false, "init", "-q", "-b", "main")
	gittest.WriteFile(t, main, "README.md", "hello\n")
	gittest.CommitAll(t, main, "initial")

	ctx := context.Background()
	if got, err := git.LinkedWorktrees(ctx, main); err != nil || len(got) != 0 {
		t.Fatalf("LinkedWorktrees without links = %q, %v", got, err)
	}

	nested := filepath.Join(main, "nested")
	task := filepath.Join(root, "tasks", "issue-1")
	gittest.Git(t, main, false, "worktree", "add", "-q", "-b", "nested", nested)
	gittest.Git(t, main, false, "worktree", "add", "-q", "--detach", task)
	for _, dir := range []string{main, nested, task} {
		got, err := git.LinkedWorktrees(ctx, dir)
		if err != nil {
			t.Fatalf("LinkedWorktrees(%s): %v", dir, err)
		}
		if len(got) != 2 || !slices.ContainsFunc(got, sameDir(t, nested)) || !slices.ContainsFunc(got, sameDir(t, task)) {
			t.Errorf("LinkedWorktrees(%s) = %q, want %s and %s", dir, got, nested, task)
		}
	}
}

func TestLinkedWorktreesOutsideRepository(t *testing.T) {
	gittest.Isolate(t)
	t.Setenv("GIT_CEILING_DIRECTORIES", t.TempDir())
	dir := filepath.Join(os.Getenv("GIT_CEILING_DIRECTORIES"), "plain")
	if err := os.Mkdir(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	if got, err := git.LinkedWorktrees(context.Background(), dir); err == nil || got != nil {
		t.Fatalf("LinkedWorktrees outside a repository = %q, %v", got, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := git.LinkedWorktrees(ctx, dir); !errors.Is(err, context.Canceled) {
		t.Fatalf("LinkedWorktrees with a canceled context = %v", err)
	}
}

func sameDir(t *testing.T, want string) func(string) bool {
	t.Helper()
	wantInfo, err := os.Stat(want)
	if err != nil {
		t.Fatal(err)
	}
	return func(got string) bool {
		info, err := os.Stat(got)
		return err == nil && os.SameFile(info, wantInfo)
	}
}

func TestInLinkedWorktree(t *testing.T) {
	t.Parallel()
	gittest.Isolate(t)
	root := t.TempDir()
	main := filepath.Join(root, "main")
	gittest.WriteFile(t, main, "config.json", "{}\n")
	gittest.Git(t, main, false, "init", "-q", "-b", "main")
	gittest.CommitAll(t, main, "initial")
	task := filepath.Join(main, "tasks", "issue-1")
	gittest.Git(t, main, false, "worktree", "add", "-q", "--detach", task)
	inner := filepath.Join(task, "inner")
	gittest.WriteFile(t, inner, "config.json", "{}\n")
	gittest.Git(t, inner, false, "init", "-q")
	separate := filepath.Join(root, "separate")
	gittest.WriteFile(t, separate, "config.json", "{}\n")
	gittest.Git(t, separate, false, "init", "-q", "--separate-git-dir", filepath.Join(root, "separate.git"))
	gittest.WriteFile(t, root, "plain/config.json", "{}\n")

	ctx := context.Background()
	for dir, want := range map[string]bool{main: false, separate: false, filepath.Join(root, "plain"): false, task: true, inner: true} {
		if got, err := git.InLinkedWorktree(ctx, filepath.Join(dir, "config.json")); err != nil || got != want {
			t.Errorf("InLinkedWorktree(%s) = %t, %v, want %t", dir, got, err, want)
		}
	}

	gittest.WriteFile(t, root, "broken/config.json", "{}\n")
	gittest.WriteFile(t, root, "broken/.git", "gitdir: "+filepath.Join(root, "absent")+"\n")
	if _, err := git.InLinkedWorktree(ctx, filepath.Join(root, "broken", "config.json")); err == nil {
		t.Error("accepted a worktree that Git cannot inspect")
	}
}
