package git

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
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

func InLinkedWorktree(ctx context.Context, path string) (bool, error) {
	return NewChecker(nil).InLinkedWorktree(ctx, path)
}

func (c Checker) InLinkedWorktree(ctx context.Context, path string) (bool, error) {
	resolved, err := filepath.EvalSymlinks(path)
	if err == nil {
		resolved, err = filepath.Abs(resolved)
	}
	if err != nil {
		return false, fmt.Errorf("resolve %s: %w", path, err)
	}
	for dir := filepath.Dir(resolved); ; dir = filepath.Dir(dir) {
		linked, err := c.isLinkedWorktreeRoot(ctx, dir)
		if linked || err != nil {
			return linked, err
		}
		if dir == filepath.Dir(dir) {
			return false, nil
		}
	}
}

func (c Checker) isLinkedWorktreeRoot(ctx context.Context, dir string) (bool, error) {
	info, err := os.Stat(filepath.Join(dir, ".git"))
	if errors.Is(err, os.ErrNotExist) || err == nil && info.IsDir() {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	dirs, err := c.run(ctx, dir, "rev-parse", "--path-format=absolute", "--git-dir", "--git-common-dir")
	if err != nil {
		return false, repositoryReadError("inspect the Git worktree "+dir, err)
	}
	private, common, ok := strings.Cut(strings.TrimSpace(dirs), "\n")
	if !ok {
		return false, fmt.Errorf("unexpected Git directories for %s", dir)
	}
	return !samePath(strings.TrimSpace(private), strings.TrimSpace(common)), nil
}
