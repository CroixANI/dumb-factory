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

func TestCanceledConflictPreparation(t *testing.T) {
	for _, kind := range []string{"untouched", "edited", "staged"} {
		t.Run(kind, func(t *testing.T) {
			f := gittest.NewTaskFixture(t)
			gittest.Git(t, f.Dir, false, "remote", "add", "origin", "https://github.com/o/r.git")
			gittest.Git(t, f.Dir, false, "checkout", "--detach")
			dir := t.TempDir()
			gittest.Git(t, f.Dir, false, "worktree", "add", dir, gittest.Branch)
			m, err := newWorktreeManager(f.Dir, t.TempDir(), "o", "r", time.Now(), 1)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			run := m.runGit
			m.runGit = func(call context.Context, path string, args ...string) (string, error) {
				out, err := run(call, path, args...)
				if ctx.Err() == nil && strings.Join(args, " ") == "ls-files -v --stage -z" && strings.Contains(out, "M 100644 ") {
					cancel()
					if kind != "untouched" {
						gittest.WriteFile(t, dir, f.Checklist, "keep this edit\n")
					}
					if kind == "staged" {
						gittest.Git(t, dir, false, "add", f.Checklist)
					}
				}
				return out, err
			}
			mc := MergeCheck{HeadSHA: f.Head, BaseSHA: f.Main, Conflict: true}
			if _, err := m.BeginConflict(ctx, dir, "o/r", gittest.Branch, "claude", mc); err == nil || ctx.Err() == nil {
				t.Fatalf("expected canceled preparation: %v", err)
			}
			if kind == "untouched" {
				if _, err := VerifyCheckout(context.Background(), dir, "o/r", gittest.Branch); err != nil {
					t.Fatal(err)
				}
				return
			}
			data, err := os.ReadFile(filepath.Join(dir, f.Checklist))
			if err != nil || string(data) != "keep this edit\n" {
				t.Fatalf("lost edit: %v", err)
			}
			if kind == "staged" && gittest.Git(t, dir, false, "show", ":"+f.Checklist) != "keep this edit" {
				t.Fatal("lost staged edit")
			}
		})
	}
}

func TestPublishedConflictCleanup(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"ignored output", "commit", "untouched", "edited", "read failure", "startup"} {
		t.Run(kind, func(t *testing.T) {
			f := gittest.NewTaskFixture(t)
			gittest.Git(t, f.Dir, false, "checkout", "main")
			gittest.Git(t, f.Dir, false, "remote", "add", "origin", f.Dir)
			m := newTestManager(t, f.Dir)
			ctx := context.Background()
			const name = "repair-pr-9"
			dir, head, err := m.PrepareBranch(ctx, name, gittest.Branch)
			if err != nil {
				t.Fatal(err)
			}
			gittest.Git(t, dir, false, "remote", "set-url", "origin", "https://github.com/o/r.git")
			injected := errors.New("injected Git failure")
			run := m.runGit
			m.runGit = func(ctx context.Context, path string, args ...string) (string, error) {
				if kind == "commit" && args[0] == "commit" {
					return "", injected
				}
				if kind == "read failure" && strings.Join(args, " ") == "rev-parse HEAD" {
					return "", injected
				}
				out, err := run(ctx, path, args...)
				if kind == "startup" && args[0] == "-c" {
					return out, injected
				}
				return out, err
			}
			merge, err := m.BeginConflict(ctx, dir, "o/r", gittest.Branch, "claude", MergeCheck{HeadSHA: head, BaseSHA: f.Main, Conflict: true})
			if kind == "startup" || kind == "read failure" {
				if !errors.Is(err, injected) || errors.Is(err, ErrUnsafeResolution) {
					t.Fatalf("unexpected failure: %v", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			switch kind {
			case "ignored output":
				gittest.WriteFile(t, f.Dir, ".git/info/exclude", "dist/\n")
				gittest.WriteFile(t, dir, "dist/output", "generated\n")
				gittest.WriteFile(t, dir, f.Checklist, "resolved\n")
				if _, err := merge.Commit(ctx); err != nil {
					t.Fatal(err)
				}
				gittest.Git(t, dir, false, "remote", "set-url", "origin", f.Dir)
			case "untouched":
				if err := merge.AbortUntouched(); err != nil {
					t.Fatal(err)
				}
			case "commit", "edited":
				gittest.WriteFile(t, dir, f.Checklist, "resolved\n")
				if kind == "commit" {
					if _, err := merge.Commit(ctx); !errors.Is(err, injected) {
						t.Fatalf("commit: %v", err)
					}
				} else if merge.AbortUntouched() == nil {
					t.Fatal("aborted edited merge")
				}
			}
			cleanupErr := m.CleanupNamed(name)
			closeErr := m.Close()
			if kind == "untouched" || kind == "startup" || kind == "ignored output" {
				if cleanupErr != nil || closeErr != nil {
					t.Fatalf("cleanup: %v close: %v", cleanupErr, closeErr)
				}
				if _, err := os.Stat(dir); !os.IsNotExist(err) {
					t.Fatalf("checkout remains: %v", err)
				}
				if kind == "ignored output" {
					next := newTestManager(t, f.Dir)
					if _, _, err := next.PrepareBranch(ctx, name, gittest.Branch); err != nil {
						t.Fatal(err)
					}
					if err := next.CleanupNamed(name); err != nil {
						t.Fatal(err)
					}
					if err := next.Close(); err != nil {
						t.Fatal(err)
					}
				}
				return
			}
			if cleanupErr == nil || closeErr == nil {
				t.Fatalf("cleanup: %v close: %v", cleanupErr, closeErr)
			}
			data, err := os.ReadFile(filepath.Join(dir, f.Checklist))
			if err != nil || kind != "read failure" && string(data) != "resolved\n" {
				t.Fatalf("lost edits: %v", err)
			}
		})
	}
}

func TestConflictCommitRefusesAWorktreeMovedBehindALink(t *testing.T) {
	t.Parallel()
	_, merge, f, dir := beginTestConflict(t, true)
	gittest.WriteFile(t, dir, f.Checklist, "resolved\n")
	head := gittest.Git(t, dir, false, "rev-parse", "HEAD")
	moved := filepath.Join(t.TempDir(), "moved")
	if err := os.Rename(dir, moved); err != nil {
		t.Fatal(err)
	}
	linkDir(t, moved, dir)
	if _, err := merge.Commit(context.Background()); !errors.Is(err, ErrUnsafeResolution) {
		t.Fatalf("commit in a moved merge worktree = %v", err)
	}
	if got := gittest.Git(t, moved, false, "rev-parse", "HEAD"); got != head {
		t.Fatalf("moved merge worktree advanced to %s", got)
	}
}
