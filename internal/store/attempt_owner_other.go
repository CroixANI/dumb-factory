//go:build !unix

package store

import (
	"os"
	"runtime"
)

// Windows uses the private runtime root's inherited user ACL.
func attemptOwned(os.FileInfo) bool { return runtime.GOOS == "windows" }
