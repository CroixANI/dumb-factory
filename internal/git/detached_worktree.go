package git

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func (m *WorktreeManager) PrepareDetached(ctx context.Context, name, commit string) (string, error) {
	if strings.TrimSpace(name) == "" {
		return "", errors.New("worktree name is empty")
	}
	commit = strings.ToLower(commit)
	if !IsCommitID(commit) {
		return "", fmt.Errorf("invalid commit id %q", commit)
	}
	if err := m.lock(ctx); err != nil {
		return "", err
	}
	defer m.mu.Unlock()

	path := m.NamedWorktreePath(name)
	if err := m.protectedLocked(path); err != nil {
		return "", err
	}
	if _, statErr := os.Stat(path); statErr == nil {
		if err := m.removeLocked(ctx, path); err != nil {
			return "", err
		}
	}
	if _, err := m.git(ctx, "worktree", "add", "--detach", path, commit); err != nil {
		return "", fmt.Errorf("git worktree add %s: %w", filepath.Base(path), err)
	}
	return path, nil
}

func (m *WorktreeManager) VerifyDetachedWorktree(ctx context.Context, path, repo, commit string) error {
	commit = strings.ToLower(commit)
	if !IsCommitID(commit) {
		return fmt.Errorf("invalid expected commit %q", commit)
	}
	return m.verifyWorktree(ctx, path, repo, "", commit, "exact commit", m.acceptIgnored.Load())
}
