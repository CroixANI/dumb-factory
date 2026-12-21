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

func TestHostCommit(t *testing.T) {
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
	branch, commit, err := m.BeginEdits(ctx, dir, "o/r", "work/issue-1-")
	if err != nil || !strings.HasPrefix(branch, "work/issue-1-") {
		t.Fatalf("begin %q: %v", branch, err)
	}
	gittest.WriteFile(t, dir, "README.md", "edited\n")
	gittest.WriteFile(t, dir, "new file", "new\n")
	for _, files := range [][]string{nil, {"README.md"}, {"new file", "new file"}, {"../escape"}, {".env"}, {"file.key"}, {".git/config"}, {"*"}} {
		if commit(ctx, files) == nil {
			t.Fatalf("accepted %v", files)
		}
	}
	if git("rev-parse", "HEAD") != base || git("diff", "--cached", "--name-only") != "" {
		t.Fatal("unexpected changes")
	}
	if err := commit(ctx, []string{"README.md", "new file"}); err != nil {
		t.Fatal(err)
	}
	if git("rev-parse", "HEAD^") != base || git("status", "--porcelain") != "" {
		t.Fatal("incorrect commit")
	}
	if commit(ctx, []string{"README.md"}) == nil {
		t.Fatal("replayed commit")
	}
	fixBranch, fix, err := m.BeginEdits(ctx, dir, "o/r", "")
	if err != nil || fixBranch != branch {
		t.Fatalf("fix %q: %v", fixBranch, err)
	}
	if err = os.Remove(filepath.Join(dir, "new file")); err != nil {
		t.Fatal(err)
	}
	if err = fix(ctx, []string{"new file"}); err != nil {
		t.Fatal(err)
	}
	_, stale, err := m.BeginEdits(ctx, dir, "o/r", "")
	if err != nil {
		t.Fatal(err)
	}
	git("switch", "-c", "other")
	gittest.WriteFile(t, dir, "README.md", "unrelated\n")
	if stale(ctx, []string{"README.md"}) == nil {
		t.Fatal("committed on wrong branch")
	}

	if m.Cleanup(1) == nil || m.Close() == nil {
		t.Fatal("cleanup accepted dirty edits")
	}
	if data, err := os.ReadFile(filepath.Join(dir, "README.md")); err != nil || string(data) != "unrelated\n" {
		t.Fatalf("edits lost: %v", err)
	}
}
