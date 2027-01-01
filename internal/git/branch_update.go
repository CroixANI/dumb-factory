package git

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

var ErrNotBranchUpdate = errors.New("commit is not a clean merge of main into the previous head")

func (m *WorktreeManager) VerifyBranchUpdate(ctx context.Context, branch, previous, updated string) error {
	if err := ValidateBranchName(branch); err != nil {
		return err
	}
	if !IsCommitID(previous) || !IsCommitID(updated) {
		return fmt.Errorf("verify branch update: invalid commit ids %q and %q", previous, updated)
	}
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	if err := retryFetch(ctx, m.wait, func() error {
		_, err := m.git(ctx, "fetch", "origin", "main", updated, liveTrackingRefspec(branch))
		return err
	}); err != nil {
		return err
	}
	commits, err := m.git(ctx, "rev-list", "--no-walk", "--parents", updated)
	if err != nil {
		return err
	}
	parents := strings.Fields(commits)
	if len(parents) != 3 || parents[1] != previous {
		return fmt.Errorf("%w: %s does not merge into %s", ErrNotBranchUpdate, updated, previous)
	}
	merged := parents[2]
	fromMain, err := NewChecker(m.runGit).IsAncestor(ctx, m.repoDir, merged, originMainRef)
	if err != nil {
		return err
	}
	if !fromMain {
		return fmt.Errorf("%w: %s is not on main", ErrNotBranchUpdate, merged)
	}
	want, err := m.git(ctx, "merge-tree", "--write-tree", "--no-messages", previous, merged)
	if err != nil {
		if ctx.Err() == nil && exitStatusOne(err) {
			return fmt.Errorf("%w: %s conflicts with %s", ErrNotBranchUpdate, previous, merged)
		}
		return err
	}
	tree, err := m.git(ctx, "rev-parse", "--verify", "--end-of-options", updated+"^{tree}")
	if err != nil {
		return err
	}
	if tree != want {
		return fmt.Errorf("%w: the tree of %s has other changes", ErrNotBranchUpdate, updated)
	}
	return nil
}

func liveTrackingRefspec(branch string) string {
	return "+refs/heads/" + branch + "*:refs/remotes/origin/" + branch + "*"
}

func (m *WorktreeManager) FastForward(ctx context.Context, dir, from, to string) error {
	if !IsCommitID(from) || !IsCommitID(to) {
		return fmt.Errorf("fast-forward: invalid commit ids %q and %q", from, to)
	}
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	acceptIgnored := m.acceptIgnored.Load()
	dirty, err := uncleanReason(ctx, m.runGit, dir, acceptIgnored)
	if err != nil {
		return err
	}
	if dirty != "" {
		return fmt.Errorf("fast-forward checkout to %s: %s", to, dirty)
	}
	ok, err := NewChecker(m.runGit).IsAncestor(ctx, dir, from, to)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("%w: %s does not contain %s", ErrCheckoutMismatch, to, from)
	}
	args := []string{"merge", "--ff-only", "--quiet"}
	if !acceptIgnored {
		args = append(args, "--no-overwrite-ignore")
	}
	if _, err := m.runGit(ctx, dir, append(args, to)...); err != nil {
		return fmt.Errorf("fast-forward checkout to %s: %w", to, err)
	}
	return nil
}
