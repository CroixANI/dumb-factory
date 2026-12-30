package git

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

func (m *WorktreeManager) ReplaceConflict(ctx context.Context, dir, repo, branch, provider string, mc MergeCheck, rejected string) (*ConflictMerge, error) {
	if err := m.lock(ctx); err != nil {
		return nil, err
	}
	defer m.mu.Unlock()
	rejected = strings.ToLower(rejected)
	if !IsCommitID(rejected) || !mc.Conflict || !IsCommitID(mc.BaseSHA) || !IsCommitID(mc.HeadSHA) {
		return nil, errors.New("invalid inputs for a merge replacement")
	}
	if err := m.resetRejectedMergeLocked(ctx, dir, repo, branch, mc, rejected); err != nil {
		return nil, err
	}
	s, err := m.beginConflictLocked(ctx, dir, repo, branch, provider, mc)
	if err != nil {
		return nil, err
	}
	if err := s.restoreResolution(ctx, rejected); err != nil {
		return nil, err
	}
	return s, nil
}

func (m *WorktreeManager) resetRejectedMergeLocked(ctx context.Context, dir, repo, branch string, mc MergeCheck, rejected string) error {
	private, err := m.privateGitDirLocked(ctx, dir)
	if err != nil {
		return err
	}
	if err := m.checkEditDir(ctx, dir, private); err != nil {
		return err
	}
	if op, err := m.operationInProgress(ctx, dir); err != nil {
		return err
	} else if op != "" {
		return fmt.Errorf("%w: a %s is in progress before the merge replacement", ErrUnsafeResolution, op)
	}
	co, err := NewChecker(m.runGit).VerifyCheckout(ctx, dir, repo, branch)
	if err != nil {
		return err
	}
	if co.HeadSHA != rejected {
		return fmt.Errorf("%w: head %s is not the merge %s to replace", ErrUnsafeResolution, co.HeadSHA, rejected)
	}
	parents, err := m.runGit(ctx, dir, "show", "-s", "--format=%P", rejected)
	if err != nil {
		return err
	}
	if strings.TrimSpace(parents) != mc.HeadSHA+" "+mc.BaseSHA {
		return fmt.Errorf("%w: merge %s does not have the parents %s and %s", ErrUnsafeResolution, rejected, mc.HeadSHA, mc.BaseSHA)
	}
	if reason, err := m.uncleanReason(ctx, dir); err != nil {
		return err
	} else if reason != "" {
		return fmt.Errorf("%w: %s", ErrUnsafeResolution, reason)
	}
	if _, err := m.runGit(ctx, dir, "reset", "--quiet", "--keep", mc.HeadSHA); err != nil {
		return err
	}
	m.recordReplacedMergeLocked(dir, rejected)
	return nil
}

func (m *WorktreeManager) recordReplacedMergeLocked(dir, commit string) {
	key := filepath.Clean(dir)
	if m.replacedMerges == nil {
		m.replacedMerges = make(map[string]map[string]bool)
	}
	if m.replacedMerges[key] == nil {
		m.replacedMerges[key] = make(map[string]bool)
	}
	m.replacedMerges[key][commit] = true
}

func (m *WorktreeManager) replacedMergeLocked(dir, commit string) bool {
	return m.replacedMerges[filepath.Clean(dir)][commit]
}

func (m *WorktreeManager) forgetReplacedMergesLocked(dir string) {
	delete(m.replacedMerges, filepath.Clean(dir))
}

func (s *ConflictMerge) restoreResolution(ctx context.Context, rejected string) error {
	candidates := slices.Clone(s.files)
	for path := range s.mergeable {
		if !slices.Contains(candidates, path) {
			candidates = append(candidates, path)
		}
	}
	slices.Sort(candidates)
	listed, err := s.manager.runGit(ctx, s.dir, append([]string{"--literal-pathspecs", "ls-tree", "-r", "-z", "--name-only", rejected, "--"}, candidates...)...)
	if err != nil {
		return err
	}
	present := splitNames(listed)
	for _, path := range s.files {
		if slices.Contains(present, path) {
			continue
		}
		if err := os.Remove(filepath.Join(s.dir, filepath.FromSlash(path))); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	if len(present) > 0 {
		args := append([]string{"--literal-pathspecs", "restore", "--source=" + rejected, "--worktree", "--"}, present...)
		if _, err := s.manager.runGit(ctx, s.dir, args...); err != nil {
			return err
		}
	}
	if _, err := s.validate(ctx); err != nil {
		return fmt.Errorf("restore the replaced resolution: %w", err)
	}
	return nil
}
