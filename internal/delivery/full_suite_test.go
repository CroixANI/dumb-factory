package delivery

import "testing"

// Opt in per test so new cases and shared fixtures run on PRs by default.
func requireFullSuite(t *testing.T) {
	t.Helper()
	if testing.Short() {
		t.Skip("extended integration scenarios run nightly and before release")
	}
}
