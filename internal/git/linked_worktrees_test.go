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
