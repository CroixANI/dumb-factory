package git

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const issueWorktreeRepo = "acme/widgets"

func prepareVerifiableIssue(t *testing.T) (*WorktreeManager, string, string, string) {
	t.Helper()
	isolateGit(t)
	clone, _ := newRepoWithRemote(t)
	m := newTestManager(t, clone)
	dir, base, err := m.PrepareIssue(context.Background(), 12)
	if err != nil {
		t.Fatalf("PrepareIssue: %v", err)
	}
	if dir != m.WorktreePath(12) || !IsCommitID(base) {
		t.Fatalf("PrepareIssue = %q, %q", dir, base)
	}
	if got := runGit(t, dir, "rev-parse", "HEAD"); got != base {
		t.Fatalf("HEAD = %s, want base %s", got, base)
	}
	runGit(t, clone, "remote", "set-url", "origin", "https://github.com/"+issueWorktreeRepo+".git")
	return m, clone, dir, base
}

func TestVerifyIssueWorktreeAcceptsTheNewDetachedCheckout(t *testing.T) {
	t.Parallel()
	m, _, _, base := prepareVerifiableIssue(t)
	if err := m.VerifyIssueWorktree(context.Background(), 12, issueWorktreeRepo, base); err != nil {
		t.Fatalf("VerifyIssueWorktree: %v", err)
	}
	if err := m.VerifyIssueWorktree(context.Background(), 12, "ACME/Widgets", base); err != nil {
		t.Fatalf("VerifyIssueWorktree with another letter case: %v", err)
	}
}

func TestVerifyIssueWorktreeRefusesAnotherState(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(t *testing.T, clone, dir, base string) (int, string, string)
		want   string
	}{
		{"another base", func(t *testing.T, _, dir, base string) (int, string, string) {
			writeTestFile(t, dir, "moved.txt", "moved\n")
			runGit(t, dir, "add", "moved.txt")
			runGit(t, dir, "commit", "-q", "-m", "moved")
			return 12, issueWorktreeRepo, base
		}, "want base commit"},
		{"expected base differs", func(_ *testing.T, _, _, base string) (int, string, string) {
			return 12, issueWorktreeRepo, strings.Repeat("0", len(base))
		}, "want base commit"},
		{"branch checked out", func(t *testing.T, _, dir, base string) (int, string, string) {
			runGit(t, dir, "checkout", "-q", "-b", "work/issue-12-x")
			return 12, issueWorktreeRepo, base
		}, "want a detached HEAD"},
		{"another issue", func(_ *testing.T, _, _, base string) (int, string, string) {
			return 13, issueWorktreeRepo, base
		}, "not a registered worktree"},
		{"unregistered directory", func(t *testing.T, clone, dir, base string) (int, string, string) {
			runGit(t, clone, "worktree", "remove", "--force", dir)
			if err := os.MkdirAll(filepath.Join(dir, "src"), 0o700); err != nil {
				t.Fatal(err)
			}
			return 12, issueWorktreeRepo, base
		}, "not a registered worktree"},
		{"another repository", func(_ *testing.T, _, _, base string) (int, string, string) {
			return 12, "acme/gadgets", base
		}, "does not match configured repository"},
		{"invalid base", func(_ *testing.T, _, _, _ string) (int, string, string) {
			return 12, issueWorktreeRepo, "HEAD"
		}, "invalid base commit id"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, clone, dir, base := prepareVerifiableIssue(t)
			issue, repo, want := tc.change(t, clone, dir, base)
			err := m.VerifyIssueWorktree(context.Background(), issue, repo, want)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("VerifyIssueWorktree = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestVerifyIssueWorktreeStopsWhenCanceled(t *testing.T) {
	m, _, _, base := prepareVerifiableIssue(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := m.VerifyIssueWorktree(ctx, 12, issueWorktreeRepo, base); err == nil {
		t.Fatal("VerifyIssueWorktree accepted a canceled context")
	}
}

const issueBranch = "work/issue-12-x"

func prepareIssueBranch(t *testing.T) (*WorktreeManager, string, string) {
	t.Helper()
	m, _, dir, _ := prepareVerifiableIssue(t)
	runGit(t, dir, "checkout", "-q", "-b", issueBranch)
	writeTestFile(t, dir, "change.txt", "change\n")
	runGit(t, dir, "add", "change.txt")
	runGit(t, dir, "commit", "-q", "-m", "change")
	return m, dir, runGit(t, dir, "rev-parse", "HEAD")
}

func TestVerifyIssueBranchAcceptsTheExpectedHead(t *testing.T) {
	t.Parallel()
	m, _, head := prepareIssueBranch(t)
	co, err := m.VerifyIssueBranch(context.Background(), 12, issueWorktreeRepo, issueBranch, head)
	if err != nil {
		t.Fatalf("VerifyIssueBranch: %v", err)
	}
	if co.Branch != issueBranch || co.HeadSHA != head {
		t.Fatalf("checkout = %+v, want %s at %s", co, issueBranch, head)
	}
}

func TestVerifyIssueBranchRefusesAnotherState(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(t *testing.T, dir, head string) (int, string)
		want   string
	}{
		{"moved head", func(t *testing.T, dir, head string) (int, string) {
			runGit(t, dir, "commit", "-q", "--allow-empty", "-m", "moved")
			return 12, head
		}, "want head"},
		{"another branch", func(t *testing.T, dir, head string) (int, string) {
			runGit(t, dir, "checkout", "-q", "-b", "work/issue-12-y")
			return 12, head
		}, "does not have branch"},
		{"detached", func(t *testing.T, dir, head string) (int, string) {
			runGit(t, dir, "checkout", "-q", "--detach")
			return 12, head
		}, "does not have branch"},
		{"uncommitted edit", func(t *testing.T, dir, head string) (int, string) {
			writeTestFile(t, dir, "change.txt", "edited\n")
			return 12, head
		}, "uncommitted changes"},
		{"another issue", func(_ *testing.T, _, head string) (int, string) {
			return 13, head
		}, "not a registered worktree"},
		{"invalid head", func(_ *testing.T, _, _ string) (int, string) {
			return 12, "HEAD"
		}, "invalid head commit id"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, dir, head := prepareIssueBranch(t)
			issue, want := tc.change(t, dir, head)
			_, err := m.VerifyIssueBranch(context.Background(), issue, issueWorktreeRepo, issueBranch, want)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("VerifyIssueBranch = %v, want %q", err, tc.want)
			}
		})
	}
}
