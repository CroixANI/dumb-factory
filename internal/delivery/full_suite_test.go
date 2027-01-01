package delivery

import (
	"flag"
	"fmt"
	"os"
	"strconv"
	"testing"
)

const processTestsEnv = "DUMB_FACTORY_TEST_PROCESSES"

func requireFullSuite(t *testing.T) {
	t.Helper()
	if testing.Short() {
		t.Skip("extended integration scenarios run nightly and before release")
	}
}

func requireProcessTier(t testing.TB) {
	t.Helper()
	if testing.Short() && os.Getenv(processTestsEnv) != "1" {
		t.Skipf("tests that start processes need %s=1 or a run without -short", processTestsEnv)
	}
}

type skipRecorder struct {
	testing.TB
	skipped bool
}

func (r *skipRecorder) Helper() {}

func (r *skipRecorder) Skipf(string, ...any) { r.skipped = true }

func TestProcessTierFollowsShortModeAndTheSwitch(t *testing.T) {
	setShort := func(t *testing.T, short bool) {
		t.Helper()
		if err := flag.Set("test.short", strconv.FormatBool(short)); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		short       bool
		setting     string
		wantSkipped bool
	}{
		{short: true, setting: "1"},
		{short: true, setting: "", wantSkipped: true},
		{short: true, setting: "0", wantSkipped: true},
		{short: true, setting: "true", wantSkipped: true},
		{short: false, setting: "1"},
		{short: false, setting: ""},
		{short: false, setting: "0"},
	} {
		t.Run(fmt.Sprintf("short=%t switch=%q", tc.short, tc.setting), func(t *testing.T) {
			original := testing.Short()
			t.Cleanup(func() { setShort(t, original) })
			setShort(t, tc.short)
			t.Setenv(processTestsEnv, tc.setting)
			var gate skipRecorder
			requireProcessTier(&gate)
			if gate.skipped != tc.wantSkipped {
				t.Errorf("process test skipped = %t, want %t", gate.skipped, tc.wantSkipped)
			}
		})
	}
}
