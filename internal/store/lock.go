package store

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"sync"
)

const LockFileName = "factory.lock"

var ErrRepoLocked = errors.New("repository is owned by another dumb-factory process")

var ErrRepoNotOwned = errors.New("repository ownership lock is not held")

type RepoLock struct {
	path string
	repo string

	mu sync.RWMutex
	f  *os.File

	recMu   sync.Mutex
	records *ReviewRecords

	resumeMu sync.Mutex
	resume   *ResumeMailbox

	controlMu sync.Mutex
	control   *ControlMailbox
}

func LockPath(stateRoot, owner, repo string) (string, error) {
	dir, err := RepoDir(stateRoot, owner, repo)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, LockFileName), nil
}

func AcquireRepoLock(stateRoot, owner, repo string) (*RepoLock, error) {
	path, err := LockPath(stateRoot, owner, repo)
	if err != nil {
		return nil, err
	}
	dir := filepath.Dir(path)
	if err := ensurePrivateDirs(stateRoot, dir, dir); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, FilePerm)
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

func (l *RepoLock) Repository() string {
	if l == nil {
		return ""
	}
	return l.repo
}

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

func (l *RepoLock) checkPath() error {
	info, err := l.f.Stat()
	if err != nil {
		return err
	}
	pathInfo, err := privateResumeEntry(l.path)
	if err != nil || !os.SameFile(info, pathInfo) {
		return errUnsafeResumePath
	}
	return nil
}

func (l *RepoLock) recordPID() {
	if err := l.f.Truncate(0); err != nil {
		return
	}
	_, _ = l.f.WriteAt([]byte(strconv.Itoa(os.Getpid())+"\n"), 0)
	_ = l.f.Sync()
}

func (l *RepoLock) Path() string {
	if l == nil {
		return ""
	}
	return l.path
}

func (l *RepoLock) Release() error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f == nil {
		return nil
	}
	if l.control != nil {
		l.control.releaseLock()
		l.control = nil
	}
	f := l.f
	l.f = nil
	unlockErr := unlockFile(f)
	closeErr := f.Close()
	if unlockErr != nil {
		return fmt.Errorf("unlock %s: %w", l.path, unlockErr)
	}
	if closeErr != nil {
		return fmt.Errorf("close lock file %s: %w", l.path, closeErr)
	}
	return nil
}
