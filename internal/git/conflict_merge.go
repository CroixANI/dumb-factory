package git

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

type ConflictMerge struct {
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
	if op, err := m.operationInProgress(ctx, dir); err != nil || op != "" {
		return nil, errors.New("cannot start merge during another operation")
	}
	co, err := NewChecker(m.runGit).VerifyCheckout(ctx, dir, repo, branch)
	if err != nil || co.HeadSHA != mc.HeadSHA {
		return nil, errors.New("conflict checkout changed")
	}
	_, err = m.runGit(ctx, dir, "-c", "rerere.enabled=false", "merge", "--no-autostash", "--no-ff", "--no-commit", mc.BaseSHA)
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		return nil, errors.New("expected a conflicting merge")
	}
	s.index, err = m.runGit(ctx, dir, "ls-files", "-v", "--stage", "-z")
	if err != nil {
		return nil, err
	}
	for _, entry := range strings.Split(strings.TrimSuffix(s.index, "\x00"), "\x00") {
		meta, path, ok := strings.Cut(entry, "\t")
		if !ok {
			return nil, errors.New("invalid merge index")
		}
		if strings.HasSuffix(meta, " 0") {
			continue
		}
		if !strings.HasPrefix(meta, "M 100644 ") && !strings.HasPrefix(meta, "M 100755 ") {
			return nil, errors.New("unsupported conflict mode")
		}
		if len(s.files) == 0 || s.files[len(s.files)-1] != path {
			s.files = append(s.files, path)
		}
	}
	if err = s.validate(ctx); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *ConflictMerge) identity(ctx context.Context) error {
	m := s.manager
	private, err := m.privateGitDirLocked(ctx, s.dir)
	if err != nil || private != s.private {
		return errors.New("merge registration changed")
	}
	if err = m.checkEditDir(ctx, s.dir, s.private); err != nil {
		return err
	}
	root, err := NewChecker(m.runGit).VerifyRepository(ctx, s.dir, s.repo)
	if err != nil || !samePath(root, s.dir) {
		return errors.New("merge workspace changed")
	}
	return checkEditHooks(ctx, m, s.dir)
}

func (s *ConflictMerge) Validate(ctx context.Context) error {
	if err := s.manager.lock(ctx); err != nil {
		return err
	}
	defer s.manager.mu.Unlock()
	return s.validate(ctx)
}

func (s *ConflictMerge) validate(ctx context.Context) error {
	if err := s.identity(ctx); err != nil {
		return err
	}
	run := func(args ...string) (string, error) { return s.manager.runGit(ctx, s.dir, args...) }
	ref, err := run("symbolic-ref", "--quiet", "HEAD")
	if err != nil || ref != BranchRef(s.branch) {
		return errors.New("merge branch changed")
	}
	head, err := run("rev-parse", "HEAD")
	if err != nil || head != s.check.HeadSHA {
		return errors.New("merge head changed")
	}
	for _, marker := range operationMarkers {
		if marker.name != "MERGE_HEAD" {
			if _, err := os.Lstat(filepath.Join(s.private, marker.name)); !os.IsNotExist(err) {
				return errors.New("unexpected operation during merge")
			}
		}
	}
	base, err := os.ReadFile(filepath.Join(s.private, "MERGE_HEAD"))
	if err != nil || strings.TrimSpace(string(base)) != s.check.BaseSHA {
		return errors.New("merge base changed")
	}
	index, err := run("ls-files", "-v", "--stage", "-z")
	if err != nil || index != s.index {
		return errors.New("merge index changed")
	}
	wanted, err := editPaths(s.dir, s.files)
	if err != nil {
		return err
	}
	others, err := run("ls-files", "--others", "--exclude-standard", "-z")
	if err != nil || others != "" {
		return errors.New("unexpected untracked merge files")
	}
	modified, err := run("ls-files", "--modified", "--deduplicate", "-z")
	if err != nil {
		return err
	}
	for _, name := range strings.Split(strings.TrimSuffix(modified, "\x00"), "\x00") {
		if name != "" && !wanted[name] {
			return errors.New("edit outside conflict paths")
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
	if err := s.validate(ctx); err != nil {
		return "", err
	}
	run := func(args ...string) (string, error) { return m.runGit(ctx, s.dir, args...) }
	if _, err := run(append([]string{"--literal-pathspecs", "add", "--"}, s.files...)...); err != nil {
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
	if err != nil || actual != strings.Join([]string{tree, s.check.HeadSHA, s.check.BaseSHA}, " ") {
		return "", errors.New("unexpected merge tree or parents")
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
		return errors.New("staged changes outside conflict paths")
	}
	return nil
}
