package store

import (
	"os"
	"strings"
	"syscall"
)

func openResumeFile(path string) (*os.File, error) {
	return openResumePath(path, syscall.GENERIC_READ, 0)
}

func statResumeDirectory(path string) (os.FileInfo, error) {
	// Lstat may defer looking up the file ID until SameFile is called. Stat
	// on a no-follow handle captures the identity now and keeps link modes.
	f, err := openResumePath(path, 0, syscall.FILE_FLAG_BACKUP_SEMANTICS)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return f.Stat()
}

func openResumePath(path string, access, flags uint32) (*os.File, error) {
	// CreateFile needs the extended path form for long state paths on
	// systems that enforce MAX_PATH. The path has already been cleaned.
	if len(path) >= 248 && !strings.HasPrefix(path, `\\?\`) {
		if unc, ok := strings.CutPrefix(path, `\\`); ok {
			path = `\\?\UNC\` + unc
		} else {
			path = `\\?\` + path
		}
	}
	name, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	fd, err := syscall.CreateFile(name, access,
		syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE|syscall.FILE_SHARE_DELETE,
		nil, syscall.OPEN_EXISTING, flags|syscall.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), path), nil
}
