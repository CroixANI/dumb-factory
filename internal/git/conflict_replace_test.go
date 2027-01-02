package git

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"dumb-factory/internal/git/gittest"
)

type replaceFixture struct {
	gittest.TaskFixture
	dir string
	m   *WorktreeManager
	mc  MergeCheck
}

func newReplaceFixture(t *testing.T) *replaceFixture {
	t.Helper()
	f := gittest.NewTaskFixture(t)
	gittest.Git(t, f.Dir, false, "remote", "add", "origin", "https://github.com/o/r.git")
	gittest.Git(t, f.Dir, false, "checkout", "--detach")
	dir := t.TempDir()
	gittest.Git(t, f.Dir, false, "worktree", "add", dir, gittest.Branch)
	m, err := newWorktreeManager(f.Dir, t.TempDir(), "o", "r", time.Now(), 1)
	if err != nil {
		t.Fatal(err)
	}
	return &replaceFixture{TaskFixture: f, dir: dir, m: m, mc: MergeCheck{HeadSHA: f.Head, BaseSHA: f.Main, Conflict: true}}
}

func (f *replaceFixture) read(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(f.dir, path))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func (f *replaceFixture) resolve(t *testing.T, feature string) string {
	t.Helper()
	merge, err := f.m.BeginConflict(context.Background(), f.dir, "o/r", gittest.Branch, "claude", f.mc)
	if err != nil {
		t.Fatal(err)
	}
	gittest.WriteFile(t, f.dir, f.Checklist, gittest.Tasks("3.5", "3.6"))
	gittest.WriteFile(t, f.dir, "feature.go", feature)
	head, err := merge.Commit(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return head
}

func TestReplaceConflictRestoresTheRejectedResolution(t *testing.T) {
	t.Parallel()
	f := newReplaceFixture(t)
	rejected := f.resolve(t, "package demo\n\nvar broken = 1\n")
	merge, err := f.m.ReplaceConflict(context.Background(), f.dir, "o/r", gittest.Branch, "claude", f.mc, rejected)
	if err != nil {
		t.Fatal(err)
	}
	if got := gittest.Git(t, f.dir, false, "rev-parse", "HEAD"); got != f.Head {
		t.Fatalf("HEAD = %s, want the original head %s", got, f.Head)
	}
	if got := gittest.Git(t, f.dir, false, "rev-parse", "MERGE_HEAD"); got != f.Main {
		t.Fatalf("MERGE_HEAD = %s, want the pinned base %s", got, f.Main)
	}
	if got := gittest.Git(t, f.dir, false, "ls-files", "--unmerged"); got == "" {
		t.Fatal("the restarted merge has no unmerged paths in the index")
	}
	if got := f.read(t, f.Checklist); got != gittest.Tasks("3.5", "3.6") {
		t.Fatalf("restored checklist = %q", got)
	}
	if got := f.read(t, "feature.go"); got != "package demo\n\nvar broken = 1\n" {
		t.Fatalf("restored adjusted file = %q", got)
	}
	gittest.WriteFile(t, f.dir, "feature.go", "package demo\n\nvar fixed = 1\n")
	head, err := merge.Commit(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if head == rejected {
		t.Fatal("the replacement reused the rejected merge")
	}
	if got := gittest.Git(t, f.dir, false, "show", "-s", "--format=%P", head); got != f.Head+" "+f.Main {
		t.Fatalf("parents = %q, want the original head and the pinned base", got)
	}
	if !f.m.replacedMergeLocked(f.dir, rejected) || f.m.replacedMergeLocked(f.dir, head) {
		t.Fatal("only the rejected merge counts as replaced")
	}
}

func TestReplaceConflictAppliesTheMergeLimitsAgain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		edit func(t *testing.T, f *replaceFixture)
	}{
		{"edit outside the accepted set", func(t *testing.T, f *replaceFixture) {
			gittest.WriteFile(t, f.dir, "README.md", "changed\n")
		}},
		{"file added", func(t *testing.T, f *replaceFixture) {
			gittest.WriteFile(t, f.dir, "extra.go", "package demo\n")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newReplaceFixture(t)
			rejected := f.resolve(t, "package demo\n\nvar broken = 1\n")
			merge, err := f.m.ReplaceConflict(context.Background(), f.dir, "o/r", gittest.Branch, "claude", f.mc, rejected)
			if err != nil {
				t.Fatal(err)
			}
			tc.edit(t, f)
			if _, err := merge.Commit(context.Background()); !errors.Is(err, ErrUnsafeResolution) {
				t.Fatalf("Commit = %v, want rejected edits", err)
			}
			if got := gittest.Git(t, f.dir, false, "rev-parse", "HEAD"); got != f.Head {
				t.Fatalf("HEAD = %s after a refused replacement", got)
			}
		})
	}
}

func TestReplaceConflictRefusesAnUnexpectedCheckout(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		prepare func(t *testing.T, f *replaceFixture, rejected string) string
	}{
		{"head moved", func(t *testing.T, f *replaceFixture, rejected string) string {
			gittest.Git(t, f.dir, false, "commit", "-q", "--allow-empty", "-m", "moved")
			return rejected
		}},
		{"not the merge", func(t *testing.T, f *replaceFixture, _ string) string {
			gittest.Git(t, f.dir, false, "reset", "-q", "--hard", f.Head)
			return f.Head
		}},
		{"uncommitted edit", func(t *testing.T, f *replaceFixture, rejected string) string {
			gittest.WriteFile(t, f.dir, "notes.txt", "draft\n")
			return rejected
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newReplaceFixture(t)
			rejected := f.resolve(t, "package demo\n\nvar broken = 1\n")
			target := tc.prepare(t, f, rejected)
			before := gittest.Git(t, f.dir, false, "rev-parse", "HEAD")
			if _, err := f.m.ReplaceConflict(context.Background(), f.dir, "o/r", gittest.Branch, "claude", f.mc, target); err == nil {
				t.Fatal("ReplaceConflict accepted an unexpected checkout")
			}
			if got := gittest.Git(t, f.dir, false, "rev-parse", "HEAD"); got != before {
				t.Fatalf("HEAD moved from %s to %s", before, got)
			}
			if f.m.replacedMergeLocked(f.dir, target) {
				t.Fatal("a refused replacement was recorded")
			}
		})
	}
}
