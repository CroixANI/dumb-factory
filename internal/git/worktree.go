package git

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"dumb-factory/internal/hostcmd"
)

const (
	appDirName                     = "dumb-factory"
	worktreesDirName               = "worktrees"
	runTimestampLayout             = "20060102-150405"
	dirPerm            os.FileMode = 0o700
	originMainRef                  = "refs/remotes/origin/main"
)

type WorktreeManager struct {
	repoDir        string
	runtimeRoot    string
	worktreesDir   string
	worktreesReal  string
	worktreesID    os.FileInfo
	runGit         Runner
	wait           waitFunc
	cleanupContext func() (context.Context, context.CancelFunc)

	mu             worktreeMutex
	leases         map[string]*BranchWorktree
	editDirs       map[string]*EditSession
	held           map[string]*HeldError
	replacedMerges map[string]map[string]bool

	acceptIgnored atomic.Bool
}

type worktreeMutex chan struct{}

func (mu worktreeMutex) Lock()   { mu <- struct{}{} }
func (mu worktreeMutex) Unlock() { <-mu }

func (m *WorktreeManager) lock(ctx context.Context) error {
	if m == nil || m.mu == nil {
		return errors.New("worktree manager is not initialized")
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case m.mu <- struct{}{}:
		if err := ctx.Err(); err != nil {
			m.mu.Unlock()
			return err
		}
		return nil
	}
}

func NewWorktreeManager(repoDir, owner, repo string) (*WorktreeManager, error) {
	return newWorktreeManager(repoDir, runtimeBaseDir(), owner, repo, time.Now(), os.Getpid())
}

func runtimeBaseDir() string {
	base, err := os.UserCacheDir()
	if err != nil || base == "" {
		return os.TempDir()
	}
	return base
}

func newWorktreeManager(repoDir, baseDir, owner, repo string, now time.Time, pid int) (*WorktreeManager, error) {
	if strings.TrimSpace(repoDir) == "" {
		return nil, errors.New("repository directory is empty")
	}
	absRepo, err := filepath.Abs(repoDir)
	if err != nil {
		return nil, fmt.Errorf("resolve repository directory: %w", err)
	}

	repoKey := sanitizeSegment(owner) + "-" + sanitizeSegment(repo)
	runName := now.Format(runTimestampLayout) + "-pid-" + strconv.Itoa(pid)
	root := filepath.Join(baseDir, appDirName, repoKey, runName)
	worktrees := filepath.Join(root, worktreesDirName)

	if err := os.MkdirAll(worktrees, dirPerm); err != nil {
		return nil, fmt.Errorf("create runtime directory %s: %w", worktrees, err)
	}
	for _, dir := range []string{root, worktrees} {
		if err := os.Chmod(dir, dirPerm); err != nil {
			return nil, fmt.Errorf("set permissions on %s: %w", dir, err)
		}
	}
	identity, err := os.Lstat(worktrees)
	if err != nil || !identity.IsDir() {
		return nil, fmt.Errorf("runtime directory %s is not a directory", worktrees)
	}
	resolved, err := filepath.EvalSymlinks(worktrees)
	if err != nil {
		return nil, fmt.Errorf("resolve runtime directory %s: %w", worktrees, err)
	}

	return &WorktreeManager{
		repoDir:        absRepo,
		runtimeRoot:    root,
		worktreesDir:   worktrees,
		worktreesReal:  resolved,
		worktreesID:    identity,
		runGit:         hostcmd.Git,
		wait:           waitContext,
		cleanupContext: hostcmd.CleanupContext,
		mu:             make(worktreeMutex, 1),
	}, nil
}

func (m *WorktreeManager) AcceptIgnoredFiles(accept bool) {
	m.acceptIgnored.Store(accept)
}

func (m *WorktreeManager) RuntimeRoot() string { return m.runtimeRoot }

func (m *WorktreeManager) RepositoryDir() string { return m.repoDir }

func (m *WorktreeManager) WorktreesDir() string { return m.worktreesDir }

func (m *WorktreeManager) WorktreePath(issueNumber int) string {
	return m.NamedWorktreePath(issueWorktreeName(issueNumber))
}

func (m *WorktreeManager) NamedWorktreePath(name string) string {
	return filepath.Join(m.worktreesDir, sanitizeSegment(name))
}

func issueWorktreeName(issueNumber int) string {
	return "issue-" + strconv.Itoa(issueNumber)
}

func (m *WorktreeManager) Prune() error {
	if err := m.lock(context.Background()); err != nil {
		return err
	}
	defer m.mu.Unlock()
	ctx, cancel := m.cleanupContext()
	defer cancel()
	return m.pruneLocked(ctx)
}

func (m *WorktreeManager) Prepare(ctx context.Context, issueNumber int) (string, error) {
	path, _, err := m.PrepareIssue(ctx, issueNumber)
	return path, err
}

func (m *WorktreeManager) PrepareIssue(ctx context.Context, issueNumber int) (string, string, error) {
	if issueNumber <= 0 {
		return "", "", fmt.Errorf("invalid issue number %d", issueNumber)
	}
	return m.prepareNamed(ctx, issueWorktreeName(issueNumber))
}

func (m *WorktreeManager) PrepareNamed(ctx context.Context, name string) (string, error) {
	path, _, err := m.prepareNamed(ctx, name)
	return path, err
}

func (m *WorktreeManager) prepareNamed(ctx context.Context, name string) (string, string, error) {
	if strings.TrimSpace(name) == "" {
		return "", "", errors.New("worktree name is empty")
	}
	if err := m.lock(ctx); err != nil {
		return "", "", err
	}
	defer m.mu.Unlock()

	path := m.NamedWorktreePath(name)
	if err := m.protectedLocked(path); err != nil {
		return "", "", err
	}
	base, err := m.resolveBaseCommitLocked(ctx)
	if err != nil {
		return "", "", err
	}

	if session := m.editDirs[path]; session != nil {
		if err := session.retainBeforeRetry(ctx); err != nil {
			return "", "", err
		}
	}
	if _, statErr := os.Stat(path); statErr == nil {
		if err := m.removeLocked(ctx, path); err != nil {
			return "", "", err
		}
	}

	if _, err := m.git(ctx, "worktree", "add", "--detach", path, base); err != nil {
		return "", "", fmt.Errorf("git worktree add %s: %w", filepath.Base(path), err)
	}
	return path, base, nil
}

var ErrBranchBusy = errors.New("branch is checked out in another worktree")

var ErrBranchDiverged = errors.New("local branch diverged from origin")

func (m *WorktreeManager) PrepareBranch(ctx context.Context, name, branch string) (string, string, error) {
	if strings.TrimSpace(name) == "" {
		return "", "", errors.New("worktree name is empty")
	}
	if branch == "" || strings.HasPrefix(branch, "-") {
		return "", "", fmt.Errorf("invalid branch %q", branch)
	}
	if err := m.lock(ctx); err != nil {
		return "", "", err
	}
	defer m.mu.Unlock()
	if _, err := m.git(ctx, "check-ref-format", "--branch", branch); err != nil {
		return "", "", fmt.Errorf("check branch name %q: %w", branch, err)
	}

	path := m.NamedWorktreePath(name)
	if err := m.protectedLocked(path); err != nil {
		return "", "", err
	}
	remoteSHA, err := m.fetchBranchLocked(ctx, branch)
	if err != nil {
		return "", "", err
	}
	list, err := m.git(ctx, "worktree", "list", "--porcelain")
	if err != nil {
		return "", "", err
	}
	holder, err := m.branchHolderLocked(ctx, parseWorktreeList(list), branch)
	if err != nil {
		return "", "", err
	}
	if holder != "" {
		return "", "", fmt.Errorf("%w: %s is in use at %q", ErrBranchBusy, branch, holder)
	}
	if err := m.advanceBranchLocked(ctx, branch, remoteSHA); err != nil {
		return "", "", err
	}

	if _, statErr := os.Stat(path); statErr == nil {
		if err := m.removeLocked(ctx, path); err != nil {
			return "", "", err
		}
	}
	if _, err := m.git(ctx, "worktree", "add", path, branch); err != nil {
		return "", "", fmt.Errorf("git worktree add %s: %w", filepath.Base(path), err)
	}
	return path, remoteSHA, nil
}

func (m *WorktreeManager) fetchBranchLocked(ctx context.Context, branch string) (string, error) {
	local := "refs/heads/" + branch
	remote := "refs/remotes/origin/" + branch
	args := []string{"fetch", "origin", "main", "+" + local + ":" + remote}
	if err := retryFetch(ctx, m.wait, func() error {
		_, err := m.runGit(ctx, m.repoDir, args...)
		return err
	}); err != nil {
		return "", fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
	}
	return m.git(ctx, "rev-parse", "--verify", "--end-of-options", remote+"^{commit}")
}

func (m *WorktreeManager) advanceBranchLocked(ctx context.Context, branch, remoteSHA string) error {
	local := "refs/heads/" + branch
	localSHA, lerr := m.git(ctx, "rev-parse", "--verify", "--quiet", "--end-of-options", local+"^{commit}")
	if lerr != nil {
		if ctx.Err() != nil || !exitStatusOne(lerr) {
			return lerr
		}
		_, err := m.git(ctx, "branch", "--no-track", branch, remoteSHA)
		return err
	}
	if localSHA == remoteSHA {
		return nil
	}
	if _, aerr := m.git(ctx, "merge-base", "--is-ancestor", localSHA, remoteSHA); aerr != nil {
		var exitErr *exec.ExitError
		if errors.Is(aerr, context.Canceled) || errors.Is(aerr, context.DeadlineExceeded) ||
			!errors.As(aerr, &exitErr) || exitErr.ExitCode() != 1 {
			return aerr
		}
		return fmt.Errorf("%w: %s: %w", ErrBranchDiverged, branch, aerr)
	}
	_, err := m.git(ctx, "update-ref", local, remoteSHA, localSHA)
	return err
}

func (m *WorktreeManager) Cleanup(issueNumber int) error {
	return m.CleanupNamed(issueWorktreeName(issueNumber))
}

func (m *WorktreeManager) CleanupNamed(name string) error {
	if strings.TrimSpace(name) == "" {
		return errors.New("worktree name is empty")
	}
	if err := m.lock(context.Background()); err != nil {
		return err
	}
	defer m.mu.Unlock()
	ctx, cancel := m.cleanupContext()
	defer cancel()
	return m.removeLocked(ctx, m.NamedWorktreePath(name))
}

func (m *WorktreeManager) Close() error {
	return m.close(true)
}

func (m *WorktreeManager) CloseWithoutPrune() error {
	return m.close(false)
}

func (m *WorktreeManager) close(prune bool) error {
	if err := m.lock(context.Background()); err != nil {
		return err
	}
	defer m.mu.Unlock()
	ctx, cancel := m.cleanupContext()
	defer cancel()

	var errs []error
	var keep []string
	for _, b := range m.sortedLeasesLocked() {
		if b.retained != nil {
			errs = append(errs, b.retained)
			keep = append(keep, b.path)
			continue
		}
		ref, err := b.releaseLocked(ctx)
		switch {
		case err != nil:
			errs = append(errs, err)
			keep = append(keep, b.path)
		case ref != "":
			errs = append(errs, &PreservedError{Path: b.path, Branch: b.branch, Ref: ref})
		}
	}
	for path, held := range m.held {
		errs = append(errs, held)
		keep = append(keep, path)
	}
	for path := range m.editDirs {
		if m.held[path] != nil {
			continue
		}
		if err := m.releaseEditsLocked(ctx, path); err != nil {
			errs = append(errs, err)
			keep = append(keep, path)
		}
	}
	if len(keep) == 0 {
		if err := os.RemoveAll(m.runtimeRoot); err != nil {
			errs = append(errs, fmt.Errorf("remove runtime directory %s: %w", m.runtimeRoot, err))
		}
	} else if err := removeTreeExcept(m.runtimeRoot, keep); err != nil {
		errs = append(errs, fmt.Errorf("remove runtime directory %s: %w", m.runtimeRoot, err))
	}
	if prune && len(keep) == 0 {
		if err := m.pruneLocked(ctx); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (m *WorktreeManager) resolveBaseCommitLocked(ctx context.Context) (string, error) {
	fetchErr := fetchOriginMain(ctx, m.runGit, m.wait, m.repoDir)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return "", fmt.Errorf("git fetch origin main: %w", ctxErr)
	}
	if fetchErr == nil {
		return m.fetchedMainLocked(ctx, m.repoDir)
	}
	if _, err := m.git(ctx, "rev-parse", "--verify", "--quiet", originMainRef+"^{commit}"); err == nil {
		return "", fmt.Errorf("git fetch origin main: %w", fetchErr)
	}
	head, err := NewChecker(m.runGit).ResolveCommit(ctx, m.repoDir, "HEAD")
	if err != nil {
		return "", fmt.Errorf("origin/main does not exist and HEAD is not a valid commit: %w", err)
	}
	return head, nil
}

func (m *WorktreeManager) removeLocked(ctx context.Context, path string) error {
	if err := m.protectedLocked(path); err != nil {
		return err
	}
	if err := m.holdUnfinishedLocked(ctx, path); err != nil {
		return err
	}
	if err := m.releaseEditsLocked(ctx, path); err != nil {
		return err
	}
	m.forgetReplacedMergesLocked(path)
	var errs []error
	if _, err := os.Stat(path); err == nil {
		if _, err := m.git(ctx, "worktree", "remove", "--force", path); err != nil {
			if rmErr := os.RemoveAll(path); rmErr != nil {
				errs = append(errs, fmt.Errorf("remove worktree %s: %w", path, rmErr))
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		errs = append(errs, fmt.Errorf("stat worktree %s: %w", path, err))
	}
	if err := m.pruneLocked(ctx); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

func (m *WorktreeManager) pruneLocked(ctx context.Context) error {
	if _, err := m.git(ctx, "worktree", "prune"); err != nil {
		return fmt.Errorf("git worktree prune: %w", err)
	}
	return nil
}

func (m *WorktreeManager) git(ctx context.Context, args ...string) (string, error) {
	out, err := m.runGit(ctx, m.repoDir, args...)
	if err != nil {
		return "", fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
	}
	return out, nil
}

func sanitizeSegment(s string) string {
	s = strings.TrimSpace(s)
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	out := b.String()
	if trimmed := strings.TrimLeft(out, "."); len(trimmed) != len(out) {
		out = strings.Repeat("_", len(out)-len(trimmed)) + trimmed
	}
	if trimmed := strings.TrimRight(out, "."); len(trimmed) != len(out) {
		out = trimmed + strings.Repeat("_", len(out)-len(trimmed))
	}
	if out == "" {
		return "unknown"
	}
	return out
}
