//go:build !(linux || darwin || freebsd || netbsd || openbsd || dragonfly || windows)

package store

import (
	"errors"
	"os"
)

var errLockUnsupported = errors.New("repository ownership lock is not supported on this platform")

func lockFile(*os.File) error { return errLockUnsupported }

func lockFileShared(*os.File) error { return errLockUnsupported }

func unlockFile(*os.File) error { return errLockUnsupported }
