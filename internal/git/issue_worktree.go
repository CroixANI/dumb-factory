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
	return m.verifyWorktree(ctx, m.WorktreePath(issueNumber), repo, "", base, "base commit", m.acceptIgnored.Load())
}

func (m *WorktreeManager) VerifyHeadlessWorktree(ctx context.Context, path, repo, branch, head string) error {
	if branch != "" {
		if err := ValidateBranchName(branch); err != nil {
			return fmt.Errorf("invalid branch: %w", err)
		}
	}
	head = strings.ToLower(head)
	if !IsCommitID(head) {
		return fmt.Errorf("invalid expected head %q", head)
	}
	return m.verifyWorktree(ctx, path, repo, branch, head, "expected head", true)
}

func (m *WorktreeManager) VerifyBranchWorktree(ctx context.Context, path, repo, branch, head string) error {
	if err := ValidateBranchName(branch); err != nil {
		return fmt.Errorf("invalid branch: %w", err)
	}
	head = strings.ToLower(head)
	if !IsCommitID(head) {
		return fmt.Errorf("invalid expected head %q", head)
	}
	return m.verifyWorktree(ctx, path, repo, branch, head, "expected head", m.acceptIgnored.Load())
}

func (m *WorktreeManager) verifyWorktree(ctx context.Context, path, repo, branch, want, wantName string, acceptIgnored bool) error {
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()

	list, err := m.git(ctx, "worktree", "list", "--porcelain")
	if err != nil {
		return err
	}
	entry := findWorktreeEntry(parseWorktreeList(list), path)
	switch {
	case entry == nil:
		return fmt.Errorf("%s is not a registered worktree of the repository", path)
	case branch == "" && (!entry.detached || entry.branch != ""):
		return fmt.Errorf("worktree %s has %s checked out, want a detached HEAD", path, strings.TrimPrefix(entry.branch, "refs/heads/"))
	case branch != "" && entry.branch != BranchRef(branch):
		return fmt.Errorf("worktree %s has %q checked out, want branch %s", path, strings.TrimPrefix(entry.branch, "refs/heads/"), branch)
	case entry.head != want:
		return fmt.Errorf("worktree %s is at %s, want %s %s", path, entry.head, wantName, want)
	}

	checker := NewChecker(m.runGit)
	root, err := checker.VerifyRepository(ctx, path, repo)
	if err != nil {
		return err
	}
	if !samePath(root, path) {
		return fmt.Errorf("worktree root %s is not %s", root, path)
	}
	if branch != "" {
		ref, err := m.runGit(ctx, path, "symbolic-ref", "--quiet", "HEAD")
		if err != nil {
			return fmt.Errorf("worktree %s has no branch checked out: %w", path, err)
		}
		if strings.TrimSpace(ref) != BranchRef(branch) {
			return fmt.Errorf("worktree %s is attached to %s, want branch %s", path, strings.TrimSpace(ref), branch)
		}
	}
	head, err := checker.ResolveCommit(ctx, path, "HEAD")
	if err != nil {
		return fmt.Errorf("resolve HEAD of %s: %w", path, err)
	}
	if head != want {
		return fmt.Errorf("worktree %s is at %s, want %s %s", path, head, wantName, want)
	}
	if op, err := m.operationInProgress(ctx, path); err != nil {
		return fmt.Errorf("rule out an unfinished Git operation in %s: %w", path, err)
	} else if op != "" {
		return fmt.Errorf("worktree %s has an unfinished %s", path, op)
	}
	dirty, err := uncleanReason(ctx, m.runGit, path, acceptIgnored)
	if err != nil {
		return fmt.Errorf("read the status of %s: %w", path, err)
	}
	if dirty != "" {
		return fmt.Errorf("worktree %s holds %s", path, dirty)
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
	if op, err := m.operationInProgress(ctx, path); err != nil {
		return VerifiedCheckout{}, fmt.Errorf("rule out an unfinished Git operation in %s: %w", path, err)
	} else if op != "" {
		return VerifiedCheckout{}, fmt.Errorf("worktree %s has an unfinished %s", path, op)
	}
	return co, nil
}
