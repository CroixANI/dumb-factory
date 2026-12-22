package delivery

import (
	"os"
	"testing"

	"dumb-factory/internal/git"
)

// Git launches a private copy of the running executable, which is the
// package test binary during integration tests.
func TestMain(m *testing.M) {
	if code, hook := git.RunPreservedPushHook(); hook {
		os.Exit(code)
	}
	os.Exit(m.Run())
}
