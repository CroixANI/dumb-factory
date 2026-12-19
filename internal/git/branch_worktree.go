package git

import (
	"context"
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
	fmt.Fprintf(&sb, "; inspect the checkout, commit or discard the work, then remove it with `git worktree remove %q`", e.Path)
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
// The local branch moves only to expectedHead and only when it is missing,
// equal or an ancestor of it (a compare-and-swap fast-forward). A local branch
// that is ahead or diverged fails with ErrBranchDiverged, one checked out
// elsewhere with ErrBranchBusy, a different origin head with ErrStaleHead and
// an occupied path with ErrWorktreePathOccupied, ErrWorktreeLeased or a
// *RetainedError. None of these changes the branch or removes anything.
// Unlike PrepareBranch it never replaces an existing path.
//
// After adding the worktree it verifies that HEAD is attached to the branch at
// expectedHead and that the tree is clean. A failed or canceled add and a
// failed verification are settled with the same non-forcing release as
// Release, bounded by hostcmd.CleanupTimeout and independent of ctx, so an
// error never leaves a hidden half-created checkout: it is removed when it is
// provably clean and otherwise retained and named in the returned error.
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
	if _, err := m.git(ctx, "check-ref-format", "--branch", branch); err != nil {
		return nil, fmt.Errorf("check branch name %q: %w", branch, err)
	}
	path := m.NamedWorktreePath(name)

	m.mu.Lock()
	defer m.mu.Unlock()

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
	if err := m.advanceBranchLocked(ctx, branch, remoteSHA); err != nil {
		return nil, err
	}

	b := &BranchWorktree{m: m, path: path, branch: branch, head: remoteSHA}
	if _, err := m.git(ctx, "worktree", "add", path, branch); err != nil {
		addErr := fmt.Errorf("git worktree add %s: %w", filepath.Base(path), err)
		return nil, errors.Join(addErr, b.settleLocked())
	}
	if err := b.verifyLocked(ctx); err != nil {
		return nil, errors.Join(err, b.settleLocked())
	}
	m.leaseMapLocked()[path] = b
	return b, nil
}

// Release gives the worktree back on any exit path: success, error or
// cancellation of the work context. It uses its own context bounded by
// hostcmd.CleanupTimeout and never force-removes anything.
//
// A checkout is removed only when it is registered with Git, attached to its
// branch, clean (nothing staged, modified, untracked or ignored, and no file
// hidden from status by assume-unchanged or skip-worktree), not in the middle
// of a merge, rebase or similar operation, and removable by
// `git worktree remove` without force. Commits that origin does not have are first preserved by a
// local ref under refs/dumb-factory/preserved/, whose name is returned. Any
// other state, including one that could not be read, keeps the checkout and
// returns a *RetainedError with its path. Release can be called again after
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

// settleLocked releases a worktree whose creation failed or whose
// verification failed, using a cleanup context independent of the work
// context. It returns only a retention or cleanup error. The caller must hold
// m.mu.
func (b *BranchWorktree) settleLocked() error {
	ctx, cancel := newCleanupContext()
	defer cancel()
	_, err := b.releaseLocked(ctx)
	return err
}

// verifyLocked checks the new checkout: HEAD is attached to the branch at the
// verified commit and nothing is modified. The caller must hold m.mu.
func (b *BranchWorktree) verifyLocked(ctx context.Context) error {
	m := b.m
	// A canceled context is cancellation, not a mismatch.
	read := func(what string, err error) error {
		if ctx.Err() != nil {
			return fmt.Errorf("verify new checkout: %w", ctx.Err())
		}
		return fmt.Errorf("%w: %s: %w", ErrCheckoutMismatch, what, err)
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
	if head != b.head {
		return fmt.Errorf("%w: HEAD is %s, expected %s", ErrCheckoutMismatch, head, b.head)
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
	out, err := m.gitIn(ctx, path, "status", "--porcelain=v1", "--untracked-files=all", "--ignored=matching", "--ignore-submodules=none")
	if err != nil {
		return "", err
	}
	if out != "" {
		return "uncommitted work (staged, modified, untracked or ignored files)", nil
	}
	tracked, err := m.gitIn(ctx, path, "ls-files", "-v", "-z")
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

// releaseLocked implements Release. The caller must hold m.mu.
func (b *BranchWorktree) releaseLocked(ctx context.Context) (string, error) {
	m := b.m
	if b.released {
		return b.preservedRef, nil
	}
	retain := func(head, reason string, cause error) (string, error) {
		b.retained = &RetainedError{
			Path: b.path, Branch: b.branch, HeadSHA: head,
			PreservedRef: b.preservedRef, Reason: reason, Cause: cause,
		}
		m.leaseMapLocked()[b.path] = b
		return b.preservedRef, b.retained
	}
	done := func() (string, error) {
		b.released = true
		b.retained = nil
		delete(m.leaseMapLocked(), b.path)
		return b.preservedRef, nil
	}

	if _, err := os.Lstat(b.path); errors.Is(err, os.ErrNotExist) {
		// The directory is gone. Git still registers its HEAD, which may be a
		// detached commit nothing else reaches, and pruning drops that. Save
		// the registered commit and the branch tip first; any doubt keeps the
		// metadata.
		if err := b.preserveMissingLocked(ctx); err != nil {
			return retain("", "the directory is gone and its commits could not be preserved", err)
		}
		if err := m.pruneLocked(ctx); err != nil {
			return retain("", "the directory is gone but git still lists it", err)
		}
		return done()
	} else if err != nil {
		return retain("", "the checkout path cannot be inspected", err)
	}

	list, err := m.git(ctx, "worktree", "list", "--porcelain")
	if err != nil {
		return retain("", "the registered worktrees cannot be read", err)
	}
	var entry *worktreeEntry
	entries := parseWorktreeList(list)
	for i := range entries {
		if samePath(entries[i].path, b.path) {
			entry = &entries[i]
			break
		}
	}
	if entry == nil {
		return retain("", "the path is not a worktree registered with this repository", nil)
	}
	head, err := m.gitIn(ctx, b.path, "rev-parse", "--verify", "--end-of-options", "HEAD^{commit}")
	if err != nil {
		return retain("", "HEAD cannot be read", err)
	}
	if err := b.preserveLocked(ctx, head); err != nil {
		return retain(head, "commits that origin does not have could not be preserved", err)
	}
	switch {
	case entry.detached || entry.branch == "":
		return retain(head, "HEAD is detached", nil)
	case entry.branch != BranchRef(b.branch):
		return retain(head, fmt.Sprintf("attached to %s instead of %s", entry.branch, BranchRef(b.branch)), nil)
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
	// No --force: git re-checks cleanliness itself and refuses submodules and
	// locked worktrees, and there is no directory removal fallback.
	if _, err := m.git(ctx, "worktree", "remove", b.path); err != nil {
		return retain(head, "git refused to remove the worktree", err)
	}
	return done()
}

// preserveLocked creates a local ref for head unless origin is known to have
// it. When the comparison with origin fails the ref is created too, since
// keeping it costs nothing. The caller must hold m.mu.
func (b *BranchWorktree) preserveLocked(ctx context.Context, head string) error {
	m := b.m
	unpublished, err := m.unpublishedLocked(ctx, b.branch, head)
	if err != nil {
		unpublished = true
	}
	if !unpublished {
		return nil
	}
	ref := preservedRefPrefix + sanitizeSegment(b.branch) + "-" + head
	if _, err := m.git(ctx, "update-ref", ref, head); err != nil {
		return err
	}
	b.preservedRef = ref
	return nil
}

// preserveMissingLocked saves, for a checkout whose directory is gone, the
// commit Git still registers for it (a detached HEAD is reachable from nothing
// else) and the tip of its branch. A failed read is an error: absence of a ref
// is accepted only when git says so with exit status 1. The caller must hold
// m.mu.
func (b *BranchWorktree) preserveMissingLocked(ctx context.Context) error {
	m := b.m
	list, err := m.git(ctx, "worktree", "list", "--porcelain")
	if err != nil {
		return fmt.Errorf("read registered worktrees: %w", err)
	}
	registered := ""
	for _, e := range parseWorktreeList(list) {
		if samePath(e.path, b.path) {
			if e.head == "" {
				return errors.New("the registered HEAD of the vanished worktree is unknown")
			}
			registered = e.head
			break
		}
	}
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
	if registered != "" {
		return b.preserveLocked(ctx, registered)
	}
	return nil
}

// preserveVanishedLocked runs preserveMissingLocked for every verified
// worktree whose directory is gone, so that no prune can drop the only
// reference to its commits. The caller must hold m.mu.
func (m *WorktreeManager) preserveVanishedLocked(ctx context.Context) error {
	var errs []error
	for _, b := range m.sortedLeasesLocked() {
		if _, err := os.Lstat(b.path); !errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err := b.preserveMissingLocked(ctx); err != nil {
			errs = append(errs, fmt.Errorf("worktree %q: %w", b.path, err))
		}
	}
	return errors.Join(errs...)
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
	if _, err := m.git(ctx, "merge-base", "--is-ancestor", head, remote); err != nil {
		if ctx.Err() == nil && exitStatusOne(err) {
			return true, nil
		}
		return false, err
	}
	return false, nil
}

// branchHolderLocked returns the path of a worktree that has branch checked
// out, or that is in the middle of a rebase or bisect started on it (its HEAD
// is detached meanwhile, so the listing does not show the branch), or "". Git
// itself refuses the second kind only after the branch was moved, so it must
// be found before any change. A worktree whose directory is gone is skipped.
// The caller must hold m.mu.
func (m *WorktreeManager) branchHolderLocked(ctx context.Context, entries []worktreeEntry, branch string) (string, error) {
	local := BranchRef(branch)
	if holder, ok := branchHolder(entries, local); ok {
		return holder, nil
	}
	for _, e := range entries {
		if _, err := os.Lstat(e.path); errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			return "", err
		}
		gitDir, err := m.gitIn(ctx, e.path, "rev-parse", "--absolute-git-dir")
		if err != nil {
			return "", err
		}
		for _, marker := range []string{"rebase-merge/head-name", "rebase-apply/head-name", "BISECT_START"} {
			data, err := os.ReadFile(filepath.Join(gitDir, filepath.FromSlash(marker)))
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return "", err
			}
			if got := strings.TrimSpace(string(data)); got == local || got == branch {
				return e.path, nil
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
		}
	}
	return out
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
