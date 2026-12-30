package git

import (
	"context"
	"fmt"
	"strings"
)

func (m *WorktreeManager) VerifyIssueWorktree(ctx context.Context, issueNumber int, repo, base string) error {
	if issueNumber <= 0 {
		return fmt.Errorf("invalid issue number %d", issueNumber)
	}
	if !IsCommitID(base) {
		return fmt.Errorf("invalid base commit id %q", base)
	}
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()

	path := m.WorktreePath(issueNumber)
	list, err := m.git(ctx, "worktree", "list", "--porcelain")
	if err != nil {
		return err
	}
	entry := findWorktreeEntry(parseWorktreeList(list), path)
	switch {
	case entry == nil:
		return fmt.Errorf("%s is not a registered worktree of the repository", path)
	case !entry.detached || entry.branch != "":
		return fmt.Errorf("worktree %s has %s checked out, want a detached HEAD", path, strings.TrimPrefix(entry.branch, "refs/heads/"))
	case entry.head != base:
		return fmt.Errorf("worktree %s is at %s, want base commit %s", path, entry.head, base)
	}

	checker := NewChecker(m.runGit)
	root, err := checker.VerifyRepository(ctx, path, repo)
	if err != nil {
		return err
	}
	if !samePath(root, path) {
		return fmt.Errorf("worktree root %s is not %s", root, path)
	}
	head, err := checker.ResolveCommit(ctx, path, "HEAD")
	if err != nil {
		return fmt.Errorf("resolve HEAD of %s: %w", path, err)
	}
	if head != base {
		return fmt.Errorf("worktree %s is at %s, want base commit %s", path, head, base)
	}
	return nil
}

func (m *WorktreeManager) VerifyIssueBranch(ctx context.Context, issueNumber int, repo, branch, head string) (VerifiedCheckout, error) {
	if issueNumber <= 0 {
		return VerifiedCheckout{}, fmt.Errorf("invalid issue number %d", issueNumber)
	}
	if !IsCommitID(head) {
		return VerifiedCheckout{}, fmt.Errorf("invalid head commit id %q", head)
	}
	if err := ValidateBranchName(branch); err != nil {
		return VerifiedCheckout{}, fmt.Errorf("refusing issue branch: %w", err)
	}
	if err := m.lock(ctx); err != nil {
		return VerifiedCheckout{}, err
	}
	defer m.mu.Unlock()

	path := m.WorktreePath(issueNumber)
	list, err := m.git(ctx, "worktree", "list", "--porcelain")
	if err != nil {
		return VerifiedCheckout{}, err
	}
	entry := findWorktreeEntry(parseWorktreeList(list), path)
	switch {
	case entry == nil:
		return VerifiedCheckout{}, fmt.Errorf("%s is not a registered worktree of the repository", path)
	case entry.detached || entry.branch != BranchRef(branch):
		return VerifiedCheckout{}, fmt.Errorf("worktree %s does not have branch %s checked out", path, branch)
	case entry.head != head:
		return VerifiedCheckout{}, fmt.Errorf("worktree %s is at %s, want head %s", path, entry.head, head)
	}

	checker := NewChecker(m.runGit)
	root, err := checker.VerifyRepository(ctx, path, repo)
	if err != nil {
		return VerifiedCheckout{}, err
	}
	if !samePath(root, path) {
		return VerifiedCheckout{}, fmt.Errorf("worktree root %s is not %s", root, path)
	}
	co, err := checker.VerifyCheckout(ctx, path, repo, branch)
	if err != nil {
		return VerifiedCheckout{}, err
	}
	if co.HeadSHA != head {
		return VerifiedCheckout{}, fmt.Errorf("worktree %s is at %s, want head %s", path, co.HeadSHA, head)
	}
	return co, nil
}
