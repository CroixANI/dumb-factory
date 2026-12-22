package delivery

import (
	"os"
	"testing"

	"dumb-factory/internal/git"
	"dumb-factory/internal/testcmd"
)

func TestMain(m *testing.M) {
	testcmd.Dispatch(runDeliveryCommand)
	if code, hook := git.RunPreservedPushHook(); hook {
		os.Exit(code)
	}
	os.Exit(m.Run())
}
