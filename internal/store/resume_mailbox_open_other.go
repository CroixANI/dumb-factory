//go:build !linux && !darwin && !freebsd && !netbsd && !openbsd && !dragonfly && !windows

package store

import "os"

func statResumeDirectory(path string) (os.FileInfo, error) { return os.Lstat(path) }

func openResumeFile(path string) (*os.File, error) { return os.Open(path) }
