//go:build !windows

package dashboard

import "os"

func openSharedReader(path string) (*os.File, error) { return os.Open(path) }
