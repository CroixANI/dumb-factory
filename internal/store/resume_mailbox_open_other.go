//go:build !linux && !darwin && !freebsd && !netbsd && !openbsd && !dragonfly && !windows

package store

import "os"

// Platforms without repository locking never start a mailbox owner.
func openResumeFile(path string) (*os.File, error) { return os.Open(path) }
