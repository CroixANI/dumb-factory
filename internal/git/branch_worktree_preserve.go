package git

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const preservedRefPrefix = "refs/dumb-factory/preserved/"

func (b *BranchWorktree) preserveLocked(ctx context.Context, head string) error {
	unpublished, err := b.m.unpublishedLocked(ctx, b.branch, head)
	if err != nil {
		unpublished = true
	}
	if !unpublished {
		return nil
	}
	return b.saveRefLocked(ctx, head)
}

func (b *BranchWorktree) saveRefLocked(ctx context.Context, commit string) error {
	ref := preservedRefPrefix + sanitizeSegment(b.branch) + "-" + commit
	if _, err := b.m.git(ctx, "update-ref", ref, commit); err != nil {
		return err
	}
	b.preservedRef = ref
	return nil
}

func reflogCommits(gitDir string) ([]string, error) {
	data, err := os.ReadFile(filepath.Join(gitDir, "logs", "HEAD"))
	if err != nil {
		return nil, fmt.Errorf("read the HEAD reflog (only the files backend is supported): %w", err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	var out []string
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.TrimSpace(lines[i]) == "" {
			continue
		}
		fields := strings.SplitN(lines[i], " ", 3)
		if len(fields) < 3 || !isHexID(fields[0]) || !isHexID(fields[1]) {
			return nil, fmt.Errorf("the HEAD reflog has a line that is not understood: %.60q", lines[i])
		}
		for _, id := range []string{fields[1], fields[0]} {
			if strings.Trim(id, "0") != "" {
				out = append(out, id)
			}
		}
	}
	if len(out) == 0 {
		return nil, errors.New("the HEAD reflog is empty, so commits made while detached cannot be ruled out")
	}
	return out, nil
}

func isHexID(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for _, r := range s {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return true
}

func (b *BranchWorktree) preserveReflogLocked(ctx context.Context, gitDir, head string) error {
	m := b.m
	commits, err := reflogCommits(gitDir)
	if err != nil {
		return err
	}
	covered := []string{head}
	seen := map[string]bool{head: true}
	for _, commit := range commits {
		if seen[commit] || m.replacedMergeLocked(b.path, commit) {
			continue
		}
		seen[commit] = true
		unpublished, err := m.unpublishedLocked(ctx, b.branch, commit)
		if err != nil {
			return err
		}
		if !unpublished {
			continue
		}
		reached := false
		for _, keep := range covered {
			if reached, err = m.isAncestorLocked(ctx, commit, keep); err != nil {
				return err
			} else if reached {
				break
			}
		}
		if reached {
			continue
		}
		if err := b.saveRefLocked(ctx, commit); err != nil {
			return err
		}
		covered = append(covered, commit)
	}
	return nil
}

func (b *BranchWorktree) preserveMissingLocked(ctx context.Context, entry *worktreeEntry) error {
	m := b.m
	ref := BranchRef(b.branch)
	if _, err := m.git(ctx, "show-ref", "--verify", "--quiet", ref); err == nil {
		tip, err := m.git(ctx, "rev-parse", "--verify", "--end-of-options", ref+"^{commit}")
		if err != nil {
			return fmt.Errorf("read branch %s: %w", b.branch, err)
		}
		if err := b.preserveLocked(ctx, tip); err != nil {
			return err
		}
	} else if ctx.Err() != nil || !exitStatusOne(err) {
		return fmt.Errorf("read branch %s: %w", b.branch, err)
	}
	if entry == nil {
		return nil
	}
	if entry.head == "" {
		return errors.New("the registered HEAD of the vanished worktree is unknown")
	}
	if err := b.preserveLocked(ctx, entry.head); err != nil {
		return err
	}
	gitDir, err := m.privateGitDirLocked(ctx, b.path)
	if err != nil {
		return err
	}
	return b.preserveReflogLocked(ctx, gitDir, entry.head)
}

func (m *WorktreeManager) unpublishedLocked(ctx context.Context, branch, head string) (bool, error) {
	tracking := "refs/remotes/origin/" + branch
	remote, err := m.git(ctx, "rev-parse", "--verify", "--quiet", "--end-of-options", tracking+"^{commit}")
	if err != nil {
		if ctx.Err() == nil && exitStatusOne(err) {
			return true, nil
		}
		return false, err
	}
	if remote == head {
		return false, nil
	}
	published, err := m.isAncestorLocked(ctx, head, remote)
	return !published, err
}

func (m *WorktreeManager) isAncestorLocked(ctx context.Context, ancestor, descendant string) (bool, error) {
	if _, err := m.git(ctx, "merge-base", "--is-ancestor", ancestor, descendant); err != nil {
		if ctx.Err() == nil && exitStatusOne(err) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}
