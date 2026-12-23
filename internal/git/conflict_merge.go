package git

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

type ConflictMerge struct {
	ownedSession                               *EditSession
	manager                                    *WorktreeManager
	dir, private, repo, branch, trailer, index string
	check                                      MergeCheck
	files                                      []string
}

func (m *WorktreeManager) BeginConflict(ctx context.Context, dir, repo, branch, provider string, mc MergeCheck) (*ConflictMerge, error) {
	if err := m.lock(ctx); err != nil {
		return nil, err
	}
	defer m.mu.Unlock()
	if !mc.Conflict || !IsCommitID(mc.BaseSHA) || !IsCommitID(mc.HeadSHA) {
		return nil, errors.New("invalid conflict inputs")
	}
	trailer, err := providerTrailer(provider)
	if err != nil {
		return nil, err
	}
	private, err := m.privateGitDirLocked(ctx, dir)
	if err != nil {
		return nil, err
	}
	s := &ConflictMerge{manager: m, dir: dir, private: private, repo: repo, branch: branch, trailer: trailer, check: mc}
	if err = s.identity(ctx); err != nil {
		return nil, err
	}
	if op, err := m.operationInProgress(ctx, dir); err != nil {
		return nil, err
	} else if op != "" {
		return nil, errors.New("cannot start merge during another operation")
	}
	co, err := NewChecker(m.runGit).VerifyCheckout(ctx, dir, repo, "")
	if err != nil {
		return nil, err
	}
	if co.Branch != branch || co.HeadSHA != mc.HeadSHA {
		return nil, fmt.Errorf("%w: conflict checkout changed", ErrUnsafeResolution)
	}
	if m.leases[dir] == nil && m.editDirs[dir] == nil {
		if m.editDirs == nil {
			m.editDirs = make(map[string]*EditSession)
		}
		s.ownedSession = &EditSession{manager: m, dir: dir, private: private, checkout: co, strict: true}
		m.editDirs[dir] = s.ownedSession
	}
	_, mergeErr := m.runGit(ctx, dir, "-c", "rerere.enabled=false", "merge", "--no-autostash", "--no-ff", "--no-commit", mc.BaseSHA)

	snapshotCtx, cancel := m.cleanupContext()
	defer cancel()
	s.index, err = m.runGit(snapshotCtx, dir, "ls-files", "-v", "--stage", "-z")
	if err != nil {
		return nil, err
	}
	var exit *exec.ExitError
	if !errors.As(mergeErr, &exit) || exit.ExitCode() != 1 {
		_ = s.abortUntouched()
		return nil, errors.Join(errors.New("expected a conflicting merge"), mergeErr)
	}
	if err := s.prepare(ctx); err != nil {
		_ = s.abortUntouched()
		return nil, err
	}
	return s, nil
}

func (s *ConflictMerge) AbortUntouched() error {
	if err := s.manager.lock(context.Background()); err != nil {
		return err
	}
	defer s.manager.mu.Unlock()
	return s.abortUntouched()
}

func (s *ConflictMerge) abortUntouched() error {
	ctx, cancel := s.manager.cleanupContext()
	defer cancel()
	if err := s.verifyState(ctx); err != nil {
		return err
	}
	run := s.manager.runGit
	if _, err := os.Lstat(filepath.Join(s.private, "MERGE_AUTOSTASH")); !os.IsNotExist(err) {
		return errors.New("cannot exclude merge autostash")
	}
	others, err := run(ctx, s.dir, "ls-files", "--others", "-z")
	if err != nil {
		return err
	}
	if others != "" {
		return errors.New("cannot exclude untracked edits")
	}
	if _, err := run(ctx, s.dir, "diff", "--quiet", "--no-ext-diff", "AUTO_MERGE", "--"); err != nil {
		return err
	}
	_, err = run(ctx, s.dir, "merge", "--abort")
	return err
}

func (s *ConflictMerge) prepare(ctx context.Context) error {
	for _, entry := range strings.Split(strings.TrimSuffix(s.index, "\x00"), "\x00") {
		meta, path, ok := strings.Cut(entry, "\t")
		if !ok {
			return errors.New("invalid merge index")
		}
		if strings.HasSuffix(meta, " 0") {
			continue
		}
		if !strings.HasPrefix(meta, "M 100644 ") && !strings.HasPrefix(meta, "M 100755 ") {
			return errors.New("unsupported conflict mode")
		}
		if len(s.files) == 0 || s.files[len(s.files)-1] != path {
			s.files = append(s.files, path)
		}
	}
	return s.validate(ctx, false)
}

func (s *ConflictMerge) identity(ctx context.Context) error {
	m := s.manager
	private, err := m.privateGitDirLocked(ctx, s.dir)
	if err != nil {
		return err
	}
	if private != s.private {
		return fmt.Errorf("%w: merge registration changed", ErrUnsafeResolution)
	}
	if err = m.checkEditDir(ctx, s.dir, s.private); err != nil {
		return err
	}
	var readErr error
	checker := NewChecker(func(ctx context.Context, dir string, args ...string) (string, error) {
		var out string
		out, readErr = m.runGit(ctx, dir, args...)
		return out, readErr
	})
	root, err := checker.VerifyRepository(ctx, s.dir, s.repo)
	if readErr != nil {
		return readErr
	}
	if err != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil || !samePath(root, s.dir) {
		return fmt.Errorf("%w: merge workspace changed", ErrUnsafeResolution)
	}
	return checkEditHooks(ctx, m, s.dir)
}

func (s *ConflictMerge) Validate(ctx context.Context) error {
	if err := s.manager.lock(ctx); err != nil {
		return err
	}
	defer s.manager.mu.Unlock()
	return s.validate(ctx, true)
}

func (s *ConflictMerge) verifyState(ctx context.Context) error {
	if err := s.identity(ctx); err != nil {
		return err
	}
	run := func(args ...string) (string, error) { return s.manager.runGit(ctx, s.dir, args...) }
	ref, err := run("symbolic-ref", "--quiet", "HEAD")
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return fmt.Errorf("%w: detached merge HEAD", ErrUnsafeResolution)
	}
	if err != nil {
		return err
	}
	if ref != BranchRef(s.branch) {
		return fmt.Errorf("%w: merge branch changed", ErrUnsafeResolution)
	}
	head, err := run("rev-parse", "HEAD")
	if err != nil {
		return err
	}
	if head != s.check.HeadSHA {
		return fmt.Errorf("%w: merge head changed", ErrUnsafeResolution)
	}
	for _, marker := range operationMarkers {
		if marker.name != "MERGE_HEAD" {
			if _, err := os.Lstat(filepath.Join(s.private, marker.name)); err != nil && !os.IsNotExist(err) {
				return err
			} else if err == nil {
				return fmt.Errorf("%w: unexpected operation during merge", ErrUnsafeResolution)
			}
		}
	}
	base, err := os.ReadFile(filepath.Join(s.private, "MERGE_HEAD"))
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if strings.TrimSpace(string(base)) != s.check.BaseSHA {
		return fmt.Errorf("%w: merge base changed", ErrUnsafeResolution)
	}
	index, err := run("ls-files", "-v", "--stage", "-z")
	if err != nil {
		return err
	}
	if index != s.index {
		return fmt.Errorf("%w: merge index changed", ErrUnsafeResolution)
	}
	return nil
}

func (s *ConflictMerge) validate(ctx context.Context, resumed bool) error {
	if err := s.verifyState(ctx); err != nil {
		return err
	}
	run := func(args ...string) (string, error) { return s.manager.runGit(ctx, s.dir, args...) }
	wanted, err := editPaths(s.dir, s.files)
	if err != nil {
		if resumed {
			return fmt.Errorf("%w: %w", ErrUnsafeResolution, err)
		}
		return err
	}
	others, err := run("ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return err
	}
	if others != "" {
		return fmt.Errorf("%w: unexpected untracked merge files", ErrUnsafeResolution)
	}
	modified, err := run("ls-files", "--modified", "--deduplicate", "-z")
	if err != nil {
		return err
	}
	for _, name := range strings.Split(strings.TrimSuffix(modified, "\x00"), "\x00") {
		if name != "" && !wanted[name] {
			return fmt.Errorf("%w: edit outside conflict paths", ErrUnsafeResolution)
		}
	}
	return nil
}

func (s *ConflictMerge) Commit(ctx context.Context) (string, error) {
	m := s.manager
	if err := m.lock(ctx); err != nil {
		return "", err
	}
	defer m.mu.Unlock()
	if err := s.validate(ctx, true); err != nil {
		return "", err
	}
	run := func(args ...string) (string, error) { return m.runGit(ctx, s.dir, args...) }
	if _, err := run(append([]string{"--literal-pathspecs", "add", "-u", "--"}, s.files...)...); err != nil {
		return "", err
	}
	staged, err := run("ls-files", "-v", "--stage", "-z")
	if err != nil {
		return "", err
	}
	if err = s.verifyStaged(staged); err != nil {
		return "", err
	}
	tree, err := run("write-tree")
	if err != nil {
		return "", err
	}
	if _, err = run("commit", "-m", "Merge verified main into "+s.branch, "-m", s.trailer); err != nil {
		return "", err
	}
	co, err := NewChecker(m.runGit).VerifyCheckout(ctx, s.dir, s.repo, s.branch)
	if err != nil {
		return "", err
	}
	actual, err := run("show", "-s", "--format=%T %P", co.HeadSHA)
	if err != nil {
		return "", err
	}
	if actual != strings.Join([]string{tree, s.check.HeadSHA, s.check.BaseSHA}, " ") {
		return "", fmt.Errorf("%w: unexpected merge tree or parents", ErrUnsafeResolution)
	}
	if s.ownedSession != nil && m.editDirs[s.dir] == s.ownedSession {
		s.ownedSession.strict = false
	}
	return co.HeadSHA, nil
}

func (s *ConflictMerge) verifyStaged(staged string) error {
	allowed := make(map[string]bool, len(s.files))
	for _, path := range s.files {
		allowed[path] = true
	}
	unchanged := func(index string) []string {
		var entries []string
		for _, entry := range strings.Split(strings.TrimSuffix(index, "\x00"), "\x00") {
			if entry == "" {
				continue
			}
			_, path, _ := strings.Cut(entry, "\t")
			if !allowed[path] {
				entries = append(entries, entry)
			}
		}
		return entries
	}
	if !slices.Equal(unchanged(s.index), unchanged(staged)) {
		return fmt.Errorf("%w: staged changes outside conflict paths", ErrUnsafeResolution)
	}
	return nil
}
