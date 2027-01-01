package git

import (
	"context"
	"errors"
	"fmt"
	"os"
)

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

func (b *BranchWorktree) releaseLocked(ctx context.Context) (string, error) {
	m := b.m
	if b.released {
		return b.preservedRef, nil
	}
	if b.held != "" {
		return b.retainLocked("", b.held, nil)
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

func (b *BranchWorktree) retainLocked(head, reason string, cause error) (string, error) {
	b.retained = &RetainedError{
		Path: b.path, Branch: b.branch, HeadSHA: head,
		PreservedRef: b.preservedRef, Reason: reason, Cause: cause,
	}
	b.m.leaseMapLocked()[b.path] = b
	return b.preservedRef, b.retained
}

func (b *BranchWorktree) doneLocked() (string, error) {
	b.released = true
	b.retained = nil
	b.m.forgetReplacedMergesLocked(b.path)
	delete(b.m.leaseMapLocked(), b.path)
	return b.preservedRef, nil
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
