package store

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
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

// RepoLock is the exclusive local ownership of one repository identity. It
// covers every process that shares the same user state root, across clones,
// continuous mode and --once. There is no distributed coordination.
//
// The OS releases the lock automatically when the process dies. The handle is
// opened close-on-exec (non-inheritable on Windows), so child processes never
// keep a dead factory's ownership alive.
type RepoLock struct {
	path string

	mu sync.Mutex
	f  *os.File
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
	l := &RepoLock{path: path, f: f}
	l.recordPID()
	return l, nil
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
