package delivery

import (
	"os"
	"testing"

	"dumb-factory/internal/git"
)

func TestMain(m *testing.M) {
	if code, hook := git.RunPreservedPushHook(); hook {
		os.Exit(code)
	}
	os.Exit(m.Run())
}
