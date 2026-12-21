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
	// ErrStaleHead reports that the fetched origin branch is not at the commit
	// the caller verified. Nothing was changed.
	ErrStaleHead = errors.New("origin branch is not at the expected commit")
	// ErrWorktreePathOccupied reports that the worktree path already exists or
	// is registered with Git. It is never replaced.
	ErrWorktreePathOccupied = errors.New("worktree path is occupied")
	// ErrWorktreeLeased reports that the path belongs to an active verified
	// branch worktree of this manager.
	ErrWorktreeLeased = errors.New("worktree belongs to an active branch worktree")
	// ErrCheckoutMismatch reports that the created worktree is not attached to
	// the requested branch at the verified commit, or is not clean.
	ErrCheckoutMismatch = errors.New("checked-out worktree differs from the verified branch")
	// ErrWorktreeRetained is matched by every *RetainedError: a checkout that
	// holds work or cannot be proven safe was kept for manual recovery.
	ErrWorktreeRetained = errors.New("worktree retained for manual recovery")
	// ErrBranchSymbolic reports that the local branch is a symbolic ref, so a
	// write to it would move whatever it points at. Nothing was changed.
	ErrBranchSymbolic = errors.New("local branch is a symbolic ref")
	// ErrCommitsPreserved is matched by every *PreservedError: a checkout was
	// removed after its commits that origin lacks were saved under a local ref.
	ErrCommitsPreserved = errors.New("unpublished commits preserved under a local ref")
)

// newCleanupContext starts the bounded budget of a cleanup. It is a variable
// so tests can observe when it is called.
var newCleanupContext = hostcmd.CleanupContext

// preservedRefPrefix is the namespace of local refs that keep commits not
// published to origin reachable after their worktree is gone. The host never
// deletes them.
const preservedRefPrefix = "refs/dumb-factory/preserved/"

// lockReasonPrefix starts the reason of the lock every verified worktree
// carries from creation. Git refuses to move or remove a locked worktree and
// never prunes its metadata, in this or a later process, until Release unlocks
// it. Each attempt appends a random token, so the lock proves that this attempt
// created the checkout. Only a lock with exactly the attempt's own reason is
// ever unlocked, and nothing is cleaned up on the strength of a path alone.
const lockReasonPrefix = "dumb-factory: verified branch worktree; unlock only after inspecting it"

// ownerMarker is the file in the private git directory of the worktree
// (<common dir>/worktrees/<id>) that holds the attempt's token. Unlike the
// lock, it survives unlocking, so the identity of the registration is still
// provable while a release is half done. Git deletes the directory, and with it
// the marker, when the worktree is removed or pruned, so a replacement
// registration at the same path never carries it.
const ownerMarker = "dumb-factory-owner"

// newToken returns the random token of one prepare attempt.
func newToken() (string, error) {
	var token [8]byte
	if _, err := rand.Read(token[:]); err != nil {
		return "", fmt.Errorf("create an attempt token: %w", err)
	}
	return hex.EncodeToString(token[:]), nil
}

// RetainedError reports a verified branch worktree that was kept instead of
// removed. It names where the work is and what to do, never includes command
// output, and matches ErrWorktreeRetained.
type RetainedError struct {
	// Path is the checkout that was kept.
	Path string
	// Branch is the branch the checkout was prepared for.
	Branch string
	// HeadSHA is the commit checked out at the time, empty when unknown.
	HeadSHA string
	// PreservedRef is the local ref that holds commits not on origin, if any.
	PreservedRef string
	// Reason says why the checkout was kept.
	Reason string
	// Cause is the failure that made the state uncertain, if any.
	Cause error
	// Unproven reports that what is at Path is not provably the checkout this
	// attempt created. It was left untouched and no step here applies to it.
	Unproven bool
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

// Is matches ErrWorktreeRetained.
func (e *RetainedError) Is(target error) bool { return target == ErrWorktreeRetained }

// PreservedError reports that Close removed a clean checkout whose commits
// origin does not have, after saving them under a local ref. Nothing is lost,
// but the commits are unpublished and need a person or a later step.
type PreservedError struct {
	// Path is the checkout that was removed.
	Path string
	// Branch is the branch the checkout was prepared for.
	Branch string
	// Ref is the local ref that holds the commits.
	Ref string
}

func (e *PreservedError) Error() string {
	return fmt.Sprintf("worktree %q of branch %s was removed; its unpublished commits are preserved at %s", e.Path, e.Branch, e.Ref)
}

// Is matches ErrCommitsPreserved.
func (e *PreservedError) Is(target error) bool { return target == ErrCommitsPreserved }

// Unwrap returns the failure behind an uncertain state.
func (e *RetainedError) Unwrap() error { return e.Cause }

// BranchWorktree is a worktree attached to a branch whose local head was
// verified against the fetched origin head. Its owner uses Path, then calls
// Release on every exit path. It is safe for concurrent use with other
// worktrees of the same manager.
type BranchWorktree struct {
	m      *WorktreeManager
	path   string
	branch string
	head   string
	// token identifies this attempt; lockReason is the reason of the lock it
	// set when it created the worktree.
	token      string
	lockReason string
	// gitDir is the private git directory git keeps for this worktree, bound
	// when the owner marker was written; it is what the checkout at path must
	// resolve to. unlocked records that this attempt lifted its own lock and has
	// not put it back, the only state in which the marker alone is a proof.
	gitDir   string
	unlocked bool

	// The fields below are guarded by m.mu.
	preservedRef string
	retained     *RetainedError
	released     bool
}

// Path returns the checkout directory.
func (b *BranchWorktree) Path() string { return b.path }

// Branch returns the short name of the attached branch.
func (b *BranchWorktree) Branch() string { return b.branch }

// HeadSHA returns the commit verified as checked out when it was created.
func (b *BranchWorktree) HeadSHA() string { return b.head }

// PrepareVerifiedBranch fetches origin main and origin/<branch>, requires the
// fetched branch head to be exactly expectedHead, and checks the branch out in
// a new worktree named name. It is the lifecycle for work on an existing pull
// request branch.
//
// The local branch is created or fast-forwarded to expectedHead only when it
// is missing, equal or an ancestor of it, and never by writing a ref under a
// checkout that might hold it: the worktree is added first, attached to the
// branch at its current tip (git itself refuses a branch in use), and then
// `git merge --ff-only` moves the branch inside it. A local branch that is
// ahead or diverged fails with ErrBranchDiverged, a symbolic one with
// ErrBranchSymbolic, one checked out or being rebased or bisected elsewhere
// with ErrBranchBusy, a different origin head with ErrStaleHead and an
// occupied path with ErrWorktreePathOccupied, ErrWorktreeLeased or a
// *RetainedError. None of these changes a branch or removes anything. Unlike
// PrepareBranch it never replaces an existing path.
//
// The worktree is created locked with a reason unique to this attempt (see
// lockReasonPrefix), so git neither moves, removes nor prunes it behind the
// manager's back, also after a restart.
//
// Before the fast-forward and again after it, it verifies that git registers
// the checkout with this attempt's lock, that HEAD is directly attached to the
// branch at the expected commit and that the tree is clean, so a hook that
// switches the checkout to another branch never has that branch advanced. A
// failed or canceled add and a failed verification are settled with the same
// non-forcing release as Release, bounded by hostcmd.CleanupTimeout and
// independent of ctx. A checkout is cleaned up only when git registers it with
// this attempt's own lock; whatever else appeared at the path is protected,
// never touched and reported in the returned error as retained. A checkout
// that was created is removed when it is provably clean and otherwise retained
// and named in the returned error.
//
// An add or merge that fails for any reason (canceled, timed out, left a
// process holding its output, or a plain non-zero exit, which hides all of
// those) is the exception: git is gone, but a hook it started may still be
// running in the checkout. A checkout that survives such a failure is retained
// untouched, also by Close, and named in the error; it is removed by hand once
// nothing runs in it, after saving what it holds (see RetainedError). Nothing
// here waits for or stops such a hook.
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
		// Verify what git really created before the merge moves a ref: a hook
		// may have switched the checkout to another branch meanwhile.
		if err := b.verifyLocked(ctx, tip); err != nil {
			return nil, errors.Join(err, b.settleLocked())
		}
		if _, err := m.gitIn(ctx, path, "merge", "--ff-only", "--quiet", remoteSHA); err != nil {
			ffErr := fmt.Errorf("fast-forward %s to %s: %w", branch, remoteSHA, err)
			// Whatever made the merge fail, a hook it started may still run.
			return nil, errors.Join(ffErr, b.retainStoppedLocked())
		}
	}
	if err := b.verifyLocked(ctx, remoteSHA); err != nil {
		return nil, errors.Join(err, b.settleLocked())
	}
	m.leaseMapLocked()[path] = b
	return b, nil
}

// verifiedBranchTipLocked returns the commit of the local branch, or "" when
// it does not exist, after checking that it can only move forward to
// remoteSHA. It writes nothing. The caller must hold m.mu.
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
			// Exit status 1 proves non-ancestry. Keep its diagnostic with
			// the refusal without adding a separate operational cause.
			return "", fmt.Errorf("%w: %s: %s", ErrBranchDiverged, branch, err.Error())
		}
		return "", err
	}
	return tip, nil
}

// Release gives the worktree back on any exit path: success, error or
// cancellation of the work context. It uses its own context bounded by
// hostcmd.CleanupTimeout and never force-removes anything.
//
// Precondition: every writer in the checkout (the coder, its hooks, any other
// process) has been stopped before Release or Close is called. Release reads
// the status and the HEAD reflog once and then removes the checkout; a commit
// or file written after that read is outside the worker's exclusive ownership
// and can be lost. This package starts and stops no processes; the caller
// guarantees it.
//
// Release acts only on a registration it can prove is this attempt's: it
// carries the attempt's lock or the owner marker in its private git directory,
// which survives unlocking. A replacement registered at the same path or branch
// is retained untouched, as an Unproven *RetainedError.
//
// A checkout is removed only when it is registered with Git, attached to its
// branch, clean (nothing staged, modified, untracked or ignored, and no file
// hidden from status by assume-unchanged or skip-worktree), not in the middle
// of a merge, rebase or similar operation, and removable by
// `git worktree remove` without force. Commits that origin does not have are
// first preserved by a local ref under refs/dumb-factory/preserved/, whose name
// is returned. The lock set at creation is lifted just before the removal and
// restored if it fails; a lock with another reason is never lifted. Any other
// state, including one that could not be read, keeps the checkout and returns
// a *RetainedError with its path. Release can be called again after
// the work was dealt with and removes the checkout then. After a successful
// release the call returns nil without any further effect.
func (b *BranchWorktree) Release() (preservedRef string, err error) {
	b.m.mu.Lock()
	defer b.m.mu.Unlock()
	// The budget starts once the lock is held: another slot's fetch may have
	// held it for longer than the budget.
	ctx, cancel := newCleanupContext()
	defer cancel()
	return b.releaseLocked(ctx)
}

// Retain keeps the checkout exactly as it is, untouched, because a process the
// owner started may still write in it: a harness that was canceled, timed out
// or left its output pipes held by a child. It runs no git command and reads
// nothing from the checkout, so it cannot race with that writer. Close reports
// the checkout and never removes it. Release stays callable and, like Close
// and Release elsewhere, is for the owner to use only once nothing writes in the
// checkout and its work was saved or dealt with (see RetainedError). A repeated
// call returns the existing retention; a released checkout returns nil.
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

// settleLocked releases a worktree this attempt created whose verification
// failed, using a cleanup context independent of the work context. It returns a
// retention error, or a *PreservedError when it removed the checkout after
// saving commits that appeared in it (a hook may commit), so the caller's error
// never hides them. The caller must hold m.mu.
func (b *BranchWorktree) settleLocked() error {
	ctx, cancel := newCleanupContext()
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

// settleFailedAddLocked settles an add that reported a failure or was
// canceled. The add may still have completed, or something else may have taken
// the path meanwhile, so only a checkout that git registers with this attempt's
// own lock is released. Anything else at the path, or any doubt, protects the
// path: it is recorded as retained, never touched, not even by Close. It
// returns nil only when nothing exists at the path and git registers nothing
// there. The caller must hold m.mu.
func (b *BranchWorktree) settleFailedAddLocked() error {
	ctx, cancel := newCleanupContext()
	defer cancel()

	list, err := b.m.git(ctx, "worktree", "list", "--porcelain")
	if err != nil {
		return b.protectUnprovenLocked("the registered worktrees cannot be read", err)
	}
	entry := findWorktreeEntry(parseWorktreeList(list), b.path)
	if entry != nil && entry.locked && entry.lockReason == b.lockReason {
		// The add did complete: the lock is this attempt's own. The checkout
		// is kept either way, since a hook may still run in it.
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

// retainStoppedLocked keeps a checkout whose creating command failed: a hook it
// started may still be writing there, so it is not released.
func (b *BranchWorktree) retainStoppedLocked() error {
	_, err := b.retainLocked("", "the git command failed or was stopped; a hook it started may still be running in the checkout", nil)
	return err
}

// protectUnprovenLocked records the path as retained without touching it: it is
// not provably this attempt's checkout, so nothing here may remove it.
func (b *BranchWorktree) protectUnprovenLocked(reason string, cause error) error {
	_, err := b.retainUnprovenLocked(reason, cause)
	return err
}

func (b *BranchWorktree) retainUnprovenLocked(reason string, cause error) (string, error) {
	ref, err := b.retainLocked("", reason, cause)
	b.retained.Unproven = true
	return ref, err
}

// errNotOwner reports that the owner marker does not prove this attempt.
var errNotOwner = errors.New("not this attempt's registration")

// lockedFile returns the reason stored in the `locked` file of a private git
// directory, "" when there is none.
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

// sameFile reports whether a and b name the same file system entry.
func sameFile(a, b string) bool {
	ia, errA := os.Stat(a)
	ib, errB := os.Stat(b)
	return errA == nil && errB == nil && os.SameFile(ia, ib)
}

// writeMarkerLocked records the attempt's token in the private git directory
// of the worktree it created. The lock is verified in that very directory
// (its `locked` file) and in the directory the checkout at the path resolves
// to, the marker is created exclusively, and the lock is verified again
// afterwards; a marker that cannot be shown to sit next to this attempt's lock
// is removed again. Only then is the directory remembered. The caller must hold
// m.mu.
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
		_ = os.Remove(marker) // created just now by this attempt
		return fail("the lock changed while the marker was written (%v, %v)", werr, err)
	}
	b.gitDir = dir
	return nil
}

// sameCheckoutLocked verifies that the directory at b.path still resolves to
// the private git directory this attempt registered: a directory that was
// moved away and replaced, for example by a clone at the old path, does not.
// The caller must hold m.mu.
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

// ownsLocked reports whether entry, the registration at b.path, is this
// attempt's. Its own lock is the proof. The owner marker alone counts only
// while this attempt knows it lifted that lock and has not put it back (a
// release that is half done); it must sit in the very directory the marker was
// written to, so a replacement registered at the same path and branch never
// qualifies. The caller must hold m.mu.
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

// retainLocked records that the checkout is kept and returns the error that
// names it. The caller must hold m.mu.
func (b *BranchWorktree) retainLocked(head, reason string, cause error) (string, error) {
	b.retained = &RetainedError{
		Path: b.path, Branch: b.branch, HeadSHA: head,
		PreservedRef: b.preservedRef, Reason: reason, Cause: cause,
	}
	b.m.leaseMapLocked()[b.path] = b
	return b.preservedRef, b.retained
}

// verifyLocked checks the new checkout: git registers it with this attempt's
// lock and the branch, HEAD is directly attached to the branch at want and
// nothing is modified. The caller must hold m.mu.
func (b *BranchWorktree) verifyLocked(ctx context.Context, want string) error {
	m := b.m
	// A canceled context is cancellation, not a mismatch.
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

// uncleanReason returns why the checkout at path holds or may hold work, or ""
// when it provably holds none: staged, modified, untracked and ignored files
// all count, and so does any tracked file that status is told to skip
// (assume-unchanged, skip-worktree), since an edit there is invisible.
func (m *WorktreeManager) uncleanReason(ctx context.Context, path string) (string, error) {
	return uncleanReason(ctx, m.gitIn, path)
}

// UncommittedWork returns why the checkout at path holds or may hold work that
// no commit has, or "" when it provably holds none. It is the check Release
// and the creation of a verified checkout apply, on the Checker's runner:
// staged, modified, untracked and ignored files count whatever the git
// configuration says about untracked files, and so does any tracked file that
// status is told to skip (assume-unchanged, skip-worktree) or that is
// unmerged. A failed read is an error, never a clean answer.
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
		// "H" is a plain cached file; lower-case tags mean assume-unchanged,
		// "S" skip-worktree, and others unmerged, removed or modified states.
		if entry != "" && entry[0] != 'H' {
			return "tracked files that status does not report (assume-unchanged, skip-worktree or unmerged)", nil
		}
	}
	return "", nil
}

// doneLocked records a finished release. The caller must hold m.mu.
func (b *BranchWorktree) doneLocked() (string, error) {
	b.released = true
	b.retained = nil
	delete(b.m.leaseMapLocked(), b.path)
	return b.preservedRef, nil
}

// markerOKLocked verifies that the owner marker of the registration at b.path
// holds this attempt's token and sits in the directory it was written to. It
// returns an error wrapping errNotOwner when it does not. The caller must hold
// m.mu.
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

// releaseLocked implements Release. The caller must hold m.mu.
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
	// Nothing below acts on a registration that is not provably this attempt's,
	// whether it is locked or not: a replacement at the same path and branch
	// must survive.
	if entry != nil {
		owned, err := b.ownsLocked(ctx, entry)
		if err != nil {
			return b.retainUnprovenLocked("the owner of the registered worktree cannot be established", err)
		}
		if !owned {
			return b.retainUnprovenLocked("the worktree registered at this path is not provably this attempt's", nil)
		}
	}
	// A lock that this attempt did not set is somebody else's: never lifted.
	foreignLock := entry != nil && entry.locked && entry.lockReason != b.lockReason
	// unlock lifts our lock, but only after the owner marker was verified: with
	// the lock gone, the marker is the only proof left. When git fails or is
	// canceled after it did lift the lock, the registration is reconciled.
	// It returns stop when the release ends here, with ref and err to return.
	unlock := func(head string) (stop bool, ref string, err error) {
		if entry == nil || !entry.locked {
			return false, "", nil
		}
		// The checks since the first read can be slow: read the registration
		// again right before the unlock and refuse a changed owner or lock.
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
		b.unlocked = true // from here on, the marker alone vouches for the registration
		if _, err := m.git(ctx, "worktree", "unlock", b.path); err != nil {
			ref, rerr := b.settleFailureLocked(head, "git did not report the unlock", err)
			return true, ref, rerr
		}
		return false, "", nil
	}

	if _, err := os.Lstat(b.path); errors.Is(err, os.ErrNotExist) {
		// The directory is gone. Git still registers its HEAD, which may be a
		// detached commit nothing else reaches, and pruning drops that. Save
		// the registered commit, the commits only its HEAD reflog reaches and
		// the branch tip first; any doubt keeps the metadata, which stays
		// locked until then.
		if err := b.preserveMissingLocked(ctx, entry); err != nil {
			return retain("", "the directory is gone and its commits could not be preserved", err)
		}
		if entry == nil {
			// Git registers nothing for the path any more: nothing to unlock or prune.
			return done()
		}
		if foreignLock {
			return retain("", "the vanished worktree is locked by something else; not unlocking it", nil)
		}
		if stop, ref, err := unlock(""); stop {
			return ref, err
		}
		// A targeted removal of this one registration, never a global prune:
		// that would also drop unrelated vanished worktrees and the commits
		// only they register.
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
	// Nothing is read or removed in a directory that is not the checkout this
	// attempt created, for example a clone that took the place of a moved one.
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
	// Commits made while detached stay reachable from the HEAD reflog alone
	// once HEAD is back on the branch; removing the worktree would drop them.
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
	// No --force: git re-checks cleanliness itself and refuses submodules, and
	// there is no directory removal fallback.
	if stop, ref, err := unlock(head); stop {
		return ref, err
	}
	// The registration is checked again right before the removal, now that the
	// lock no longer vouches for it: only the marker does. (A replacement that
	// appears during the removal command itself is outside what a caller that
	// owns the checkout exclusively can see.)
	if err := b.stillOursLocked(ctx, true); err != nil {
		return b.settleFailureLocked(head, "the registration changed after the unlock; not removing it", err)
	}
	if _, err := m.git(ctx, "worktree", "remove", b.path); err != nil {
		return b.settleFailureLocked(head, "git refused to remove the worktree", err)
	}
	return done()
}

// stillOursLocked reads the registration of b.path again and requires it to be
// this attempt's and, when the directory exists, to resolve to the directory
// registered. The caller must hold m.mu.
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

// reconcileState is what is left of a checkout after a failed release step.
type reconcileState int

const (
	// reconOwned: this attempt's registration remains, with a lock (restored
	// when it was lifted) or somebody else's lock that was left alone.
	reconOwned reconcileState = iota
	// reconGone: neither a registration nor the directory remains.
	reconGone
	// reconUnproven: what is at the path is not provably this attempt's, or
	// could not be read: it is left untouched.
	reconUnproven
)

// settleFailureLocked handles an unlock, removal or prune that failed or was
// canceled: it reconciles what Git still registers, with a fresh bounded
// context, and then finishes the release when nothing remains, retains the
// checkout, or retains it as unproven when it cannot be shown to be this
// attempt's. The caller must hold m.mu.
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

// reconcileLocked reads what git still registers for the checkout and puts
// this attempt's lock back when its registration is unlocked. It runs with a
// fresh bounded context, since the one of the failed command may be canceled,
// and never replaces or adds a lock on anything it cannot prove to be this
// attempt's, locked or not: a failed read, a missing marker or a replacement
// all give reconUnproven. The caller must hold m.mu.
func (b *BranchWorktree) reconcileLocked() (reconcileState, error) {
	ctx, cancel := newCleanupContext()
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

// preserveLocked creates a local ref for head unless origin is known to have
// it. When the comparison with origin fails the ref is created too, since
// keeping it costs nothing. The caller must hold m.mu.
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

// saveRefLocked keeps commit reachable under a preserved ref and remembers it
// as the one Release reports. The caller must hold m.mu.
func (b *BranchWorktree) saveRefLocked(ctx context.Context, commit string) error {
	ref := preservedRefPrefix + sanitizeSegment(b.branch) + "-" + commit
	if _, err := b.m.git(ctx, "update-ref", ref, commit); err != nil {
		return err
	}
	b.preservedRef = ref
	return nil
}

// reflogCommits returns every commit the HEAD reflog of the worktree with the
// private git directory gitDir names, newest entry first, the new and then the
// old id of each. Both matter: an entry removed with `git reflog delete`
// (without --rewrite) leaves its commit only as the old id of the next entry.
// It reads logs/HEAD of the files backend; another backend, a disabled or
// missing reflog and any line it does not understand are errors, so the caller
// keeps the checkout instead of guessing.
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

// isHexID reports whether s is a full object id of 40 or 64 hex digits.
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

// preserveReflogLocked saves the commits that origin lacks and that only the
// HEAD reflog of the worktree (the private git directory gitDir) still
// reaches: work made on a detached HEAD or before an amend or rebase, with HEAD
// back on the branch since. Commits reachable from head, from origin or from an
// already saved commit are skipped. Every doubt is an error that keeps the
// checkout: an unreadable or empty reflog, an id whose object is gone and a
// failed comparison. The caller must hold m.mu.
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

// preserveMissingLocked saves, for a checkout whose directory is gone, the
// commit Git registers for it (entry, nil when it is not registered any more;
// a detached HEAD is reachable from nothing else), the commits only its HEAD
// reflog reaches and the tip of its branch. A failed read is an error: absence
// of the branch is accepted only when git says so with exit status 1. The
// caller must hold m.mu.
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

// errNoPrivateGitDir reports that git keeps no private directory for a path.
var errNoPrivateGitDir = errors.New("no private git directory")

// linkedGitDir is a linked worktree and the private git directory git keeps
// for it.
type linkedGitDir struct{ worktree, dir string }

// commonGitDirLocked returns the absolute common git directory. The caller must
// hold m.mu.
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

// readLinkedGitDirs lists the private git directories under
// <common>/worktrees from git's own metadata, without touching the worktrees:
// a directory that is gone or stale is listed all the same. The gitdir file of
// each names the worktree's .git file, relative to the directory that contains
// the gitdir file when it is not absolute.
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

// privateGitDirLocked finds the private git directory git keeps for the
// linked worktree at path, also when the directory of the worktree is gone. The
// caller must hold m.mu.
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

// unpublishedLocked reports whether head is not reachable from the
// remote-tracking ref of branch fetched at prepare time. The caller must hold
// m.mu.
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

// isAncestorLocked reports whether ancestor is reachable from descendant. Only
// git's plain "no" (exit status 1) is an answer; any other failure is an error.
// The caller must hold m.mu.
func (m *WorktreeManager) isAncestorLocked(ctx context.Context, ancestor, descendant string) (bool, error) {
	if _, err := m.git(ctx, "merge-base", "--is-ancestor", ancestor, descendant); err != nil {
		if ctx.Err() == nil && exitStatusOne(err) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// branchHolderLocked returns the path of a worktree that has branch checked
// out, or that is in the middle of a rebase or bisect started on it (its HEAD
// is detached meanwhile, so the listing does not show the branch), or "". Git
// itself refuses the second kind only after the branch was moved, so it must
// be found before any change. The state is read from git's own metadata, the
// private git directory of every registered worktree (the common directory for
// the main one), never from the worktree directories: a stale or missing path
// of an unrelated worktree cannot fail the check, and a worktree whose HEAD is
// attached is covered too, since a bisect keeps its marker after HEAD moved. A
// worktree whose metadata cannot be found is skipped, but an unreadable marker
// fails the check closed. The caller must hold m.mu.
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
			gitDir = common // the main worktree is listed first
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
		// head-name and BISECT_START hold one ref or branch name. A rebase
		// with --update-refs also reserves every other branch it will move,
		// listed in rebase-merge/update-refs (the ref, then two ids).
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

// operationMarkers are the files and directories of a worktree's private git
// directory that exist while an operation is unfinished.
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

// operationInProgress names an unfinished merge, rebase, cherry-pick, revert
// or bisect in the worktree at path, or returns "".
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

// gitIn runs a bounded, cancellable git command inside dir and returns
// trimmed stdout.
func (m *WorktreeManager) gitIn(ctx context.Context, dir string, args ...string) (string, error) {
	out, err := hostcmd.Git(ctx, dir, args...)
	if err != nil {
		return "", fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
	}
	return out, nil
}

// protectedLocked returns why the worktree at path must not be replaced or
// force-removed by the unverified lifecycle: it belongs to an active verified
// branch worktree or was retained for manual recovery. The caller must hold
// m.mu.
func (m *WorktreeManager) protectedLocked(path string) error {
	// Compare by file identity, not by spelling: on a case-insensitive file
	// system or through a link another name reaches the same checkout.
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

// leaseMapLocked returns the lease registry, creating it on first use. The
// caller must hold m.mu.
func (m *WorktreeManager) leaseMapLocked() map[string]*BranchWorktree {
	if m.leases == nil {
		m.leases = map[string]*BranchWorktree{}
	}
	return m.leases
}

// sortedLeasesLocked returns the registered leases in path order. The caller
// must hold m.mu.
func (m *WorktreeManager) sortedLeasesLocked() []*BranchWorktree {
	out := make([]*BranchWorktree, 0, len(m.leases))
	for _, b := range m.leases {
		out = append(out, b)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].path < out[j].path })
	return out
}

// removeTreeExcept removes everything under dir except the paths in keep and
// the directories leading to them.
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

// worktreeEntry is one block of `git worktree list --porcelain`.
type worktreeEntry struct {
	path     string
	head     string // commit Git registers for the worktree
	branch   string // full ref, empty when detached
	detached bool
	// locked and lockReason come from the `locked [<reason>]` line.
	locked     bool
	lockReason string
}

// parseWorktreeList parses `git worktree list --porcelain`.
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

// findWorktreeEntry returns the entry registered for path, or nil.
func findWorktreeEntry(entries []worktreeEntry, path string) *worktreeEntry {
	for i := range entries {
		if samePath(entries[i].path, path) {
			return &entries[i]
		}
	}
	return nil
}

// branchHolder returns the path of the worktree that has the full ref
// checked out.
func branchHolder(entries []worktreeEntry, ref string) (string, bool) {
	for _, e := range entries {
		if e.branch == ref {
			return e.path, true
		}
	}
	return "", false
}

// samePath reports whether two paths name the same file system entry.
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
	// A path that no longer exists can only be compared by name, with the
	// links of its parent resolved.
	return resolveParent(a) == resolveParent(b)
}

// resolveParent returns p with the symbolic links of its directory resolved.
func resolveParent(p string) string {
	dir, base := filepath.Split(p)
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		dir = resolved
	}
	return filepath.Join(dir, base)
}
