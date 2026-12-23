package git

import (
	"context"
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
