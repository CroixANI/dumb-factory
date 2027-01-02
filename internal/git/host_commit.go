package git

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unicode"

	"dumb-factory/internal/config"
)

var ErrCheckoutMoved = errors.New("checkout differs from the expected one")

type EditSession struct {
	manager                   *WorktreeManager
	repo, newBranch, provider string
	dir, private              string
	checkout                  VerifiedCheckout
	expected                  VerifiedCheckout
	committed                 string
	strict                    bool
}

func (s *EditSession) BaseHead() string { return s.checkout.HeadSHA }

func (s *EditSession) CommittedHead() string { return s.committed }

func (s *EditSession) Branch() string { return s.checkout.Branch }

func (s *EditSession) Expect(branch, head string) {
	s.expected = VerifiedCheckout{Branch: branch, HeadSHA: head}
}

func (s *EditSession) Attempt(provider string, clean bool) {
	s.provider, s.strict = provider, clean
}

func (m *WorktreeManager) EditSession(repo, newBranch, provider string) *EditSession {
	return &EditSession{manager: m, repo: repo, newBranch: newBranch, provider: provider}
}

func (m *WorktreeManager) CleanEditSession(repo, newBranch, provider string) *EditSession {
	s := m.EditSession(repo, newBranch, provider)
	s.strict = true
	return s
}

func (s *EditSession) Begin(ctx context.Context, dir string) (string, func(context.Context, []string, string) error, error) {
	m, repo, newBranch := s.manager, s.repo, s.newBranch
	if err := m.lock(ctx); err != nil {
		return "", nil, err
	}
	defer m.mu.Unlock()
	if filepath.Dir(dir) != m.WorktreesDir() {
		return "", nil, errors.New("outside managed worktrees")
	}
	private, err := m.privateGitDirLocked(ctx, dir)
	if err != nil {
		return "", nil, err
	}
	if err = m.checkEditDir(ctx, dir, private); err != nil {
		return "", nil, err
	}
	checker := NewChecker(m.runGit)
	root, err := checker.VerifyRepository(ctx, dir, repo)
	if err != nil || !m.managedRoot(root, dir) {
		return "", nil, errors.New("unverified edit workspace")
	}
	if err = checkEditHooks(ctx, m, dir); err != nil {
		return "", nil, err
	}
	if err = refuseUnfinished(private); err != nil {
		return "", nil, err
	}
	if s.strict {
		reason, err := s.pendingEdits(ctx, dir)
		if err != nil {
			return "", nil, err
		}
		if reason != "" {
			return "", nil, errors.New(reason)
		}
	}
	if s.dir != "" {
		if dir != s.dir || private != s.private {
			return "", nil, errors.New("edit session worktree changed")
		}
		if err := s.verifyBase(ctx); err != nil {
			return "", nil, fmt.Errorf("%w: %w", ErrCheckoutMoved, err)
		}
		return s.checkout.Branch, s.commit, nil
	}
	if err := s.verifyExpected(ctx, dir); err != nil {
		return "", nil, err
	}
	if newBranch != "" {
		if strings.HasSuffix(newBranch, "-") {
			token, err := newToken()
			if err != nil {
				return "", nil, err
			}
			newBranch += token
		}
		if err := ValidateBranchName(newBranch); err != nil {
			return "", nil, err
		}
		ref, err := m.runGit(ctx, dir, "rev-parse", "--abbrev-ref", "HEAD")
		if err != nil || ref != "HEAD" {
			return "", nil, errors.New("expected detached edit workspace")
		}
		if strings.HasSuffix(s.newBranch, "-") {
			_, err = m.runGit(ctx, dir, "switch", "--no-track", "-c", newBranch, "HEAD")
		} else {
			err = m.checkoutArchiveLocked(ctx, dir, newBranch)
		}
		if err != nil {
			return "", nil, err
		}
	}
	checkout, err := checker.VerifyCheckout(ctx, dir, repo, newBranch)
	if err != nil {
		return "", nil, err
	}
	if m.leases[dir] == nil {
		if m.editDirs == nil {
			m.editDirs = make(map[string]*EditSession)
		}
		m.editDirs[dir] = s
	}
	s.dir, s.private, s.checkout = dir, private, checkout
	return checkout.Branch, s.commit, nil
}

func (s *EditSession) verifyExpected(ctx context.Context, dir string) error {
	want := s.expected
	if want.HeadSHA == "" {
		return nil
	}
	query := []string{"rev-parse", "--abbrev-ref", "HEAD"}
	if want.Branch != "" {
		query = []string{"rev-parse", "--symbolic-full-name", "HEAD"}
	}
	ref, err := s.manager.runGit(ctx, dir, query...)
	if err != nil {
		return err
	}
	head, err := NewChecker(s.manager.runGit).ResolveCommit(ctx, dir, "HEAD")
	if err != nil {
		return err
	}
	wantRef := "HEAD"
	if want.Branch != "" {
		wantRef = BranchRef(want.Branch)
	}
	if ref != wantRef || !strings.EqualFold(head, want.HeadSHA) {
		return fmt.Errorf("%w: %s at %s, want %s at %s", ErrCheckoutMoved, ref, head, wantRef, want.HeadSHA)
	}
	return nil
}

func refuseUnfinished(private string) error {
	op, err := unfinishedOperation(private)
	if err != nil {
		return fmt.Errorf("rule out an unfinished Git operation: %w", err)
	}
	if op != "" {
		return fmt.Errorf("%w: a %s is in progress", ErrCheckoutMoved, op)
	}
	return nil
}

func (s *EditSession) verifyBase(ctx context.Context) error {
	return s.verifyBaseWith(ctx, s.manager.runGit)
}

func (s *EditSession) verifyBaseWith(ctx context.Context, git Runner) error {
	run := func(args ...string) (string, error) { return git(ctx, s.dir, args...) }
	before := s.checkout
	if err := refuseUnfinished(s.private); err != nil {
		return err
	}
	branch, err := run("symbolic-ref", "--quiet", "HEAD")
	if err != nil || branch != BranchRef(before.Branch) {
		return errors.New("edit branch changed")
	}
	head, err := run("rev-parse", "HEAD")
	if err != nil || head != before.HeadSHA {
		return errors.New("edit head changed")
	}
	if _, err = run("diff", "--cached", "--quiet", "HEAD", "--"); err != nil {
		return errors.New("unexpected staged changes")
	}
	return nil
}

func (s *EditSession) commit(ctx context.Context, files []string, title string) error {
	m, dir, private, repo, before := s.manager, s.dir, s.private, s.repo, s.checkout
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	if err := m.checkEditDir(ctx, dir, private); err != nil {
		return err
	}
	run := func(args ...string) (string, error) { return m.runGit(ctx, dir, args...) }
	checker := NewChecker(m.runGit)
	root, err := checker.VerifyRepository(ctx, dir, repo)
	if err != nil || !m.managedRoot(root, dir) {
		return errors.New("edit workspace identity changed")
	}
	if err = s.verifyBase(ctx); err != nil {
		return err
	}
	trailer, err := providerTrailer(s.provider)
	if err != nil {
		return err
	}
	wanted, err := editPaths(dir, files)
	if err != nil {
		return err
	}
	paths, err := run("ls-files", "-z", "--modified", "--others", "--exclude-standard", "--deduplicate")
	if err != nil {
		return err
	}
	if err = matchEdits(paths, wanted); err != nil {
		return err
	}
	if err = checkEditHooks(ctx, m, dir); err != nil {
		return err
	}
	if _, err = run(append([]string{"--literal-pathspecs", "add", "--"}, files...)...); err != nil {
		return err
	}
	staged, err := run("diff", "--cached", "--no-renames", "--name-only", "-z", "HEAD", "--")
	if err != nil {
		return err
	}
	if err = matchEdits(staged, wanted); err != nil {
		return err
	}
	msg := strings.TrimSpace(title)
	if msg == "" || len(msg) > 200 || strings.IndexFunc(msg, unicode.IsControl) >= 0 {
		msg = fmt.Sprintf("Apply verified %s edits on %s", s.provider, before.Branch)
	}
	if _, err = run("commit", "-m", msg, "-m", trailer); err != nil {
		return err
	}
	after, err := checker.VerifyCheckout(ctx, dir, repo, before.Branch)
	if err == nil {
		s.committed = after.HeadSHA
	}
	return err
}

func providerTrailer(provider string) (string, error) {
	var trailer string
	switch provider {
	case config.ProviderCodex:
		trailer = "Co-Authored-By: Codex <noreply@openai.com>"
	case config.ProviderClaude:
		trailer = "Co-Authored-By: Claude <noreply@anthropic.com>"
	case config.ProviderAntigravity:
		trailer = "Co-Authored-By: Antigravity <noreply@google.com>"
	default:
		return "", errors.New("unknown edit provider")
	}
	return trailer, nil
}

func editPaths(dir string, files []string) (map[string]bool, error) {
	if len(files) == 0 || len(files) > 512 {
		return nil, errors.New("invalid edit file count")
	}
	wanted := make(map[string]bool, len(files))
	for _, name := range files {
		if !fs.ValidPath(name) || name == "." || strings.TrimSpace(name) != name || strings.ContainsAny(name, "\\\r\n\x00") || !filepath.IsLocal(name) || wanted[name] {
			return nil, errors.New("invalid edit path")
		}
		for _, part := range strings.Split(name, "/") {
			if ProtectedEditComponent(part) {
				return nil, errors.New("protected edit path")
			}
		}
		if info, err := os.Lstat(filepath.Join(dir, name)); !os.IsNotExist(err) && !errors.Is(err, syscall.ENOTDIR) && (err != nil || !info.Mode().IsRegular()) {
			return nil, errors.New("expected regular file or deletion")
		}
		wanted[name] = true
	}
	return wanted, nil
}

func ProtectedEditComponent(part string) bool {
	part = strings.ToLower(part)
	return part == ".git" || strings.HasPrefix(part, ".env") || part == ".ssh" || strings.HasSuffix(part, ".pem") || strings.HasSuffix(part, ".key")
}

func matchEdits(raw string, wanted map[string]bool) error {
	names := strings.Split(strings.TrimSuffix(raw, "\x00"), "\x00")
	seen := make(map[string]bool, len(names))
	for _, name := range names {
		if !wanted[name] || seen[name] {
			return errors.New("unexpected edit in worktree or index")
		}
		seen[name] = true
	}
	if len(seen) != len(wanted) {
		return errors.New("incomplete edit set")
	}
	return nil
}

func (m *WorktreeManager) checkEditDir(ctx context.Context, dir, private string) error {
	return checkEditDirWith(ctx, dir, private, m.gitIn)
}

func checkEditDirWith(ctx context.Context, dir, private string, git Runner) error {
	actual, err := git(ctx, dir, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return err
	}
	if !sameFile(actual, private) {
		return fmt.Errorf("%w: edit checkout registration changed", ErrUnsafeResolution)
	}
	return nil
}

func (m *WorktreeManager) releaseEditsLocked(ctx context.Context, dir string) error {
	session, ok := m.editDirs[dir]
	if !ok {
		return nil
	}
	if err := m.checkEditDir(ctx, dir, session.private); err != nil {
		return fmt.Errorf("retained %q: %w", dir, err)
	}
	status, err := session.pendingEdits(ctx, dir)
	if err == nil && session.newBranch == session.checkout.Branch && (status != "" || session.committed != "") {
		if err = session.preserveArchiveBranch(ctx); err != nil {
			return fmt.Errorf("retain archive at %q: %w", dir, err)
		}
	}
	if err != nil || status != "" {
		return fmt.Errorf("retained coder edits for manual recovery at %q", dir)
	}
	delete(m.editDirs, dir)
	return nil
}

func (m *WorktreeManager) managedRoot(root, dir string) bool {
	entry, err := os.Lstat(dir)
	if err != nil || entry.Mode().Type() != fs.ModeDir {
		return false
	}
	physical := filepath.Clean(filepath.FromSlash(root))
	if filepath.Base(physical) != filepath.Base(dir) {
		return false
	}
	return m.isWorktreesDir(filepath.Dir(physical)) && samePath(physical, dir)
}

func (m *WorktreeManager) isWorktreesDir(dir string) bool {
	if m.worktreesID == nil {
		return false
	}
	info, err := os.Stat(dir)
	if err != nil || !os.SameFile(info, m.worktreesID) {
		return false
	}
	if sameSpelling(dir, m.worktreesReal) {
		return true
	}
	resolved, err := filepath.EvalSymlinks(dir)
	return err == nil && sameSpelling(resolved, m.worktreesReal)
}

func sameSpelling(a, b string) bool {
	return a == b || (strings.EqualFold(a, b) && caseInsensitivePath(b))
}

func checkEditHooks(ctx context.Context, m *WorktreeManager, dir string) error {
	hooks, err := m.runGit(ctx, dir, "rev-parse", "--path-format=absolute", "--git-path", "hooks")
	if err != nil {
		return err
	}
	if !filepath.IsAbs(hooks) {
		return errors.New("cannot establish Git hooks directory")
	}
	if within(dir, filepath.FromSlash(hooks)) {
		return errors.New("refusing Git hooks inside the editable checkout")
	}
	return nil
}

func (m *WorktreeManager) checkoutArchiveLocked(ctx context.Context, dir, branch string) error {
	list, err := m.git(ctx, "worktree", "list", "--porcelain")
	if err != nil {
		return err
	}
	holder, err := m.branchHolderLocked(ctx, parseWorktreeList(list), branch)
	if err != nil {
		return err
	}
	if holder != "" {
		return fmt.Errorf("%w: %s at %q", ErrBranchBusy, branch, holder)
	}
	base, err := NewChecker(m.runGit).ResolveCommit(ctx, dir, "HEAD")
	if err != nil {
		return err
	}
	if err = m.advanceBranchLocked(ctx, branch, base); err != nil {
		return err
	}
	if _, err = m.runGit(ctx, dir, "switch", "--no-guess", branch); err != nil {
		return err
	}
	head, err := NewChecker(m.runGit).ResolveCommit(ctx, dir, "HEAD")
	if err != nil || head != base {
		return errors.New("archive branch changed during checkout")
	}
	return nil
}

func (s *EditSession) pendingEdits(ctx context.Context, dir string) (string, error) {
	if s.strict {
		if op, err := s.manager.operationInProgress(ctx, dir); op != "" || err != nil {
			return op, err
		}
		return s.manager.uncleanReason(ctx, dir)
	}
	return s.manager.gitIn(ctx, dir, "status", "--porcelain", "--untracked-files=all")
}

func (s *EditSession) retainBeforeRetry(ctx context.Context) error {
	m := s.manager
	if err := m.checkEditDir(ctx, s.dir, s.private); err != nil {
		return err
	}
	status, err := s.pendingEdits(ctx, s.dir)
	if err != nil || status == "" {
		return err
	}
	token, err := newToken()
	if err != nil {
		return err
	}
	target := filepath.Join(filepath.Dir(m.runtimeRoot), "retained-"+token)
	current, err := m.gitIn(ctx, s.dir, "symbolic-ref", "--quiet", "HEAD")
	if err != nil || current != BranchRef(s.checkout.Branch) {
		return fmt.Errorf("retained checkout changed at %q", s.dir)
	}
	if err = checkEditHooks(ctx, m, s.dir); err != nil {
		return err
	}
	if _, err = m.git(ctx, "worktree", "move", s.dir, target); err != nil {
		return err
	}
	delete(m.editDirs, s.dir)
	slog.Warn("moved previous edits for manual recovery", "original", s.dir, "retained", target)
	return nil
}

func (s *EditSession) preserveArchiveBranch(ctx context.Context) error {
	m := s.manager
	expected := s.checkout.HeadSHA
	if s.committed != "" {
		expected = s.committed
	}
	current, err := m.gitIn(ctx, s.dir, "symbolic-ref", "--quiet", "HEAD")
	if err != nil || current != BranchRef(s.checkout.Branch) {
		return errors.New("archive checkout changed")
	}
	head, err := m.gitIn(ctx, s.dir, "rev-parse", "HEAD")
	if err != nil {
		return err
	}
	if s.committed != "" {
		localOnly, err := m.unpublishedLocked(ctx, s.checkout.Branch, head)
		if err != nil || !localOnly {
			return err
		}
	}
	if head != expected {
		return errors.New("archive head changed")
	}
	if err = checkEditHooks(ctx, m, s.dir); err != nil {
		return err
	}
	token, err := newToken()
	if err != nil {
		return err
	}
	retained := "work/retained-" + token
	if _, err = m.gitIn(ctx, s.dir, "branch", "-m", retained); err != nil {
		return err
	}
	slog.Warn("preserved archive for manual recovery", "original", s.checkout.Branch, "branch", retained)
	s.checkout.Branch = retained
	return nil
}
