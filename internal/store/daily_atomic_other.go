//go:build !windows

package store

func writeSharedFileAtomic(path string, data []byte) error {
	return WriteFileAtomic(path, data)
}
