package git

import (
	"context"
	"fmt"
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
	if m.held == nil {
		m.held = make(map[string]*HeldError)
	}
	if m.held[path] == nil {
		m.held[path] = &HeldError{Path: path, Reason: reason}
	}
	return nil
}
