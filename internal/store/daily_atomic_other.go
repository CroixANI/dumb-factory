//go:build !windows

package store

import "os"

func WriteSharedFileAtomic(path string, data []byte) error {
	return WriteFileAtomic(path, data)
}

func replaceSharedFile(temp, target string) error { return os.Rename(temp, target) }
