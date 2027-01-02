package git

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const verifiedBranch = "feat/issue-12-x"

func prepareVerifiableBranch(t *testing.T) (*WorktreeManager, string, string, string) {
	t.Helper()
	isolateGit(t)
	clone, remote := newRepoWithRemote(t)
	head := pushBranchFile(t, remote, verifiedBranch, "feature.txt", "feature\n")
	m := newTestManager(t, clone)
	dir, got, err := m.PrepareBranch(context.Background(), "repair-pr-12", verifiedBranch)
	if err != nil {
		t.Fatalf("PrepareBranch: %v", err)
	}
	if got != head {
		t.Fatalf("PrepareBranch head = %s, want %s", got, head)
	}
	runGit(t, clone, "remote", "set-url", "origin", "https://github.com/"+issueWorktreeRepo+".git")
	return m, clone, dir, head
}

func TestVerifyBranchWorktreeAcceptsThePreparedCheckout(t *testing.T) {
	t.Parallel()
	m, _, dir, head := prepareVerifiableBranch(t)
	if err := m.VerifyBranchWorktree(context.Background(), dir, issueWorktreeRepo, verifiedBranch, head); err != nil {
		t.Fatalf("VerifyBranchWorktree: %v", err)
	}
	if err := m.VerifyBranchWorktree(context.Background(), dir, "ACME/Widgets", verifiedBranch, strings.ToUpper(head)); err != nil {
		t.Fatalf("VerifyBranchWorktree with another letter case: %v", err)
	}
}

func TestVerifyBranchWorktreeAcceptsIgnoredFilesOnlyWhenAllowed(t *testing.T) {
	t.Parallel()
	m, clone, dir, head := prepareVerifiableBranch(t)
	writeTestFile(t, clone, filepath.Join(".git", "info", "exclude"), "node_modules/\n")
	writeTestFile(t, dir, filepath.Join("node_modules", "dep.js"), "dependency\n")
	if err := m.VerifyBranchWorktree(context.Background(), dir, issueWorktreeRepo, verifiedBranch, head); err == nil || !strings.Contains(err.Error(), "ignored files") {
		t.Fatalf("VerifyBranchWorktree without declared commands = %v, want ignored files refused", err)
	}
	m.AcceptIgnoredFiles(true)
	if err := m.VerifyBranchWorktree(context.Background(), dir, issueWorktreeRepo, verifiedBranch, head); err != nil {
		t.Fatalf("VerifyBranchWorktree with declared commands: %v", err)
	}
}

func TestVerifyBranchWorktreeRefusesAnotherState(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(t *testing.T, clone, dir, head string) (string, string, string, string)
		want   string
	}{
		{"moved head", func(t *testing.T, _, dir, head string) (string, string, string, string) {
			writeTestFile(t, dir, "moved.txt", "moved\n")
			runGit(t, dir, "add", "moved.txt")
			runGit(t, dir, "commit", "-q", "-m", "moved")
			return dir, issueWorktreeRepo, verifiedBranch, head
		}, "want expected head"},
		{"expected head differs", func(_ *testing.T, _, dir, head string) (string, string, string, string) {
			return dir, issueWorktreeRepo, verifiedBranch, strings.Repeat("0", len(head))
		}, "want expected head"},
		{"another branch", func(t *testing.T, _, dir, head string) (string, string, string, string) {
			runGit(t, dir, "checkout", "-q", "-b", "feat/issue-12-y")
			return dir, issueWorktreeRepo, verifiedBranch, head
		}, "want branch " + verifiedBranch},
		{"detached", func(t *testing.T, _, dir, head string) (string, string, string, string) {
			runGit(t, dir, "checkout", "-q", "--detach")
			return dir, issueWorktreeRepo, verifiedBranch, head
		}, "want branch " + verifiedBranch},
		{"uncommitted edit", func(t *testing.T, _, dir, head string) (string, string, string, string) {
			writeTestFile(t, dir, "feature.txt", "edited\n")
			return dir, issueWorktreeRepo, verifiedBranch, head
		}, "uncommitted work"},
		{"unregistered directory", func(t *testing.T, clone, dir, head string) (string, string, string, string) {
			runGit(t, clone, "worktree", "remove", "--force", dir)
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			return dir, issueWorktreeRepo, verifiedBranch, head
		}, "not a registered worktree"},
		{"another repository", func(_ *testing.T, _, dir, head string) (string, string, string, string) {
			return dir, "acme/gadgets", verifiedBranch, head
		}, "does not match configured repository"},
		{"invalid head", func(_ *testing.T, _, dir, _ string) (string, string, string, string) {
			return dir, issueWorktreeRepo, verifiedBranch, "HEAD"
		}, "invalid expected head"},
		{"invalid branch", func(_ *testing.T, _, dir, head string) (string, string, string, string) {
			return dir, issueWorktreeRepo, "-x", head
		}, "invalid branch"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, clone, dir, head := prepareVerifiableBranch(t)
			path, repo, branch, want := tc.change(t, clone, dir, head)
			err := m.VerifyBranchWorktree(context.Background(), path, repo, branch, want)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("VerifyBranchWorktree = %v, want %q", err, tc.want)
			}
		})
	}
}
