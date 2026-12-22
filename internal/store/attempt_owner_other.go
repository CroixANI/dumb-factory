//go:build !unix

package store

import (
	"os"
	"runtime"
)

func attemptOwned(os.FileInfo) bool { return runtime.GOOS == "windows" }
