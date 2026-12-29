//go:build !windows

package store

func writeDailyAtomic(path string, data []byte) error {
	return WriteFileAtomic(path, data)
}
