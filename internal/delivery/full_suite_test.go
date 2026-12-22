package delivery

import "testing"

func requireFullSuite(t *testing.T) {
	t.Helper()
	if testing.Short() {
		t.Skip("extended integration scenarios run nightly and before release")
	}
}
