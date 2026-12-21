// Package git manages the per-process runtime directory of dumb-factory and
// the isolated, detached git worktrees used to run coders on individual
// issues concurrently without touching the repository's primary checkout.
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
	"time"

	"dumb-factory/internal/hostcmd"
)

const (
	// appDirName is the directory created under the user cache directory.
	appDirName = "dumb-factory"
	// worktreesDirName is the runtime root subdirectory holding worktrees.
	worktreesDirName = "worktrees"
	// runTimestampLayout formats the run directory timestamp (YYYYMMDD-HHMMSS).
	runTimestampLayout = "20060102-150405"
	// dirPerm is the owner-only permission applied to runtime directories.
	dirPerm os.FileMode = 0o700
	// originMainRef is the remote-tracking ref worktrees are based on.
	originMainRef = "refs/remotes/origin/main"
)

// WorktreeManager owns a per-process runtime root and creates/removes
// detached git worktrees for individual issues. It serializes host-managed
// fetches and branch and worktree changes in the shared repository.
// Construct it with NewWorktreeManager.
type WorktreeManager struct {
	repoDir        string
	runtimeRoot    string
	worktreesDir   string
	runGit         Runner
	cleanupContext func() (context.Context, context.CancelFunc)

	mu worktreeMutex
	// leases holds every verified branch worktree that is active or retained
	// for manual recovery, keyed by its cleaned path. Guarded by mu.
	leases map[string]*BranchWorktree
	// editDirs pins ordinary Codex worktrees until clean removal. Guarded by mu.
	editDirs map[string]string
}

// worktreeMutex serializes repository operations with cancellable waits.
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

// NewWorktreeManager allocates the per-process runtime root at
// <os.UserCacheDir()>/dumb-factory/<owner>-<repo>/<YYYYMMDD-HHMMSS>-pid-<PID>/
// (falling back to os.TempDir() only if os.UserCacheDir() fails), creates its
// worktrees/ subdirectory with 0700 permissions, and returns a manager for the
// git repository at repoDir.
func NewWorktreeManager(repoDir, owner, repo string) (*WorktreeManager, error) {
	return newWorktreeManager(repoDir, runtimeBaseDir(), owner, repo, time.Now(), os.Getpid())
}

// runtimeBaseDir returns os.UserCacheDir(), or os.TempDir() if the user cache
// directory cannot be resolved.
func runtimeBaseDir() string {
	base, err := os.UserCacheDir()
	if err != nil || base == "" {
		return os.TempDir()
	}
	return base
}

// newWorktreeManager is the testable constructor behind NewWorktreeManager.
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
	// MkdirAll is subject to umask and leaves pre-existing parents untouched;
	// enforce owner-only permissions on the directories this process owns.
	for _, dir := range []string{root, worktrees} {
		if err := os.Chmod(dir, dirPerm); err != nil {
			return nil, fmt.Errorf("set permissions on %s: %w", dir, err)
		}
	}

	return &WorktreeManager{
		repoDir:        absRepo,
		runtimeRoot:    root,
		worktreesDir:   worktrees,
		runGit:         hostcmd.Git,
		cleanupContext: hostcmd.CleanupContext,
		mu:             make(worktreeMutex, 1),
	}, nil
}

// RuntimeRoot returns this process's run directory
// (<...>/dumb-factory/<owner>-<repo>/<YYYYMMDD-HHMMSS>-pid-<PID>).
func (m *WorktreeManager) RuntimeRoot() string { return m.runtimeRoot }

// WorktreesDir returns the directory holding per-issue worktrees.
func (m *WorktreeManager) WorktreesDir() string { return m.worktreesDir }

// WorktreePath returns the worktree path used for the given issue number.
func (m *WorktreeManager) WorktreePath(issueNumber int) string {
	return m.NamedWorktreePath(issueWorktreeName(issueNumber))
}

// NamedWorktreePath returns the worktree path used for the given workflow
// name: <WorktreesDir>/<sanitized name>. The name is sanitized into a single
// safe path segment, so it can never escape WorktreesDir.
func (m *WorktreeManager) NamedWorktreePath(name string) string {
	return filepath.Join(m.worktreesDir, sanitizeSegment(name))
}

// issueWorktreeName returns the worktree name used for an issue (issue-<N>).
func issueWorktreeName(issueNumber int) string {
	return "issue-" + strconv.Itoa(issueNumber)
}

// Prune runs `git worktree prune` on the repository to clear stale worktree
// metadata (e.g. left behind by previously crashed processes). It is bounded
// by hostcmd.CleanupTimeout.
func (m *WorktreeManager) Prune() error {
	if err := m.lock(context.Background()); err != nil {
		return err
	}
	defer m.mu.Unlock()
	ctx, cancel := m.cleanupContext()
	defer cancel()
	return m.pruneLocked(ctx)
}

// Prepare fetches origin main (falling back to local HEAD only if origin/main
// does not exist) and creates a detached worktree for the issue at
// <WorktreesDir>/issue-<N>. It returns the worktree path.
func (m *WorktreeManager) Prepare(ctx context.Context, issueNumber int) (string, error) {
	if issueNumber <= 0 {
		return "", fmt.Errorf("invalid issue number %d", issueNumber)
	}
	return m.PrepareNamed(ctx, issueWorktreeName(issueNumber))
}

// PrepareNamed fetches origin main (falling back to local HEAD only if
// origin/main does not exist) and creates a detached worktree at
// NamedWorktreePath(name), replacing any leftover worktree at that path. It is
// intended for non-issue orchestrator workflows (e.g. Milestone OpenSpec
// archiving) and returns the worktree path. Empty or whitespace-only names are
// rejected.
func (m *WorktreeManager) PrepareNamed(ctx context.Context, name string) (string, error) {
	if strings.TrimSpace(name) == "" {
		return "", errors.New("worktree name is empty")
	}
	if err := m.lock(ctx); err != nil {
		return "", err
	}
	defer m.mu.Unlock()

	path := m.NamedWorktreePath(name)
	// A kept or leased checkout protects its path whether its directory exists
	// or not.
	if err := m.protectedLocked(path); err != nil {
		return "", err
	}
	base, err := m.resolveBaseCommitLocked(ctx)
	if err != nil {
		return "", err
	}

	if _, statErr := os.Stat(path); statErr == nil {
		// A leftover worktree with the same name in this run: start fresh.
		if err := m.removeLocked(ctx, path); err != nil {
			return "", err
		}
	}

	if _, err := m.git(ctx, "worktree", "add", "--detach", path, base); err != nil {
		return "", fmt.Errorf("git worktree add %s: %w", filepath.Base(path), err)
	}
	return path, nil
}

// ErrBranchBusy reports that a branch is already checked out in another
// worktree, for example by an active worker. Callers must not start a second
// writer on it.
var ErrBranchBusy = errors.New("branch is checked out in another worktree")

// ErrBranchDiverged reports that the local branch has commits that are not on
// origin. The branch is left untouched.
var ErrBranchDiverged = errors.New("local branch diverged from origin")

// PrepareBranch fetches origin main and origin/<branch>, fast-forwards (or
// creates) the local branch to the fetched remote head and checks it out in a
// worktree at NamedWorktreePath(name). It never resets local commits: a local
// branch that is not an ancestor of the remote head fails with
// ErrBranchDiverged, and one checked out elsewhere, or being rebased or
// bisected there, fails with ErrBranchBusy before any ref changes. It returns the worktree path and the checked-out commit. Callers validate
// branch as a publishable branch name first.
func (m *WorktreeManager) PrepareBranch(ctx context.Context, name, branch string) (string, string, error) {
	if strings.TrimSpace(name) == "" {
		return "", "", errors.New("worktree name is empty")
	}
	// Reject empty and option-like names before git sees them as arguments.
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
	// Before anything is fetched or any ref moves: a kept or leased checkout
	// protects its path whether its directory exists or not.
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
	// The branch must be free before any ref moves: also a worktree in the
	// middle of a detached rebase or bisect started on it holds it.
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

// fetchBranchLocked fetches origin main and force-updates the remote-tracking
// ref of branch, then returns the fetched commit. The caller must hold m.mu.
func (m *WorktreeManager) fetchBranchLocked(ctx context.Context, branch string) (string, error) {
	local := "refs/heads/" + branch
	remote := "refs/remotes/origin/" + branch
	if _, err := m.git(ctx, "fetch", "origin", "main", "+"+local+":"+remote); err != nil {
		return "", err
	}
	return m.git(ctx, "rev-parse", "--verify", "--end-of-options", remote+"^{commit}")
}

// advanceBranchLocked makes the local branch point at remoteSHA when that only
// creates it or moves it forward. A missing branch is created without
// upstream, an equal one is left alone, and an ancestor of remoteSHA moves
// with a compare-and-swap that fails if the branch moved meanwhile. A branch
// that is not an ancestor (ahead or diverged) fails with ErrBranchDiverged and
// stays untouched. The caller must hold m.mu and have excluded a checkout of
// the branch elsewhere.
func (m *WorktreeManager) advanceBranchLocked(ctx context.Context, branch, remoteSHA string) error {
	local := "refs/heads/" + branch
	localSHA, lerr := m.git(ctx, "rev-parse", "--verify", "--quiet", "--end-of-options", local+"^{commit}")
	if lerr != nil {
		// Only a plainly missing branch is created; a canceled or failed
		// read must not be mistaken for it.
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

// Cleanup removes the issue's worktree via `git worktree remove --force`,
// falls back to os.RemoveAll, and prunes stale worktree metadata. It is a
// no-op if the worktree does not exist. Cleanup does not depend on the work
// context: it still runs after shutdown, bounded by hostcmd.CleanupTimeout.
func (m *WorktreeManager) Cleanup(issueNumber int) error {
	return m.CleanupNamed(issueWorktreeName(issueNumber))
}

// CleanupNamed removes the named worktree via `git worktree remove --force`,
// falls back to os.RemoveAll, and prunes stale worktree metadata. It is a
// no-op if the worktree does not exist. Empty or whitespace-only names are
// rejected. Like Cleanup it runs with its own context bounded by
// hostcmd.CleanupTimeout, so it is attempted even after shutdown.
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

// Close removes this process's run directory (and any worktrees still inside
// it) without touching sibling run directories, then prunes worktree metadata.
// The prune is bounded by hostcmd.CleanupTimeout.
//
// Verified branch worktrees (PrepareVerifiedBranch) are treated differently:
// Close first releases each active one with the safe, non-forcing release, and
// the returned error reports what it did not simply remove:
//   - a checkout that cannot be proven clean, or holds work, is kept together
//     with the directories leading to it, and the error wraps
//     ErrWorktreeRetained and names its path. One that was already retained
//     (by Release, or by an add that failed) is kept without another attempt
//     to remove it: only an explicit Release retries;
//   - a clean checkout whose commits origin lacks is removed after those
//     commits were saved under a local ref, and the error wraps
//     ErrCommitsPreserved and names the ref.
//
// Like Release, Close requires every writer in the checkouts to be stopped
// first: it reads each checkout once and then removes it.
//
// A nil result therefore means nothing was kept and nothing needs attention.
// Every other worktree is removed as before, and the stale metadata of those is
// pruned only when no verified checkout was kept.
func (m *WorktreeManager) Close() error {
	return m.close(true)
}

// CloseWithoutPrune releases this manager's verified worktrees and removes
// its runtime directory without pruning unrelated Git registrations. Use it
// for targeted operations that only prepare verified worktrees.
func (m *WorktreeManager) CloseWithoutPrune() error {
	return m.close(false)
}

func (m *WorktreeManager) close(prune bool) error {
	if err := m.lock(context.Background()); err != nil {
		return err
	}
	defer m.mu.Unlock()
	// The budget starts once the lock is held: another slot's fetch may have
	// held it for longer than the budget.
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
	for path := range m.editDirs {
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
	// A global prune would also drop the registration of a checkout that was
	// kept, a missing one included, and of unrelated vanished worktrees, with
	// the commits only they register. Nothing is pruned while anything is kept.
	if prune && len(keep) == 0 {
		if err := m.pruneLocked(ctx); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// resolveBaseCommitLocked fetches origin main and returns the commit to base
// new worktrees on. The caller must hold m.mu. If the fetch fails
// and origin/main does not exist locally, it falls back to HEAD; if
// origin/main exists but cannot be refreshed, the fetch error is returned
// rather than silently using a stale base.
func (m *WorktreeManager) resolveBaseCommitLocked(ctx context.Context) (string, error) {
	fetchErr := fetchOriginMain(ctx, m.runGit, m.repoDir)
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

// removeLocked removes the worktree at path and prunes metadata. The caller
// must hold m.mu.
func (m *WorktreeManager) removeLocked(ctx context.Context, path string) error {
	// Never force-remove a checkout that a verified branch lease owns or that
	// was retained for manual recovery.
	if err := m.protectedLocked(path); err != nil {
		return err
	}
	if err := m.releaseEditsLocked(ctx, path); err != nil {
		return err
	}
	var errs []error
	if _, err := os.Stat(path); err == nil {
		if _, err := m.git(ctx, "worktree", "remove", "--force", path); err != nil {
			// Fall back to deleting the directory; metadata is pruned below.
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

// pruneLocked runs `git worktree prune`. The caller must hold m.mu.
func (m *WorktreeManager) pruneLocked(ctx context.Context) error {
	if _, err := m.git(ctx, "worktree", "prune"); err != nil {
		return fmt.Errorf("git worktree prune: %w", err)
	}
	return nil
}

// git runs a bounded, cancellable git command in the repository directory
// and returns trimmed stdout. Errors include trimmed stderr.
func (m *WorktreeManager) git(ctx context.Context, args ...string) (string, error) {
	out, err := m.runGit(ctx, m.repoDir, args...)
	if err != nil {
		return "", fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
	}
	return out, nil
}

// sanitizeSegment converts an owner, repository or worktree name into a single safe
// path segment: characters outside [A-Za-z0-9._-] become '_', leading and
// trailing dots are replaced (preventing "." and ".." traversal), and empty
// input yields
// "unknown".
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
	// Windows silently strips trailing dots from path segments.
	if trimmed := strings.TrimRight(out, "."); len(trimmed) != len(out) {
		out = trimmed + strings.Repeat("_", len(out)-len(trimmed))
	}
	if out == "" {
		return "unknown"
	}
	return out
}
