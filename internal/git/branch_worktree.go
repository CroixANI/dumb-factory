package git

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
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

const preservedRefPrefix = "refs/dumb-factory/preserved/"

const lockReasonPrefix = "dumb-factory: verified branch worktree; unlock only after inspecting it"

const ownerMarker = "dumb-factory-owner"

func newToken() (string, error) {
	var token [8]byte
	if _, err := rand.Read(token[:]); err != nil {
		return "", fmt.Errorf("create an attempt token: %w", err)
	}
	return hex.EncodeToString(token[:]), nil
}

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

type PreservedError struct {
	Path   string
	Branch string
	Ref    string
}

func (e *PreservedError) Error() string {
	return fmt.Sprintf("worktree %q of branch %s was removed; its unpublished commits are preserved at %s", e.Path, e.Branch, e.Ref)
}

func (e *PreservedError) Is(target error) bool { return target == ErrCommitsPreserved }

func (e *RetainedError) Unwrap() error { return e.Cause }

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

func (b *BranchWorktree) Release() (preservedRef string, err error) {
	b.m.mu.Lock()
	defer b.m.mu.Unlock()
	ctx, cancel := b.m.cleanupContext()
	defer cancel()
	return b.releaseLocked(ctx)
}

func (b *BranchWorktree) Retain(reason string) *RetainedError {
	b.m.mu.Lock()
	defer b.m.mu.Unlock()
	if b.released {
		return nil
	}
	if b.retained == nil {
		_, _ = b.retainLocked("", reason, nil)
	}
	return b.retained
}

func (b *BranchWorktree) settleLocked() error {
	ctx, cancel := b.m.cleanupContext()
	defer cancel()
	return b.settleIn(ctx)
}

func (b *BranchWorktree) settleIn(ctx context.Context) error {
	ref, err := b.releaseLocked(ctx)
	if err == nil && ref != "" {
		return &PreservedError{Path: b.path, Branch: b.branch, Ref: ref}
	}
	return err
}

func (b *BranchWorktree) settleFailedAddLocked() error {
	ctx, cancel := b.m.cleanupContext()
	defer cancel()

	list, err := b.m.git(ctx, "worktree", "list", "--porcelain")
	if err != nil {
		return b.protectUnprovenLocked("the registered worktrees cannot be read", err)
	}
	entry := findWorktreeEntry(parseWorktreeList(list), b.path)
	if entry != nil && entry.locked && entry.lockReason == b.lockReason {
		if err := b.writeMarkerLocked(ctx); err != nil {
			return b.protectUnprovenLocked("the checkout may be this attempt's but its ownership could not be recorded", err)
		}
		return b.retainStoppedLocked()
	}
	if _, statErr := os.Lstat(b.path); entry == nil && errors.Is(statErr, os.ErrNotExist) {
		return nil
	} else if entry == nil && statErr != nil {
		return b.protectUnprovenLocked("the path cannot be inspected", statErr)
	}
	return b.protectUnprovenLocked("a worktree add failed and what is at this path was not provably created by it", nil)
}

func (b *BranchWorktree) retainStoppedLocked() error {
	_, err := b.retainLocked("", "the git command failed or was stopped; a hook it started may still be running in the checkout", nil)
	return err
}

func (b *BranchWorktree) protectUnprovenLocked(reason string, cause error) error {
	_, err := b.retainUnprovenLocked(reason, cause)
	return err
}

func (b *BranchWorktree) retainUnprovenLocked(reason string, cause error) (string, error) {
	ref, err := b.retainLocked("", reason, cause)
	b.retained.Unproven = true
	return ref, err
}

var errNotOwner = errors.New("not this attempt's registration")

func lockedFile(dir string) (string, error) {
	data, err := os.ReadFile(filepath.Join(dir, "locked"))
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(data)), nil
}

func sameFile(a, b string) bool {
	ia, errA := os.Stat(a)
	ib, errB := os.Stat(b)
	return errA == nil && errB == nil && os.SameFile(ia, ib)
}

func (b *BranchWorktree) writeMarkerLocked(ctx context.Context) error {
	fail := func(format string, args ...any) error {
		return fmt.Errorf("record the owner of the worktree: "+format, args...)
	}
	dir, err := b.m.privateGitDirLocked(ctx, b.path)
	if err != nil {
		return fail("%w", err)
	}
	actual, err := b.m.gitIn(ctx, b.path, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return fail("%w", err)
	}
	if !sameFile(actual, dir) {
		return fail("the checkout at the path is not the one registered in %q", dir)
	}
	if reason, err := lockedFile(dir); err != nil || reason != b.lockReason {
		return fail("the registration does not carry this attempt's lock (%v)", err)
	}
	marker := filepath.Join(dir, ownerMarker)
	f, err := os.OpenFile(marker, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fail("%w", err)
	}
	_, werr := f.WriteString(b.token + "\n")
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if reason, err := lockedFile(dir); werr != nil || err != nil || reason != b.lockReason {
		_ = os.Remove(marker)
		return fail("the lock changed while the marker was written (%v, %v)", werr, err)
	}
	b.gitDir = dir
	return nil
}

func (b *BranchWorktree) sameCheckoutLocked(ctx context.Context) error {
	if b.gitDir == "" {
		return errors.New("the private git directory of the checkout was never verified")
	}
	actual, err := b.m.gitIn(ctx, b.path, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return err
	}
	if !sameFile(actual, b.gitDir) {
		return fmt.Errorf("the directory at the path resolves to %q, not to %q", actual, b.gitDir)
	}
	return nil
}

func (b *BranchWorktree) ownsLocked(ctx context.Context, entry *worktreeEntry) (bool, error) {
	if entry.locked && entry.lockReason == b.lockReason {
		return true, nil
	}
	if !b.unlocked {
		return false, nil
	}
	switch err := b.markerOKLocked(ctx); {
	case err == nil:
		return true, nil
	case errors.Is(err, errNotOwner):
		return false, nil
	default:
		return false, err
	}
}

func (b *BranchWorktree) retainLocked(head, reason string, cause error) (string, error) {
	b.retained = &RetainedError{
		Path: b.path, Branch: b.branch, HeadSHA: head,
		PreservedRef: b.preservedRef, Reason: reason, Cause: cause,
	}
	b.m.leaseMapLocked()[b.path] = b
	return b.preservedRef, b.retained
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
	return uncleanReason(ctx, m.gitIn, path)
}

func (c Checker) UncommittedWork(ctx context.Context, path string) (string, error) {
	return uncleanReason(ctx, c.run, path)
}

func uncleanReason(ctx context.Context, run Runner, path string) (string, error) {
	out, err := run(ctx, path, "status", "--porcelain=v1", "--untracked-files=all", "--ignored=matching", "--ignore-submodules=none")
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(out) != "" {
		return "uncommitted work (staged, modified, untracked or ignored files)", nil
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

func (b *BranchWorktree) doneLocked() (string, error) {
	b.released = true
	b.retained = nil
	delete(b.m.leaseMapLocked(), b.path)
	return b.preservedRef, nil
}

func (b *BranchWorktree) markerOKLocked(ctx context.Context) error {
	if b.gitDir == "" {
		return fmt.Errorf("%w: no owner marker was recorded", errNotOwner)
	}
	dir, err := b.m.privateGitDirLocked(ctx, b.path)
	if err != nil {
		if errors.Is(err, errNoPrivateGitDir) {
			return fmt.Errorf("%w: %w", errNotOwner, err)
		}
		return err
	}
	if !sameFile(dir, b.gitDir) {
		return fmt.Errorf("%w: the path is registered in another directory", errNotOwner)
	}
	data, err := os.ReadFile(filepath.Join(dir, ownerMarker))
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%w: the owner marker is gone", errNotOwner)
	}
	if err != nil {
		return fmt.Errorf("read the owner of the worktree: %w", err)
	}
	if strings.TrimSpace(string(data)) != b.token {
		return fmt.Errorf("%w: the owner marker holds another token", errNotOwner)
	}
	return nil
}

func (b *BranchWorktree) releaseLocked(ctx context.Context) (string, error) {
	m := b.m
	if b.released {
		return b.preservedRef, nil
	}
	retain := b.retainLocked
	done := b.doneLocked

	list, err := m.git(ctx, "worktree", "list", "--porcelain")
	if err != nil {
		return b.retainUnprovenLocked("the registered worktrees cannot be read", err)
	}
	entry := findWorktreeEntry(parseWorktreeList(list), b.path)
	if entry != nil {
		owned, err := b.ownsLocked(ctx, entry)
		if err != nil {
			return b.retainUnprovenLocked("the owner of the registered worktree cannot be established", err)
		}
		if !owned {
			return b.retainUnprovenLocked("the worktree registered at this path is not provably this attempt's", nil)
		}
	}
	foreignLock := entry != nil && entry.locked && entry.lockReason != b.lockReason
	unlock := func(head string) (stop bool, ref string, err error) {
		if entry == nil || !entry.locked {
			return false, "", nil
		}
		fresh, err := m.git(ctx, "worktree", "list", "--porcelain")
		if err != nil {
			ref, rerr := b.settleFailureLocked(head, "the registration cannot be read again before the unlock", err)
			return true, ref, rerr
		}
		cur := findWorktreeEntry(parseWorktreeList(fresh), b.path)
		if cur == nil {
			ref, rerr := b.settleFailureLocked(head, "the checkout is not registered any more; not unlocking it", nil)
			return true, ref, rerr
		}
		if owned, oerr := b.ownsLocked(ctx, cur); oerr != nil || !owned || (cur.locked && cur.lockReason != b.lockReason) {
			ref, rerr := b.settleFailureLocked(head, "the registration or its lock changed since it was checked; not unlocking it", oerr)
			return true, ref, rerr
		}
		if !cur.locked {
			return false, "", nil
		}
		if err := b.markerOKLocked(ctx); err != nil {
			ref, rerr := b.retainUnprovenLocked("the lock is kept: the owner marker could not be verified", err)
			return true, ref, rerr
		}
		b.unlocked = true
		if _, err := m.git(ctx, "worktree", "unlock", b.path); err != nil {
			ref, rerr := b.settleFailureLocked(head, "git did not report the unlock", err)
			return true, ref, rerr
		}
		return false, "", nil
	}

	if _, err := os.Lstat(b.path); errors.Is(err, os.ErrNotExist) {
		if err := b.preserveMissingLocked(ctx, entry); err != nil {
			return retain("", "the directory is gone and its commits could not be preserved", err)
		}
		if entry == nil {
			return done()
		}
		if foreignLock {
			return retain("", "the vanished worktree is locked by something else; not unlocking it", nil)
		}
		if stop, ref, err := unlock(""); stop {
			return ref, err
		}
		if err := b.stillOursLocked(ctx, false); err != nil {
			return b.settleFailureLocked("", "the registration changed after the unlock; not removing it", err)
		}
		if _, err := m.git(ctx, "worktree", "remove", b.path); err != nil {
			return b.settleFailureLocked("", "the directory is gone but git did not remove its registration", err)
		}
		return done()
	} else if err != nil {
		return retain("", "the checkout path cannot be inspected", err)
	}

	if entry == nil {
		return b.retainUnprovenLocked("the path is not a worktree registered with this repository", nil)
	}
	if err := b.sameCheckoutLocked(ctx); err != nil {
		return b.retainUnprovenLocked("the directory at this path is not the checkout this attempt created", err)
	}
	head, err := m.gitIn(ctx, b.path, "rev-parse", "--verify", "--end-of-options", "HEAD^{commit}")
	if err != nil {
		return retain("", "HEAD cannot be read", err)
	}
	gitDir, err := m.gitIn(ctx, b.path, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return retain(head, "the private git directory cannot be read", err)
	}
	if err := b.preserveLocked(ctx, head); err != nil {
		return retain(head, "commits that origin does not have could not be preserved", err)
	}
	if err := b.preserveReflogLocked(ctx, gitDir, head); err != nil {
		return retain(head, "commits only the HEAD reflog reaches could not be ruled out or preserved", err)
	}
	switch {
	case entry.detached || entry.branch == "":
		return retain(head, "HEAD is detached", nil)
	case entry.branch != BranchRef(b.branch):
		return retain(head, fmt.Sprintf("attached to %s instead of %s", entry.branch, BranchRef(b.branch)), nil)
	case foreignLock:
		return retain(head, "the worktree is locked by something else; not unlocking it", nil)
	}
	if op, err := m.operationInProgress(ctx, b.path); err != nil {
		return retain(head, "an unfinished operation cannot be ruled out", err)
	} else if op != "" {
		return retain(head, "a "+op+" is in progress", nil)
	}
	dirty, err := m.uncleanReason(ctx, b.path)
	if err != nil {
		return retain(head, "the working tree state cannot be read", err)
	}
	if dirty != "" {
		return retain(head, dirty, nil)
	}
	if stop, ref, err := unlock(head); stop {
		return ref, err
	}
	if err := b.stillOursLocked(ctx, true); err != nil {
		return b.settleFailureLocked(head, "the registration changed after the unlock; not removing it", err)
	}
	if _, err := m.git(ctx, "worktree", "remove", b.path); err != nil {
		return b.settleFailureLocked(head, "git refused to remove the worktree", err)
	}
	return done()
}

func (b *BranchWorktree) stillOursLocked(ctx context.Context, dirExists bool) error {
	list, err := b.m.git(ctx, "worktree", "list", "--porcelain")
	if err != nil {
		return err
	}
	entry := findWorktreeEntry(parseWorktreeList(list), b.path)
	if entry == nil {
		return errors.New("the checkout is not registered any more")
	}
	owned, err := b.ownsLocked(ctx, entry)
	if err != nil {
		return err
	}
	if !owned {
		return errors.New("the registration at the path is not this attempt's any more")
	}
	if dirExists {
		return b.sameCheckoutLocked(ctx)
	}
	return nil
}

type reconcileState int

const (
	reconOwned reconcileState = iota
	reconGone
	reconUnproven
)

func (b *BranchWorktree) settleFailureLocked(head, reason string, cause error) (string, error) {
	state, rerr := b.reconcileLocked()
	switch state {
	case reconGone:
		if rerr == nil {
			return b.doneLocked()
		}
	case reconUnproven:
		return b.retainUnprovenLocked(reason, errors.Join(cause, rerr))
	}
	return b.retainLocked(head, reason, errors.Join(cause, rerr))
}

func (b *BranchWorktree) reconcileLocked() (reconcileState, error) {
	ctx, cancel := b.m.cleanupContext()
	defer cancel()
	list, err := b.m.git(ctx, "worktree", "list", "--porcelain")
	if err != nil {
		return reconUnproven, fmt.Errorf("restore the lock: read the registered worktrees: %w", err)
	}
	entry := findWorktreeEntry(parseWorktreeList(list), b.path)
	if entry == nil {
		if _, statErr := os.Lstat(b.path); errors.Is(statErr, os.ErrNotExist) {
			return reconGone, nil
		}
		return reconUnproven, errors.New("restore the lock: the path is not registered but exists; not touching it")
	}
	owned, err := b.ownsLocked(ctx, entry)
	if err != nil {
		return reconUnproven, fmt.Errorf("restore the lock: %w", err)
	}
	if !owned {
		return reconUnproven, errors.New("restore the lock: the registration at the path is not this attempt's any more; not touching it")
	}
	if entry.locked {
		b.unlocked = entry.lockReason != b.lockReason && b.unlocked
		return reconOwned, nil
	}
	if _, err := b.m.git(ctx, "worktree", "lock", "--reason", b.lockReason, b.path); err != nil {
		return reconOwned, fmt.Errorf("restore the lock: %w", err)
	}
	b.unlocked = false
	return reconOwned, nil
}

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
		if seen[commit] {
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
	gitDir, err := m.gitIn(ctx, path, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return "", err
	}
	for _, marker := range operationMarkers {
		if _, err := os.Lstat(filepath.Join(gitDir, marker.name)); err == nil {
			return marker.label, nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", err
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

func (m *WorktreeManager) protectedLocked(path string) error {
	for _, b := range m.sortedLeasesLocked() {
		if !samePath(b.path, path) {
			continue
		}
		if b.retained != nil {
			return b.retained
		}
		return fmt.Errorf("%w: %q holds branch %s", ErrWorktreeLeased, b.path, b.branch)
	}
	return nil
}

func (m *WorktreeManager) leaseMapLocked() map[string]*BranchWorktree {
	if m.leases == nil {
		m.leases = map[string]*BranchWorktree{}
	}
	return m.leases
}

func (m *WorktreeManager) sortedLeasesLocked() []*BranchWorktree {
	out := make([]*BranchWorktree, 0, len(m.leases))
	for _, b := range m.leases {
		out = append(out, b)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].path < out[j].path })
	return out
}

func removeTreeExcept(dir string, keep []string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	var errs []error
	for _, e := range entries {
		p := filepath.Join(dir, e.Name())
		kept, ancestor := false, false
		for _, k := range keep {
			if samePath(k, p) {
				kept = true
				continue
			}
			for q := filepath.Dir(k); q != filepath.Dir(q); q = filepath.Dir(q) {
				if samePath(q, p) {
					ancestor = true
					break
				}
			}
		}
		switch {
		case kept:
		case ancestor:
			if err := removeTreeExcept(p, keep); err != nil {
				errs = append(errs, err)
			}
		default:
			if err := os.RemoveAll(p); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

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
