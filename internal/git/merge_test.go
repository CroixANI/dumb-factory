package git

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"dumb-factory/internal/git/gittest"
)

func TestCheckMergeAdjacentTaskCompletionsConflict(t *testing.T) {
	f := gittest.NewTaskFixture(t)
	mc, err := CheckMerge(context.Background(), f.Dir, "refs/heads/"+gittest.Branch)
	if err != nil {
		t.Fatal(err)
	}
	if !mc.Conflict || mc.BaseSHA != f.Main || mc.HeadSHA != f.Head {
		t.Fatalf("check = %+v, want conflict of %s into %s", mc, f.Head, f.Main)
	}
	// The check is non-mutating: index, worktree and refs are unchanged.
	if st := gittest.Git(t, f.Dir, false, "status", "--porcelain"); st != "" {
		t.Fatalf("merge check changed the worktree: %q", st)
	}
	if h := gittest.Git(t, f.Dir, false, "rev-parse", "HEAD"); h != f.Head {
		t.Fatalf("HEAD moved to %s", h)
	}
}

func TestCheckMergeCleanBehindIsNotAConflict(t *testing.T) {
	f := gittest.NewTaskFixture(t)
	// Point origin/main at a commit that only touches another file.
	gittest.Git(t, f.Dir, false, "checkout", "-q", "-b", "other", f.Base)
	gittest.WriteFile(t, f.Dir, "README.md", "hello again\n")
	behind := gittest.CommitAll(t, f.Dir, "docs")
	gittest.Git(t, f.Dir, false, "update-ref", gittest.OriginMainRef, behind)
	gittest.Git(t, f.Dir, false, "checkout", "-q", gittest.Branch)

	mc, err := CheckMerge(context.Background(), f.Dir, f.Head)
	if err != nil {
		t.Fatal(err)
	}
	if mc.Conflict {
		t.Fatalf("clean branch behind main reported as conflict: %+v", mc)
	}
}

func TestCheckMergeFailureIsNotAConflict(t *testing.T) {
	f := gittest.NewTaskFixture(t)
	_, err := CheckMerge(context.Background(), f.Dir, "refs/heads/does-not-exist")
	if !errors.Is(err, ErrMergeCheck) {
		t.Fatalf("err = %v, want ErrMergeCheck", err)
	}
	gittest.Git(t, f.Dir, false, "update-ref", "-d", gittest.OriginMainRef)
	if _, err := CheckMerge(context.Background(), f.Dir, f.Head); !errors.Is(err, ErrMergeCheck) {
		t.Fatalf("missing origin/main: err = %v, want ErrMergeCheck", err)
	}
}

func TestCheckMergeCanceled(t *testing.T) {
	f := gittest.NewTaskFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := CheckMerge(ctx, f.Dir, f.Head); !errors.Is(err, ErrMergeCheck) {
		t.Fatalf("err = %v, want ErrMergeCheck", err)
	}
}

func TestIsCommitID(t *testing.T) {
	for sha, want := range map[string]bool{
		strings.Repeat("a", 40): true,
		strings.Repeat("0", 64): true,
		strings.Repeat("A", 40): false,
		strings.Repeat("a", 39): false,
		"":                      false,
		"refs/heads/main":       false,
	} {
		if got := IsCommitID(sha); got != want {
			t.Errorf("IsCommitID(%q) = %v, want %v", sha, got, want)
		}
	}
}

func TestResolveCommitAndIsAncestor(t *testing.T) {
	f := gittest.NewTaskFixture(t)
	c := NewChecker(nil)
	ctx := context.Background()
	got, err := c.ResolveCommit(ctx, f.Dir, "refs/heads/"+gittest.Branch)
	if err != nil || got != f.Head {
		t.Fatalf("ResolveCommit = %q, %v; want %s", got, err, f.Head)
	}
	if _, err := c.ResolveCommit(ctx, f.Dir, "refs/heads/does-not-exist"); err == nil {
		t.Fatal("missing ref resolved")
	}
	for _, tc := range []struct {
		name, ancestor, descendant string
		want                       bool
	}{
		{"base of head", f.Base, f.Head, true},
		{"same commit", f.Head, f.Head, true},
		{"diverged", f.Main, f.Head, false},
	} {
		ok, err := c.IsAncestor(ctx, f.Dir, tc.ancestor, tc.descendant)
		if err != nil || ok != tc.want {
			t.Errorf("%s: IsAncestor = %v, %v; want %v", tc.name, ok, err, tc.want)
		}
	}
	if _, err := c.IsAncestor(ctx, f.Dir, "not-a-commit", f.Head); err == nil {
		t.Fatal("invalid revision reported as a plain non-ancestor")
	}
}

// TestCheckersAreIndependent runs Checkers with different fake runners at
// once: nothing is shared, so each sees only its own scripted result.
func TestCheckersAreIndependent(t *testing.T) {
	sha := strings.Repeat("a", 40)
	fake := func(mergeTreeErr error) Runner {
		return func(_ context.Context, _ string, args ...string) (string, error) {
			if args[0] == "merge-tree" {
				return "", mergeTreeErr
			}
			return sha + "\n", nil
		}
	}
	boom := errors.New("boom")
	var wg sync.WaitGroup
	for name, mergeTreeErr := range map[string]error{"clean": nil, "failure": boom} {
		wg.Add(1)
		go func(name string, mergeTreeErr error) {
			defer wg.Done()
			mc, err := NewChecker(fake(mergeTreeErr)).CheckMerge(context.Background(), "dir", "head")
			if mergeTreeErr != nil {
				if !errors.Is(err, ErrMergeCheck) || !errors.Is(err, boom) {
					t.Errorf("%s: err = %v, want ErrMergeCheck wrapping the runner error", name, err)
				}
				return
			}
			if err != nil || mc.Conflict || mc.BaseSHA != sha || mc.HeadSHA != sha {
				t.Errorf("%s: check = %+v, %v; want a clean result", name, mc, err)
			}
		}(name, mergeTreeErr)
	}
	wg.Wait()
}
