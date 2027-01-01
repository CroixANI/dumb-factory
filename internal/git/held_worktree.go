package git

import (
	"context"
	"errors"
	"fmt"
	"os"
)

type HeldError struct {
	Path   string
	Reason string
}

func (e *HeldError) Error() string {
	return fmt.Sprintf("worktree %q is kept unchanged for inspection: %s", e.Path, e.Reason)
}

func (e *HeldError) Is(target error) bool { return target == ErrWorktreeRetained }

func (m *WorktreeManager) Hold(path, reason string) error {
	if err := m.lock(context.Background()); err != nil {
		return err
	}
	defer m.mu.Unlock()
	if lease := m.leases[path]; lease != nil {
		if lease.held == "" {
			lease.held = reason
		}
		return nil
	}
	_ = m.holdLocked(path, reason)
	return nil
}

func (m *WorktreeManager) holdLocked(path, reason string) *HeldError {
	if m.held == nil {
		m.held = make(map[string]*HeldError)
	}
	if m.held[path] == nil {
		m.held[path] = &HeldError{Path: path, Reason: reason}
	}
	return m.held[path]
}

func (m *WorktreeManager) holdUnfinishedLocked(ctx context.Context, path string) error {
	if _, err := os.Lstat(path); err != nil {
		return nil
	}
	private, err := m.privateGitDirLocked(ctx, path)
	if errors.Is(err, errNoPrivateGitDir) {
		return nil
	}
	if err != nil {
		return err
	}
	op, err := unfinishedOperation(private)
	if err != nil || op == "" {
		return err
	}
	return m.holdLocked(path, "a "+op+" is in progress")
}
