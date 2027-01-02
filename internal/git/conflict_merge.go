package git

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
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
	root                                       string
	check                                      MergeCheck
	files                                      []string
	mergeable                                  map[string]bool
}

var ErrRejectedEdits = fmt.Errorf("%w: rejected coder edits", ErrUnsafeResolution)

var ErrUnsupportedConflict = errors.New("unsupported merge conflict")

func (m *WorktreeManager) BeginConflict(ctx context.Context, dir, repo, branch, provider string, mc MergeCheck) (*ConflictMerge, error) {
	if err := m.lock(ctx); err != nil {
		return nil, err
	}
	defer m.mu.Unlock()
	return m.beginConflictLocked(ctx, dir, repo, branch, provider, mc)
}

func (m *WorktreeManager) beginConflictLocked(ctx context.Context, dir, repo, branch, provider string, mc MergeCheck) (*ConflictMerge, error) {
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

func (s *ConflictMerge) UseProvider(provider string) error {
	trailer, err := providerTrailer(provider)
	if err != nil {
		return err
	}
	s.trailer = trailer
	return nil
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
	othersArgs := []string{"ls-files", "--others", "-z"}
	if s.manager.acceptIgnored.Load() {
		othersArgs = []string{"ls-files", "--others", "--exclude-standard", "-z"}
	}
	others, err := run(ctx, s.dir, othersArgs...)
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
	regular := make(map[string]bool)
	for _, entry := range strings.Split(strings.TrimSuffix(s.index, "\x00"), "\x00") {
		meta, path, ok := strings.Cut(entry, "\t")
		if !ok {
			return errors.New("invalid merge index")
		}
		if strings.HasSuffix(meta, " 0") {
			if strings.HasPrefix(meta, "H 100644 ") || strings.HasPrefix(meta, "H 100755 ") {
				regular[path] = true
			}
			continue
		}
		if !strings.HasPrefix(meta, "M 100644 ") && !strings.HasPrefix(meta, "M 100755 ") {
			return fmt.Errorf("%w: only regular files are supported: %q", ErrUnsupportedConflict, path)
		}
		if len(s.files) == 0 || s.files[len(s.files)-1] != path {
			s.files = append(s.files, path)
		}
	}
	if _, err := editPaths(s.dir, s.files); err != nil {
		return fmt.Errorf("%w: %w", ErrUnsupportedConflict, err)
	}
	differing, err := s.manager.runGit(ctx, s.dir, "diff-tree", "-r", "--no-renames", "--name-only", "-z", s.check.HeadSHA, s.check.BaseSHA)
	if err != nil {
		return err
	}
	s.mergeable = make(map[string]bool)
	for _, path := range splitNames(differing) {
		if regular[path] {
			s.mergeable[path] = true
		}
	}
	_, err = s.validate(ctx)
	return err
}

func splitNames(raw string) []string {
	if raw == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(raw, "\x00"), "\x00")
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
	physical := filepath.Clean(filepath.FromSlash(root))
	if s.root == "" {
		s.root = physical
	} else if physical != s.root {
		return fmt.Errorf("%w: merge workspace moved", ErrUnsafeResolution)
	}
	return checkEditHooks(ctx, m, s.dir)
}

func (s *ConflictMerge) Validate(ctx context.Context) error {
	if err := s.manager.lock(ctx); err != nil {
		return err
	}
	defer s.manager.mu.Unlock()
	_, err := s.validate(ctx)
	return err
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

func (s *ConflictMerge) validate(ctx context.Context) ([]string, error) {
	if err := s.verifyState(ctx); err != nil {
		return nil, err
	}
	run := func(args ...string) (string, error) { return s.manager.runGit(ctx, s.dir, args...) }
	others, err := run("ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return nil, err
	}
	if others != "" {
		return nil, fmt.Errorf("%w: unexpected untracked merge files %q", ErrRejectedEdits, splitNames(others))
	}
	modified, err := run("ls-files", "--modified", "--deduplicate", "-z")
	if err != nil {
		return nil, err
	}
	deleted, err := run("ls-files", "--deleted", "--deduplicate", "-z")
	if err != nil {
		return nil, err
	}
	removed := splitNames(deleted)
	var adjusted []string
	for _, name := range splitNames(modified) {
		switch {
		case slices.Contains(s.files, name):
		case !s.mergeable[name]:
			return nil, fmt.Errorf("%w: edit outside the merged paths: %q", ErrRejectedEdits, name)
		case slices.Contains(removed, name):
			return nil, fmt.Errorf("%w: deletion of a cleanly merged file: %q", ErrRejectedEdits, name)
		default:
			adjusted = append(adjusted, name)
		}
	}
	if _, err := editPaths(s.dir, append(slices.Clone(s.files), adjusted...)); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrRejectedEdits, err)
	}
	return adjusted, nil
}

func (s *ConflictMerge) Commit(ctx context.Context) (string, error) {
	m := s.manager
	if err := m.lock(ctx); err != nil {
		return "", err
	}
	defer m.mu.Unlock()
	adjusted, err := s.validate(ctx)
	if err != nil {
		return "", err
	}
	run := func(args ...string) (string, error) { return m.runGit(ctx, s.dir, args...) }
	if _, err := run(append([]string{"--literal-pathspecs", "add", "-u", "--"}, append(slices.Clone(s.files), adjusted...)...)...); err != nil {
		return "", err
	}
	staged, err := run("ls-files", "-v", "--stage", "-z")
	if err != nil {
		return "", err
	}
	if err = s.verifyStaged(staged, adjusted); err != nil {
		return "", err
	}
	if err = s.rejectRestoredVersions(ctx, staged, adjusted); err != nil {
		return "", err
	}
	tree, err := run("write-tree")
	if err != nil {
		return "", err
	}
	message := []string{"commit", "-m", "Merge verified main into " + s.branch}
	if len(adjusted) > 0 {
		message = append(message, "-m", adjustedFilesHeading+quotedList(adjusted))
	}
	if _, err = run(append(message, "-m", s.trailer)...); err != nil {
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
	if len(adjusted) > 0 {
		slog.Info("conflict resolution adjusted cleanly merged files", "branch", s.branch, "head", co.HeadSHA, "files", adjusted)
	}
	return co.HeadSHA, nil
}

const adjustedFilesHeading = "Files adjusted outside the textual conflicts:\n"

func quotedList(paths []string) string {
	items := make([]string, len(paths))
	for i, path := range paths {
		items[i] = fmt.Sprintf("- %q", path)
	}
	return strings.Join(items, "\n")
}

func (s *ConflictMerge) rejectRestoredVersions(ctx context.Context, staged string, adjusted []string) error {
	if len(adjusted) == 0 {
		return nil
	}
	run := func(args ...string) (string, error) { return s.manager.runGit(ctx, s.dir, args...) }
	ancestors, err := run("merge-base", "--all", s.check.HeadSHA, s.check.BaseSHA)
	if err != nil {
		return err
	}
	earlier := make(map[string]bool)
	for _, revision := range append([]string{s.check.HeadSHA, s.check.BaseSHA}, strings.Fields(ancestors)...) {
		tree, err := run(append([]string{"--literal-pathspecs", "ls-tree", "-r", "-z", revision, "--"}, adjusted...)...)
		if err != nil {
			return err
		}
		for _, entry := range splitNames(tree) {
			meta, path, _ := strings.Cut(entry, "\t")
			if fields := strings.Fields(meta); len(fields) == 3 {
				earlier[fields[2]+"\t"+path] = true
			}
		}
	}
	for _, entry := range splitNames(staged) {
		meta, path, _ := strings.Cut(entry, "\t")
		if fields := strings.Fields(meta); len(fields) == 4 && slices.Contains(adjusted, path) && earlier[fields[2]+"\t"+path] {
			return fmt.Errorf("%w: earlier version of a cleanly merged file restored: %q", ErrRejectedEdits, path)
		}
	}
	return nil
}

func (s *ConflictMerge) verifyStaged(staged string, adjusted []string) error {
	outsideConflict := func(index string) []string {
		var entries []string
		for _, entry := range splitNames(index) {
			meta, path, _ := strings.Cut(entry, "\t")
			if slices.Contains(s.files, path) {
				continue
			}
			if fields := strings.Fields(meta); len(fields) == 4 && slices.Contains(adjusted, path) {
				entry = strings.Join([]string{fields[0], fields[1], fields[3]}, " ") + "\t" + path
			}
			entries = append(entries, entry)
		}
		return entries
	}
	if !slices.Equal(outsideConflict(s.index), outsideConflict(staged)) {
		return fmt.Errorf("%w: staged changes beyond the accepted contents", ErrRejectedEdits)
	}
	return nil
}
