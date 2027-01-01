package git

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

type worktreeEntry struct {
	path       string
	head       string
	branch     string
	detached   bool
	locked     bool
	lockReason string
}

func parseWorktreeList(list string) []worktreeEntry {
	var out []worktreeEntry
	for _, line := range strings.Split(list, "\n") {
		line = strings.TrimRight(line, "\r")
		switch {
		case strings.HasPrefix(line, "worktree "):
			out = append(out, worktreeEntry{path: strings.TrimPrefix(line, "worktree ")})
		case len(out) == 0:
		case strings.HasPrefix(line, "HEAD "):
			out[len(out)-1].head = strings.TrimPrefix(line, "HEAD ")
		case strings.HasPrefix(line, "branch "):
			out[len(out)-1].branch = strings.TrimPrefix(line, "branch ")
		case line == "detached":
			out[len(out)-1].detached = true
		case line == "locked":
			out[len(out)-1].locked = true
		case strings.HasPrefix(line, "locked "):
			out[len(out)-1].locked = true
			out[len(out)-1].lockReason = strings.TrimPrefix(line, "locked ")
		}
	}
	return out
}

func findWorktreeEntry(entries []worktreeEntry, path string) *worktreeEntry {
	for i := range entries {
		if samePath(entries[i].path, path) {
			return &entries[i]
		}
	}
	return nil
}

func branchHolder(entries []worktreeEntry, ref string) (string, bool) {
	for _, e := range entries {
		if e.branch == ref {
			return e.path, true
		}
	}
	return "", false
}

var errNoPrivateGitDir = errors.New("no private git directory")

type linkedGitDir struct{ worktree, dir string }

func (m *WorktreeManager) commonGitDirLocked(ctx context.Context) (string, error) {
	common, err := m.git(ctx, "rev-parse", "--git-common-dir")
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(common) {
		common = filepath.Join(m.repoDir, common)
	}
	return common, nil
}

func readLinkedGitDirs(common string) ([]linkedGitDir, error) {
	root := filepath.Join(common, "worktrees")
	dirs, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("list the private git directories: %w", err)
	}
	var out []linkedGitDir
	for _, d := range dirs {
		dir := filepath.Join(root, d.Name())
		data, err := os.ReadFile(filepath.Join(dir, "gitdir"))
		if err != nil {
			continue
		}
		target := strings.TrimSpace(string(data))
		if !filepath.IsAbs(target) {
			target = filepath.Join(dir, target)
		}
		out = append(out, linkedGitDir{worktree: filepath.Dir(target), dir: dir})
	}
	return out, nil
}

func (m *WorktreeManager) privateGitDirLocked(ctx context.Context, path string) (string, error) {
	common, err := m.commonGitDirLocked(ctx)
	if err != nil {
		return "", err
	}
	linked, err := readLinkedGitDirs(common)
	if err != nil {
		return "", err
	}
	for _, l := range linked {
		if samePath(l.worktree, path) {
			return l.dir, nil
		}
	}
	return "", fmt.Errorf("%w for %q", errNoPrivateGitDir, path)
}

func (m *WorktreeManager) branchHolderLocked(ctx context.Context, entries []worktreeEntry, branch string) (string, error) {
	local := BranchRef(branch)
	if holder, ok := branchHolder(entries, local); ok {
		return holder, nil
	}
	common, err := m.commonGitDirLocked(ctx)
	if err != nil {
		return "", err
	}
	linked, err := readLinkedGitDirs(common)
	if err != nil {
		return "", err
	}
	for i, e := range entries {
		gitDir := ""
		if i == 0 {
			gitDir = common
		} else {
			for _, l := range linked {
				if samePath(l.worktree, e.path) {
					gitDir = l.dir
					break
				}
			}
		}
		if gitDir == "" {
			continue
		}
		for _, marker := range []string{"rebase-merge/head-name", "rebase-apply/head-name", "BISECT_START", "rebase-merge/update-refs"} {
			data, err := os.ReadFile(filepath.Join(gitDir, filepath.FromSlash(marker)))
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return "", err
			}
			for _, line := range strings.Split(string(data), "\n") {
				if got := strings.TrimSpace(line); got == local || got == branch {
					return e.path, nil
				}
			}
		}
	}
	return "", nil
}

var operationMarkers = []struct{ name, label string }{
	{"MERGE_HEAD", "merge"},
	{"REBASE_HEAD", "rebase"},
	{"rebase-merge", "rebase"},
	{"rebase-apply", "rebase or patch application"},
	{"CHERRY_PICK_HEAD", "cherry-pick"},
	{"REVERT_HEAD", "revert"},
	{"sequencer", "cherry-pick or revert sequence"},
	{"BISECT_LOG", "bisect"},
}

func (m *WorktreeManager) operationInProgress(ctx context.Context, path string) (string, error) {
	return operationIn(ctx, m.gitIn, path)
}

func (c Checker) UnfinishedOperation(ctx context.Context, path string) (string, error) {
	return operationIn(ctx, c.run, path)
}

func operationIn(ctx context.Context, run Runner, path string) (string, error) {
	gitDir, err := run(ctx, path, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return "", err
	}
	return unfinishedOperation(gitDir)
}

func unfinishedOperation(gitDir string) (string, error) {
	for _, marker := range operationMarkers {
		if _, err := os.Lstat(filepath.Join(gitDir, marker.name)); err == nil {
			return marker.label, nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
	}
	return "", nil
}

func samePath(a, b string) bool {
	a, b = filepath.Clean(filepath.FromSlash(a)), filepath.Clean(filepath.FromSlash(b))
	if a == b {
		return true
	}
	ia, errA := os.Stat(a)
	ib, errB := os.Stat(b)
	if errA == nil && errB == nil {
		return os.SameFile(ia, ib)
	}
	return resolveParent(a) == resolveParent(b)
}

func resolveParent(p string) string {
	dir, base := filepath.Split(p)
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		dir = resolved
	}
	return filepath.Join(dir, base)
}
