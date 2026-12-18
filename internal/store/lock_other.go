//go:build !(linux || darwin || freebsd || netbsd || openbsd || dragonfly || windows)

package store

import (
	"errors"
	"os"
)

// errLockUnsupported reports a platform without a supported OS file lock.
// Startup fails rather than running without exclusive ownership.
var errLockUnsupported = errors.New("repository ownership lock is not supported on this platform")

func lockFile(*os.File) error { return errLockUnsupported }

func unlockFile(*os.File) error { return errLockUnsupported }
