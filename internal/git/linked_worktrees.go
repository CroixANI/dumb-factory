package git

import (
	"context"
	"errors"
)

func LinkedWorktrees(ctx context.Context, dir string) ([]string, error) {
	return NewChecker(nil).LinkedWorktrees(ctx, dir)
}

func (c Checker) LinkedWorktrees(ctx context.Context, dir string) ([]string, error) {
	list, err := c.run(ctx, dir, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, repositoryReadError("list worktrees", err)
	}
	entries := parseWorktreeList(list)
	if len(entries) == 0 {
		return nil, errors.New("git listed no main worktree")
	}
	paths := make([]string, 0, len(entries)-1)
	for _, entry := range entries[1:] {
		paths = append(paths, entry.path)
	}
	return paths, nil
}
