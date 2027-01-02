package git

import (
	"context"
	"os"
	"strings"
	"testing"
)

type detachedFixFixture struct {
	verifiedFixture
	fix, ref string
}

func newDetachedFixFixture(t *testing.T) detachedFixFixture {
	t.Helper()
	f := newVerifiedFixture(t)
	runGit(t, f.clone, "fetch", "-q", "origin")
	runGit(t, f.clone, "switch", "-q", "-c", repairBranch, "origin/"+repairBranch)
	fix := commitIn(t, f.clone, "fix.txt", "fix\n")
	runGit(t, f.clone, "switch", "-q", "main")
	ref := "refs/dumb-factory/preserved/resume-fix-" + fix
	runGit(t, f.clone, "update-ref", ref, fix)
	runGit(t, f.clone, "remote", "set-url", "origin", "https://github.com/o/r.git")
	return detachedFixFixture{verifiedFixture: f, fix: fix, ref: ref}
}

func TestPrepareDetachedLeavesTheBranchFreeForDispatch(t *testing.T) {
	t.Parallel()
	f := newDetachedFixFixture(t)
	ctx := context.Background()
	path, err := f.m.PrepareDetached(ctx, "resume-pr-9-checks", strings.ToUpper(f.fix))
	if err != nil {
		t.Fatalf("PrepareDetached: %v", err)
	}
	if path != f.m.NamedWorktreePath("resume-pr-9-checks") {
		t.Fatalf("path = %s, want the named worktree", path)
	}
	if got := runGit(t, path, "rev-parse", "HEAD"); got != f.fix {
		t.Fatalf("HEAD = %s, want the fix %s", got, f.fix)
	}
	if err := f.m.VerifyDetachedWorktree(ctx, path, "o/r", f.fix); err != nil {
		t.Fatalf("VerifyDetachedWorktree at the fix: %v", err)
	}
	plan, err := f.m.PreparePreservedFixPush(ctx, NewChecker(nil), "o/r", repairBranch, f.head, f.fix, f.ref)
	if err != nil {
		t.Fatalf("the detached worktree blocks the preserved fix push: %v", err)
	}
	if err := plan.VerifyLocal(ctx); err != nil {
		t.Fatalf("VerifyLocal with the detached worktree: %v", err)
	}
	if err := f.m.CleanupNamed("resume-pr-9-checks"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("detached worktree left at %s: %v", path, err)
	}
	if got := refSHA(t, f.clone, f.ref); got != f.fix {
		t.Fatalf("preserved ref = %s, want %s", got, f.fix)
	}
	if got := refSHA(t, f.clone, "refs/heads/"+repairBranch); got != f.fix {
		t.Fatalf("branch = %s, want %s", got, f.fix)
	}
}

func TestVerifyDetachedWorktreeAcceptsOnlyTheExactCommit(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(t *testing.T, f detachedFixFixture, path string) string
		want   string
	}{
		{"reviewed head", func(_ *testing.T, f detachedFixFixture, _ string) string { return f.head }, "want exact commit"},
		{"moved checkout", func(t *testing.T, f detachedFixFixture, path string) string {
			runGit(t, path, "checkout", "-q", "--detach", f.head)
			return f.fix
		}, "want exact commit"},
		{"branch checked out", func(t *testing.T, f detachedFixFixture, path string) string {
			runGit(t, path, "checkout", "-q", "-b", "other-branch")
			return f.fix
		}, "want a detached HEAD"},
		{"uncommitted edit", func(t *testing.T, f detachedFixFixture, path string) string {
			writeTestFile(t, path, "fix.txt", "changed\n")
			return f.fix
		}, "holds"},
		{"unregistered path", func(t *testing.T, f detachedFixFixture, _ string) string {
			if err := f.m.CleanupNamed("resume-pr-9-checks"); err != nil {
				t.Fatal(err)
			}
			return f.fix
		}, "not a registered worktree"},
		{"short commit", func(_ *testing.T, f detachedFixFixture, _ string) string { return f.fix[:12] }, "invalid expected commit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDetachedFixFixture(t)
			path, err := f.m.PrepareDetached(context.Background(), "resume-pr-9-checks", f.fix)
			if err != nil {
				t.Fatal(err)
			}
			want := tc.change(t, f, path)
			err = f.m.VerifyDetachedWorktree(context.Background(), path, "o/r", want)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("VerifyDetachedWorktree = %v, want an error with %q", err, tc.want)
			}
		})
	}
}

func TestPrepareDetachedRefusesAnInvalidRequest(t *testing.T) {
	t.Parallel()
	f := newDetachedFixFixture(t)
	for _, tc := range []struct{ name, worktree, commit string }{
		{"empty name", " ", f.fix},
		{"short commit", "checks", f.fix[:12]},
		{"ref name", "checks", "main"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := f.m.PrepareDetached(context.Background(), tc.worktree, tc.commit); err == nil {
				t.Fatal("PrepareDetached accepted an invalid request")
			}
		})
	}
}
