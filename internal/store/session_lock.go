package store

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
)

const (
	SessionsDirName      = ".sessions"
	SessionRecordFileExt = ".json"
	sessionLockFileExt   = ".lock"
)

var (
	ErrSessionLocked      = errors.New("another command is recording this session; run it again")
	ErrSessionLockNotHeld = errors.New("session lock is not held")
)

type SessionLock struct {
	provider   string
	sessionID  string
	recordPath string
	write      func(string, []byte) error

	mu sync.Mutex
	f  *os.File
}

func SessionsDir(stateRoot string) (string, error) {
	if strings.TrimSpace(stateRoot) == "" {
		return "", errors.New("state directory is empty")
	}
	return filepath.Join(stateRoot, AppDirName, SessionsDirName), nil
}

func SessionRecordPath(stateRoot, provider, sessionID string) (string, error) {
	dir, name, err := sessionFileBase(stateRoot, provider, sessionID)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, name+SessionRecordFileExt), nil
}

func sessionFileBase(stateRoot, provider, sessionID string) (string, string, error) {
	if !ValidSessionProvider(provider) {
		return "", "", fmt.Errorf("invalid session provider %q", provider)
	}
	if !ValidSessionID(sessionID) {
		return "", "", fmt.Errorf("invalid session ID %q", sessionID)
	}
	dir, err := SessionsDir(stateRoot)
	if err != nil {
		return "", "", err
	}
	return dir, provider + "-" + sessionID, nil
}

func AcquireSessionLock(stateRoot, provider, sessionID string) (*SessionLock, error) {
	dir, name, err := sessionFileBase(stateRoot, provider, sessionID)
	if err != nil {
		return nil, err
	}
	if err := ensureSessionsDir(stateRoot, dir); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, name+sessionLockFileExt), os.O_RDWR|os.O_CREATE, FilePerm)
	if err != nil {
		return nil, fmt.Errorf("open session lock: %w", err)
	}
	if err := lockFile(f); err != nil {
		_ = f.Close()
		if errors.Is(err, ErrRepoLocked) {
			return nil, ErrSessionLocked
		}
		return nil, fmt.Errorf("lock session: %w", err)
	}
	return &SessionLock{
		provider:   provider,
		sessionID:  sessionID,
		recordPath: filepath.Join(dir, name+SessionRecordFileExt),
		write:      writeSharedFileAtomic,
		f:          f,
	}, nil
}

func ensureSessionsDir(stateRoot, dir string) error {
	if err := os.MkdirAll(dir, DirPerm); err != nil {
		return fmt.Errorf("create session directory: %w", err)
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return fmt.Errorf("inspect session directory: %w", err)
	}
	if !info.IsDir() {
		return fmt.Errorf("session directory %s is not a directory", dir)
	}
	for _, d := range []string{filepath.Join(stateRoot, AppDirName), dir} {
		if err := restrictSessionDir(d, runtime.GOOS, os.Chmod); err != nil {
			return err
		}
	}
	return nil
}

func restrictSessionDir(dir, goos string, chmod func(string, os.FileMode) error) error {
	info, err := os.Stat(dir)
	if err != nil {
		return fmt.Errorf("inspect %s: %w", dir, err)
	}
	if sessionDirRestricted(goos, info.Mode()) {
		return nil
	}
	if err := chmod(dir, DirPerm); err != nil {
		return fmt.Errorf("set permissions on %s: %w", dir, err)
	}
	return nil
}

func sessionDirRestricted(goos string, mode os.FileMode) bool {
	return goos == "windows" || mode.Perm() == DirPerm
}

func ReadSessionRecord(path string) (SessionRecord, error) {
	data, err := ReadSharedFileUpTo(path, MaxSessionRecordFileSize)
	if err != nil {
		return SessionRecord{}, fmt.Errorf("read session record: %w", err)
	}
	return DecodeSessionRecord(data)
}

func (l *SessionLock) RecordPath() string { return l.recordPath }

func (l *SessionLock) Read() (SessionRecord, bool, error) {
	release, err := l.hold()
	if err != nil {
		return SessionRecord{}, false, err
	}
	defer release()
	r, err := ReadSessionRecord(l.recordPath)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return SessionRecord{}, false, nil
	case err != nil:
		return SessionRecord{}, false, err
	case !l.owns(r):
		return SessionRecord{}, false, invalidSessionField("identity")
	}
	return r, true, nil
}

func (l *SessionLock) Replace(r SessionRecord) error {
	release, err := l.hold()
	if err != nil {
		return err
	}
	defer release()
	if !l.owns(r) {
		return invalidSessionField("identity")
	}
	data, err := EncodeSessionRecord(r)
	if err != nil {
		return err
	}
	if err := l.write(l.recordPath, data); err != nil {
		return fmt.Errorf("replace session record: %w", err)
	}
	return nil
}

func (l *SessionLock) Release() error {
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
	closeErr := f.Close()
	if unlockErr != nil {
		return fmt.Errorf("unlock session: %w", unlockErr)
	}
	if closeErr != nil {
		return fmt.Errorf("close session lock: %w", closeErr)
	}
	return nil
}

func (l *SessionLock) hold() (func(), error) {
	if l == nil {
		return nil, ErrSessionLockNotHeld
	}
	l.mu.Lock()
	if l.f == nil {
		l.mu.Unlock()
		return nil, ErrSessionLockNotHeld
	}
	return l.mu.Unlock, nil
}

func (l *SessionLock) owns(r SessionRecord) bool {
	return r.Provider == l.provider && r.SessionID == l.sessionID
}
