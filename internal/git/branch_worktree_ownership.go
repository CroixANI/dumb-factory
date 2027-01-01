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
)

const lockReasonPrefix = "dumb-factory: verified branch worktree; unlock only after inspecting it"

const ownerMarker = "dumb-factory-owner"

func newToken() (string, error) {
	var token [8]byte
	if _, err := rand.Read(token[:]); err != nil {
		return "", fmt.Errorf("create an attempt token: %w", err)
	}
	return hex.EncodeToString(token[:]), nil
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
	if held := m.held[path]; held != nil {
		return held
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
