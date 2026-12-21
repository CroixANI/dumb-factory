package store

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
)

// LockFileName is the repository ownership lock inside the repository state
// directory. The file is left in place after release; only the OS lock on an
// open handle grants ownership.
const LockFileName = "factory.lock"

// ErrRepoLocked reports that another process holds the repository ownership
// lock. Other acquisition failures (permissions, unsupported platforms) are
// returned as distinct errors and never wrap ErrRepoLocked.
var ErrRepoLocked = errors.New("repository is owned by another dumb-factory process")

// ErrRepoNotOwned reports an operation on a lock that has been released, or
// on state derived from one (see RepoLock.ReviewRecords). Ownership cannot be
// regained through such a handle: acquire a new lock instead.
var ErrRepoNotOwned = errors.New("repository ownership lock is not held")

// RepoLock is the exclusive local ownership of one repository identity. It
// covers every process that shares the same user state root, across clones,
// continuous mode and --once. There is no distributed coordination.
//
// The OS releases the lock automatically when the process dies. The handle is
// opened close-on-exec (non-inheritable on Windows), so child processes never
// keep a dead factory's ownership alive.
type RepoLock struct {
	path string
	// repo is the normalized owner/repo the lock was acquired for.
	repo string

	// mu guards f. Operations that act under the ownership (hold) share it;
	// Release takes it exclusively, so it waits for them and no operation
	// starts or continues after Release returned.
	mu sync.RWMutex
	f  *os.File

	// recMu guards records, the review record store bound to this lock.
	recMu   sync.Mutex
	records *ReviewRecords

	resumeMu sync.Mutex
	resume   *ResumeMailbox
}

// LockPath returns <stateRoot>/dumb-factory/<owner>/<repo>/factory.lock for
// the normalized, case-insensitive repository identity.
func LockPath(stateRoot, owner, repo string) (string, error) {
	dir, err := RepoDir(stateRoot, owner, repo)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, LockFileName), nil
}

// AcquireRepoLock takes the nonblocking exclusive ownership lock for
// owner/repo under stateRoot, creating the private repository state directory
// if needed. It returns an error wrapping ErrRepoLocked when another process
// owns the repository. The caller must hold the returned lock until shutdown
// finishes and then call Release.
func AcquireRepoLock(stateRoot, owner, repo string) (*RepoLock, error) {
	path, err := LockPath(stateRoot, owner, repo)
	if err != nil {
		return nil, err
	}
	dir := filepath.Dir(path)
	if err := ensurePrivateDirs(stateRoot, dir, dir); err != nil {
		return nil, err
	}
	// os.OpenFile always opens close-on-exec / non-inheritable handles.
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, FilePerm) //nolint:gosec // path is built from validated components
	if err != nil {
		return nil, fmt.Errorf("open lock file %s: %w", path, err)
	}
	if err := lockFile(f); err != nil {
		_ = f.Close()
		if errors.Is(err, ErrRepoLocked) {
			return nil, fmt.Errorf("%w (lock %s)", ErrRepoLocked, path)
		}
		return nil, fmt.Errorf("lock %s: %w", path, err)
	}
	l := &RepoLock{path: path, repo: normalizedRepository(owner, repo), f: f}
	l.recordPID()
	return l, nil
}

// normalizedRepository returns the lowercase owner/repo of an identity that
// RepoDir has already validated.
func normalizedRepository(owner, repo string) string {
	return strings.ToLower(strings.TrimSpace(owner)) + "/" + strings.ToLower(strings.TrimSpace(repo))
}

// Repository returns the normalized owner/repo this lock owns, or an empty
// string for a nil lock.
func (l *RepoLock) Repository() string {
	if l == nil {
		return ""
	}
	return l.repo
}

// hold marks the start of an operation that must not outlive the ownership.
// The returned function ends it. It fails with ErrRepoNotOwned once Release
// has run. Operations must not call hold again while holding: a pending
// Release would block the nested call and deadlock.
func (l *RepoLock) hold() (func(), error) {
	if l == nil {
		return nil, ErrRepoNotOwned
	}
	l.mu.RLock()
	if l.f == nil {
		l.mu.RUnlock()
		return nil, ErrRepoNotOwned
	}
	return l.mu.RUnlock, nil
}

// recordPID writes the owner PID into the lock file for diagnostics only. A
// PID never grants or denies ownership, so write failures are ignored.
func (l *RepoLock) recordPID() {
	if err := l.f.Truncate(0); err != nil {
		return
	}
	_, _ = l.f.WriteAt([]byte(strconv.Itoa(os.Getpid())+"\n"), 0)
	_ = l.f.Sync()
}

// Path returns the lock file path.
func (l *RepoLock) Path() string {
	if l == nil {
		return ""
	}
	return l.path
}

// Release gives up ownership. It is safe to call on a nil lock and more than
// once. The lock file itself stays in place.
func (l *RepoLock) Release() error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f == nil {
		return nil
	}
	f := l.f
	l.f = nil
	unlockErr := unlockFile(f)
	// Closing the handle releases the OS lock even if the explicit unlock
	// failed.
	closeErr := f.Close()
	if unlockErr != nil {
		return fmt.Errorf("unlock %s: %w", l.path, unlockErr)
	}
	if closeErr != nil {
		return fmt.Errorf("close lock file %s: %w", l.path, closeErr)
	}
	return nil
}
