//go:build linux || darwin || freebsd || netbsd || openbsd || dragonfly

package store

import (
	"os"
	"syscall"
)

func statResumeDirectory(path string) (os.FileInfo, error) { return os.Lstat(path) }

// O_NONBLOCK keeps a racing FIFO from blocking admission or the client.
func openResumeFile(path string) (*os.File, error) {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_CLOEXEC|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), path), nil //nolint:gosec // Open returned a valid file descriptor.
}
