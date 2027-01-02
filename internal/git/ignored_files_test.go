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

const ignoredDependency = "node_modules/left-pad/index.js"

type unrelatedEdit struct {
	name string
	make func(t *testing.T, dir string)
	file string
}

func unrelatedEdits(tracked string) []unrelatedEdit {
	return []unrelatedEdit{
		{"modified", func(t *testing.T, dir string) { writeTestFile(t, dir, tracked, "modified\n") }, tracked},
		{"staged", func(t *testing.T, dir string) {
			writeTestFile(t, dir, tracked, "staged\n")
			runGit(t, dir, "add", tracked)
		}, tracked},
		{"untracked", func(t *testing.T, dir string) { writeTestFile(t, dir, "notes.txt", "draft\n") }, "notes.txt"},
	}
}

func leaveIgnoredDependency(t *testing.T, common, dir string) {
	t.Helper()
	writeTestFile(t, common, ".git/info/exclude", "node_modules/\n")
	writeTestFile(t, dir, ignoredDependency, "module.exports = 1\n")
}

func TestCheckerAcceptsIgnoredFilesOnlyWhenAsked(t *testing.T) {
	t.Parallel()
	for _, accept := range []bool{false, true} {
		dir, _ := gittest.NewOriginClone(t)
		leaveIgnoredDependency(t, dir, dir)
		reason, err := NewChecker(nil).AcceptingIgnoredFiles(accept).UncommittedWork(context.Background(), dir)
		if err != nil || (reason == "") != accept {
			t.Fatalf("accept %t: reason = %q, err = %v", accept, reason, err)
		}
	}
	for _, edit := range unrelatedEdits("README.md") {
		t.Run(edit.name, func(t *testing.T) {
			dir, _ := gittest.NewOriginClone(t)
			leaveIgnoredDependency(t, dir, dir)
			edit.make(t, dir)
			reason, err := NewChecker(nil).AcceptingIgnoredFiles(true).UncommittedWork(context.Background(), dir)
			if err != nil || reason == "" {
				t.Fatalf("reason = %q, err = %v, want uncommitted work", reason, err)
			}
		})
	}
}

func TestVerifiedBranchCheckoutAcceptsIgnoredFilesWithDeclaredCommands(t *testing.T) {
	t.Parallel()
	for _, accept := range []bool{false, true} {
		f := newVerifiedFixture(t)
		f.m.AcceptIgnoredFiles(accept)
		b := mustPrepare(t, f.m, "fix-pr-9", repairBranch, f.head)
		leaveIgnoredDependency(t, f.clone, b.Path())
		err := b.verifyLocked(context.Background(), f.head)
		if accept && err != nil {
			t.Fatalf("verify with declared commands: %v", err)
		}
		if !accept && !errors.Is(err, ErrCheckoutMismatch) {
			t.Fatalf("verify without declared commands = %v, want a mismatch", err)
		}
		_ = os.RemoveAll(filepath.Join(b.Path(), "node_modules"))
		releaseQuietly(b)
	}
}

func TestReleaseRemovesIgnoredFilesWithDeclaredCommands(t *testing.T) {
	t.Parallel()
	f := newVerifiedFixture(t)
	f.m.AcceptIgnoredFiles(true)
	b := mustPrepare(t, f.m, "fix-pr-9", repairBranch, f.head)
	leaveIgnoredDependency(t, f.clone, b.Path())
	if ref, err := b.Release(); err != nil || ref != "" {
		t.Fatalf("Release = %q, %v", ref, err)
	}
	assertNoPath(t, b.Path())
	if listsWorktree(t, f.clone, b.Path()) {
		t.Error("the worktree is still registered")
	}
}

func TestReleaseRetainsIgnoredFilesWithoutDeclaredCommands(t *testing.T) {
	t.Parallel()
	f := newVerifiedFixture(t)
	b := mustPrepare(t, f.m, "fix-pr-9", repairBranch, f.head)
	leaveIgnoredDependency(t, f.clone, b.Path())
	_, err := b.Release()
	_ = retainedOf(t, err)
	if got := readTestFile(t, b.Path(), ignoredDependency); got != "module.exports = 1\n" {
		t.Fatalf("ignored file = %q", got)
	}
	_ = os.RemoveAll(filepath.Join(b.Path(), "node_modules"))
	if _, err := b.Release(); err != nil {
		t.Fatal(err)
	}
}

func TestReleaseRetainsUnrelatedEditsNextToIgnoredFiles(t *testing.T) {
	t.Parallel()
	for _, edit := range unrelatedEdits(tasksFile) {
		t.Run(edit.name, func(t *testing.T) {
			f := newVerifiedFixture(t)
			f.m.AcceptIgnoredFiles(true)
			b := mustPrepare(t, f.m, "fix-pr-9", repairBranch, f.head)
			leaveIgnoredDependency(t, f.clone, b.Path())
			edit.make(t, b.Path())
			_, err := b.Release()
			_ = retainedOf(t, err)
			for _, rel := range []string{edit.file, ignoredDependency} {
				if _, err := os.Stat(filepath.Join(b.Path(), rel)); err != nil {
					t.Errorf("%s lost: %v", rel, err)
				}
			}
			if err := f.m.Close(); !errors.Is(err, ErrWorktreeRetained) {
				t.Errorf("Close = %v, want retention", err)
			}
		})
	}
}

func newCoderSessionFixture(t *testing.T, accept bool) (*WorktreeManager, string, string) {
	t.Helper()
	clone, _ := gittest.NewOriginClone(t)
	m, err := newWorktreeManager(clone, t.TempDir(), "o", "r", time.Now(), 1)
	if err != nil {
		t.Fatal(err)
	}
	m.AcceptIgnoredFiles(accept)
	dir, err := m.Prepare(context.Background(), 1)
	if err != nil {
		t.Fatal(err)
	}
	gittest.Git(t, clone, false, "remote", "set-url", "origin", "https://github.com/o/r.git")
	if _, _, err := m.CleanEditSession("o/r", "work/issue-1-", "agy").Begin(context.Background(), dir); err != nil {
		t.Fatal(err)
	}
	leaveIgnoredDependency(t, clone, dir)
	return m, clone, dir
}

func TestCoderSessionContinuesOverIgnoredFilesWithDeclaredCommands(t *testing.T) {
	t.Parallel()
	m, _, dir := newCoderSessionFixture(t, true)
	if _, _, err := m.CleanEditSession("o/r", "", "agy").Begin(context.Background(), dir); err != nil {
		t.Fatalf("next turn over ignored files: %v", err)
	}
	if err := m.Cleanup(1); err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	assertNoPath(t, dir)
}

func TestCoderSessionRefusesIgnoredFilesWithoutDeclaredCommands(t *testing.T) {
	t.Parallel()
	m, _, dir := newCoderSessionFixture(t, false)
	if _, _, err := m.CleanEditSession("o/r", "", "agy").Begin(context.Background(), dir); err == nil {
		t.Fatal("admitted a new turn over ignored files")
	}
	if m.Cleanup(1) == nil {
		t.Fatal("released a checkout with ignored files")
	}
	if got := readTestFile(t, dir, ignoredDependency); got != "module.exports = 1\n" {
		t.Fatalf("ignored file = %q", got)
	}
}

func TestCoderSessionRetainsUnrelatedEditsNextToIgnoredFiles(t *testing.T) {
	t.Parallel()
	for _, edit := range unrelatedEdits("README.md") {
		t.Run(edit.name, func(t *testing.T) {
			m, _, dir := newCoderSessionFixture(t, true)
			edit.make(t, dir)
			if _, _, err := m.CleanEditSession("o/r", "", "agy").Begin(context.Background(), dir); err == nil {
				t.Fatal("admitted a new turn over unrelated edits")
			}
			if m.Cleanup(1) == nil {
				t.Fatal("released a checkout with unrelated edits")
			}
			if _, err := os.Stat(filepath.Join(dir, edit.file)); err != nil {
				t.Fatalf("%s lost: %v", edit.file, err)
			}
		})
	}
}

func beginTestConflict(t *testing.T, accept bool) (*WorktreeManager, *ConflictMerge, gittest.TaskFixture, string) {
	t.Helper()
	f := gittest.NewTaskFixture(t)
	gittest.Git(t, f.Dir, false, "checkout", "main")
	gittest.Git(t, f.Dir, false, "remote", "add", "origin", f.Dir)
	m := newTestManager(t, f.Dir)
	m.AcceptIgnoredFiles(accept)
	ctx := context.Background()
	dir, head, err := m.PrepareBranch(ctx, "repair-pr-9", gittest.Branch)
	if err != nil {
		t.Fatal(err)
	}
	gittest.Git(t, dir, false, "remote", "set-url", "origin", "https://github.com/o/r.git")
	merge, err := m.BeginConflict(ctx, dir, "o/r", gittest.Branch, "claude", MergeCheck{HeadSHA: head, BaseSHA: f.Main, Conflict: true})
	if err != nil {
		t.Fatal(err)
	}
	leaveIgnoredDependency(t, f.Dir, dir)
	return m, merge, f, dir
}

func TestAbortUntouchedMergeAcceptsIgnoredFilesWithDeclaredCommands(t *testing.T) {
	t.Parallel()
	m, merge, _, dir := beginTestConflict(t, true)
	if err := merge.AbortUntouched(); err != nil {
		t.Fatalf("AbortUntouched: %v", err)
	}
	if err := m.CleanupNamed("repair-pr-9"); err != nil {
		t.Fatalf("CleanupNamed: %v", err)
	}
	assertNoPath(t, dir)
}

func TestAbortUntouchedMergeRefusesIgnoredFilesWithoutDeclaredCommands(t *testing.T) {
	t.Parallel()
	_, merge, _, dir := beginTestConflict(t, false)
	if err := merge.AbortUntouched(); err == nil {
		t.Fatal("aborted a merge next to ignored files")
	}
	if got := readTestFile(t, dir, ignoredDependency); got != "module.exports = 1\n" {
		t.Fatalf("ignored file = %q", got)
	}
}

func TestAbortUntouchedMergeKeepsUnrelatedEditsNextToIgnoredFiles(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"modified", "staged", "untracked"} {
		t.Run(name, func(t *testing.T) {
			_, merge, f, dir := beginTestConflict(t, true)
			file := f.Checklist
			switch name {
			case "modified":
				writeTestFile(t, dir, file, "resolved\n")
			case "staged":
				writeTestFile(t, dir, file, "resolved\n")
				runGit(t, dir, "add", file)
			case "untracked":
				file = "notes.txt"
				writeTestFile(t, dir, file, "draft\n")
			}
			if err := merge.AbortUntouched(); err == nil {
				t.Fatal("aborted a merge with unrelated edits")
			}
			if _, err := os.Stat(filepath.Join(dir, file)); err != nil {
				t.Fatalf("%s lost: %v", file, err)
			}
		})
	}
}
