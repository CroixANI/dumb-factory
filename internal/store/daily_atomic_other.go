//go:build !windows

package store

func WriteSharedFileAtomic(path string, data []byte) error {
	return WriteFileAtomic(path, data)
}
