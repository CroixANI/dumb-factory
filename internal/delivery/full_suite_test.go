package delivery

import (
	"os"
	"testing"
)

const processTestsEnv = "DUMB_FACTORY_TEST_PROCESSES"

func requireFullSuite(t *testing.T) {
	t.Helper()
	if testing.Short() {
		t.Skip("extended integration scenarios run nightly and before release")
	}
}

func requireProcessTier(t *testing.T) {
	t.Helper()
	if testing.Short() && os.Getenv(processTestsEnv) != "1" {
		t.Skipf("tests that start processes need %s=1 or a run without -short", processTestsEnv)
	}
}
