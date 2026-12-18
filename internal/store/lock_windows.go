//go:build windows

package store

import (
	"errors"
	"os"
	"syscall"
	"unsafe"
)

var (
	modkernel32      = syscall.NewLazyDLL("kernel32.dll")
	procLockFileEx   = modkernel32.NewProc("LockFileEx")
	procUnlockFileEx = modkernel32.NewProc("UnlockFileEx")
)

const (
	lockfileFailImmediately = 0x00000001
	lockfileExclusiveLock   = 0x00000002

	errorLockViolation syscall.Errno = 33

	// The locked byte lies far beyond the PID written at the start of the
	// file so readers of the diagnostic PID are never blocked.
	lockOffsetHigh = 0x40000000
)

// lockFile takes a nonblocking exclusive LockFileEx lock on f. Windows locks
// belong to the handle and are released when the handle closes or the process
// exits.
func lockFile(f *os.File) error {
	ol := syscall.Overlapped{OffsetHigh: lockOffsetHigh}
	r, _, err := procLockFileEx.Call(f.Fd(),
		lockfileExclusiveLock|lockfileFailImmediately, 0, 1, 0,
		uintptr(unsafe.Pointer(&ol))) //nolint:gosec // Overlapped outlives the synchronous call
	if r != 0 {
		return nil
	}
	if errors.Is(err, errorLockViolation) || errors.Is(err, syscall.ERROR_IO_PENDING) {
		return ErrRepoLocked
	}
	return err
}

// unlockFile releases the lock taken by lockFile.
func unlockFile(f *os.File) error {
	ol := syscall.Overlapped{OffsetHigh: lockOffsetHigh}
	r, _, err := procUnlockFileEx.Call(f.Fd(), 0, 1, 0,
		uintptr(unsafe.Pointer(&ol))) //nolint:gosec // Overlapped outlives the synchronous call
	if r != 0 {
		return nil
	}
	return err
}
