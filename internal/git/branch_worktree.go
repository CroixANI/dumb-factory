package git

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"dumb-factory/internal/hostcmd"
)

var (
	ErrStaleHead            = errors.New("origin branch is not at the expected commit")
	ErrWorktreePathOccupied = errors.New("worktree path is occupied")
	ErrWorktreeLeased       = errors.New("worktree belongs to an active branch worktree")
	ErrCheckoutMismatch     = errors.New("checked-out worktree differs from the verified branch")
	ErrWorktreeRetained     = errors.New("worktree retained for manual recovery")
	ErrBranchSymbolic       = errors.New("local branch is a symbolic ref")
	ErrCommitsPreserved     = errors.New("unpublished commits preserved under a local ref")
)

type RetainedError struct {
	Path         string
	Branch       string
	HeadSHA      string
	PreservedRef string
	Reason       string
	Cause        error
	Unproven     bool
}

func (e *RetainedError) Error() string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "worktree %q retained for manual recovery (branch %s", e.Path, e.Branch)
	if e.HeadSHA != "" {
		fmt.Fprintf(&sb, ", HEAD %s", e.HeadSHA)
	}
	fmt.Fprintf(&sb, "): %s", e.Reason)
	if e.PreservedRef != "" {
		fmt.Fprintf(&sb, "; unpublished commits are preserved at %s", e.PreservedRef)
	}
	if e.Unproven {
		sb.WriteString("; it is not provably the checkout this attempt created, so it was left untouched and is not to be removed on its account")
	} else {
		sb.WriteString("; inspect the checkout and deal with the work, then call Release again. Removing it by hand discards its HEAD and the commits only its HEAD reflog reaches: save and verify them under a local ref first (see the verified branch worktree notes in docs/architecture.md)")
	}
	if e.Cause != nil {
		fmt.Fprintf(&sb, ": %v", e.Cause)
	}
	return sb.String()
}

func (e *RetainedError) Is(target error) bool { return target == ErrWorktreeRetained }

func (e *RetainedError) Unwrap() error { return e.Cause }

type PreservedError struct {
	Path   string
	Branch string
	Ref    string
}

func (e *PreservedError) Error() string {
	return fmt.Sprintf("worktree %q of branch %s was removed; its unpublished commits are preserved at %s", e.Path, e.Branch, e.Ref)
}

func (e *PreservedError) Is(target error) bool { return target == ErrCommitsPreserved }

type BranchWorktree struct {
	m          *WorktreeManager
	path       string
	branch     string
	head       string
	token      string
	lockReason string
	gitDir     string
	unlocked   bool

	preservedRef string
	retained     *RetainedError
	held         string
	released     bool
}

func (b *BranchWorktree) Path() string { return b.path }

func (b *BranchWorktree) Branch() string { return b.branch }

func (b *BranchWorktree) HeadSHA() string { return b.head }

func (m *WorktreeManager) PrepareVerifiedBranch(ctx context.Context, name, branch, expectedHead string) (*BranchWorktree, error) {
	if strings.TrimSpace(name) == "" || name != sanitizeSegment(name) {
		return nil, fmt.Errorf("invalid worktree name %q", name)
	}
	if err := ValidateBranchName(branch); err != nil {
		return nil, fmt.Errorf("invalid branch: %w", err)
	}
	expected := strings.ToLower(expectedHead)
	if !IsCommitID(expected) {
		return nil, fmt.Errorf("invalid expected head %q: want a full commit id", expectedHead)
	}
	if err := m.lock(ctx); err != nil {
		return nil, err
	}
	defer m.mu.Unlock()
	if _, err := m.git(ctx, "check-ref-format", "--branch", branch); err != nil {
		return nil, fmt.Errorf("check branch name %q: %w", branch, err)
	}
	path := m.NamedWorktreePath(name)

	if err := m.protectedLocked(path); err != nil {
		return nil, err
	}
	remoteSHA, err := m.fetchBranchLocked(ctx, branch)
	if err != nil {
		return nil, err
	}
	if remoteSHA != expected {
		return nil, fmt.Errorf("%w: %s is at %s, expected %s", ErrStaleHead, branch, remoteSHA, expected)
	}
	list, err := m.git(ctx, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, err
	}
	entries := parseWorktreeList(list)
	holder, err := m.branchHolderLocked(ctx, entries, branch)
	if err != nil {
		return nil, err
	}
	if holder != "" {
		return nil, fmt.Errorf("%w: %s is in use at %q", ErrBranchBusy, branch, holder)
	}
	if _, statErr := os.Lstat(path); statErr == nil || !errors.Is(statErr, os.ErrNotExist) {
		return nil, fmt.Errorf("%w: %q exists", ErrWorktreePathOccupied, path)
	}
	for _, e := range entries {
		if samePath(e.path, path) {
			return nil, fmt.Errorf("%w: %q is registered with git", ErrWorktreePathOccupied, path)
		}
	}
	tip, err := m.verifiedBranchTipLocked(ctx, branch, remoteSHA)
	if err != nil {
		return nil, err
	}

	token, err := newToken()
	if err != nil {
		return nil, err
	}
	b := &BranchWorktree{m: m, path: path, branch: branch, head: remoteSHA, token: token,
		lockReason: lockReasonPrefix + " [" + token + "]"}
	args := []string{"worktree", "add", "--lock", "--reason", b.lockReason}
	if tip == "" {
		args = append(args, "-b", branch, path, remoteSHA)
	} else {
		args = append(args, path, branch)
	}
	if _, err := m.git(ctx, args...); err != nil {
		addErr := fmt.Errorf("git worktree add %s: %w", filepath.Base(path), err)
		return nil, errors.Join(addErr, b.settleFailedAddLocked())
	}
	if err := b.writeMarkerLocked(ctx); err != nil {
		return nil, errors.Join(err, b.settleLocked())
	}
	if tip != "" && tip != remoteSHA {
		if err := b.verifyLocked(ctx, tip); err != nil {
			return nil, errors.Join(err, b.settleLocked())
		}
		if _, err := m.gitIn(ctx, path, "merge", "--ff-only", "--quiet", remoteSHA); err != nil {
			ffErr := fmt.Errorf("fast-forward %s to %s: %w", branch, remoteSHA, err)
			return nil, errors.Join(ffErr, b.retainStoppedLocked())
		}
	}
	if err := b.verifyLocked(ctx, remoteSHA); err != nil {
		return nil, errors.Join(err, b.settleLocked())
	}
	m.leaseMapLocked()[path] = b
	return b, nil
}

func (m *WorktreeManager) verifiedBranchTipLocked(ctx context.Context, branch, remoteSHA string) (string, error) {
	local := BranchRef(branch)
	if target, err := m.git(ctx, "symbolic-ref", "--quiet", local); err == nil {
		return "", fmt.Errorf("%w: %s points at %s", ErrBranchSymbolic, branch, target)
	} else if ctx.Err() != nil || !exitStatusOne(err) {
		return "", err
	}
	tip, err := m.git(ctx, "rev-parse", "--verify", "--quiet", "--end-of-options", local+"^{commit}")
	if err != nil {
		if ctx.Err() != nil || !exitStatusOne(err) {
			return "", err
		}
		return "", nil
	}
	if tip == remoteSHA {
		return tip, nil
	}
	if _, err := m.git(ctx, "merge-base", "--is-ancestor", tip, remoteSHA); err != nil {
		if ctx.Err() == nil && !errors.Is(err, context.DeadlineExceeded) && exitStatusOne(err) {
			return "", fmt.Errorf("%w: %s: %s", ErrBranchDiverged, branch, err.Error())
		}
		return "", err
	}
	return tip, nil
}

func (b *BranchWorktree) verifyLocked(ctx context.Context, want string) error {
	m := b.m
	read := func(what string, err error) error {
		if ctx.Err() != nil {
			return fmt.Errorf("verify new checkout: %w", ctx.Err())
		}
		return fmt.Errorf("%w: %s: %w", ErrCheckoutMismatch, what, err)
	}
	if err := b.sameCheckoutLocked(ctx); err != nil {
		return read("the directory is not the registered checkout", err)
	}
	list, err := m.git(ctx, "worktree", "list", "--porcelain")
	if err != nil {
		return read("read the registered worktrees", err)
	}
	switch entry := findWorktreeEntry(parseWorktreeList(list), b.path); {
	case entry == nil:
		return fmt.Errorf("%w: git does not register the checkout", ErrCheckoutMismatch)
	case !entry.locked || entry.lockReason != b.lockReason:
		return fmt.Errorf("%w: the checkout is not locked by this attempt", ErrCheckoutMismatch)
	case entry.branch != BranchRef(b.branch):
		return fmt.Errorf("%w: git registers it on %q instead of %s", ErrCheckoutMismatch, entry.branch, BranchRef(b.branch))
	}
	ref, err := m.gitIn(ctx, b.path, "symbolic-ref", "--quiet", "HEAD")
	if err != nil {
		return read("HEAD is detached or unreadable", err)
	}
	if ref != BranchRef(b.branch) {
		return fmt.Errorf("%w: attached to %s instead of %s", ErrCheckoutMismatch, ref, BranchRef(b.branch))
	}
	head, err := m.gitIn(ctx, b.path, "rev-parse", "--verify", "--end-of-options", "HEAD^{commit}")
	if err != nil {
		return read("read HEAD", err)
	}
	if head != want {
		return fmt.Errorf("%w: HEAD is %s, expected %s", ErrCheckoutMismatch, head, want)
	}
	dirty, err := m.uncleanReason(ctx, b.path)
	if err != nil {
		return read("read status", err)
	}
	if dirty != "" {
		return fmt.Errorf("%w: the new checkout is not clean: %s", ErrCheckoutMismatch, dirty)
	}
	return nil
}

func (m *WorktreeManager) uncleanReason(ctx context.Context, path string) (string, error) {
	return uncleanReason(ctx, m.gitIn, path, m.acceptIgnored.Load())
}

func (c Checker) UncommittedWork(ctx context.Context, path string) (string, error) {
	return uncleanReason(ctx, c.run, path, c.acceptIgnored)
}

func uncleanReason(ctx context.Context, run Runner, path string, acceptIgnored bool) (string, error) {
	args := []string{"status", "--porcelain=v1", "--untracked-files=all", "--ignored=matching", "--ignore-submodules=none"}
	reason := "uncommitted work (staged, modified, untracked or ignored files)"
	if acceptIgnored {
		args = []string{"status", "--porcelain=v1", "--untracked-files=all", "--ignored=no", "--ignore-submodules=none"}
		reason = "uncommitted work (staged, modified or untracked files)"
	}
	out, err := run(ctx, path, args...)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(out) != "" {
		return reason, nil
	}
	tracked, err := run(ctx, path, "ls-files", "-v", "-z")
	if err != nil {
		return "", err
	}
	for _, entry := range strings.Split(tracked, "\x00") {
		if entry != "" && entry[0] != 'H' {
			return "tracked files that status does not report (assume-unchanged, skip-worktree or unmerged)", nil
		}
	}
	return "", nil
}

func (m *WorktreeManager) gitIn(ctx context.Context, dir string, args ...string) (string, error) {
	out, err := hostcmd.Git(ctx, dir, args...)
	if err != nil {
		return "", fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
	}
	return out, nil
}
