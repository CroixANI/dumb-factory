package delivery

import (
	"flag"
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
)

const processTestsEnv = "DUMB_FACTORY_TEST_PROCESSES"

func requireFullSuite(t *testing.T) {
	t.Helper()
	if testing.Short() {
		t.Skip("extended integration scenarios run nightly and before release")
	}
}

type processTierDecision int

const (
	runProcessTest processTierDecision = iota
	skipProcessTest
	failProcessTest
)

func decideProcessTier(short bool, setting string, ci bool) processTierDecision {
	switch {
	case !short || setting == "1":
		return runProcessTest
	case ci && setting != "0":
		return failProcessTest
	default:
		return skipProcessTest
	}
}

func requireProcessTier(t testing.TB) {
	t.Helper()
	switch decideProcessTier(testing.Short(), os.Getenv(processTestsEnv), os.Getenv("CI") != "") {
	case runProcessTest:
	case skipProcessTest:
		t.Skipf("tests that start processes need %s=1 or a run without -short", processTestsEnv)
	case failProcessTest:
		t.Fatalf("CI runs with -short must set %[1]s: use %[1]s=1 to run the tests that start processes or %[1]s=0 to skip them", processTestsEnv)
	}
}

type gateRecorder struct {
	testing.TB
	decision processTierDecision
	message  string
}

func (r *gateRecorder) Helper() {}

func (r *gateRecorder) Skipf(format string, args ...any) {
	r.decision, r.message = skipProcessTest, fmt.Sprintf(format, args...)
}

func (r *gateRecorder) Fatalf(format string, args ...any) {
	r.decision, r.message = failProcessTest, fmt.Sprintf(format, args...)
}

func TestProcessTierFollowsShortModeAndTheSwitch(t *testing.T) {
	setShort := func(t *testing.T, short bool) {
		t.Helper()
		if err := flag.Set("test.short", strconv.FormatBool(short)); err != nil {
			t.Fatal(err)
		}
	}
	const unset = "unset"
	hints := map[processTierDecision][]string{
		skipProcessTest: {processTestsEnv + "=1", "without -short"},
		failProcessTest: {processTestsEnv + "=1", processTestsEnv + "=0"},
	}
	for _, tc := range []struct {
		short   bool
		ci      string
		setting string
		want    processTierDecision
	}{
		{short: true, setting: "1", want: runProcessTest},
		{short: true, setting: unset, want: skipProcessTest},
		{short: true, setting: "", want: skipProcessTest},
		{short: true, setting: "0", want: skipProcessTest},
		{short: true, setting: "true", want: skipProcessTest},
		{short: true, ci: "true", setting: "1", want: runProcessTest},
		{short: true, ci: "true", setting: unset, want: failProcessTest},
		{short: true, ci: "true", setting: "", want: failProcessTest},
		{short: true, ci: "true", setting: "0", want: skipProcessTest},
		{short: true, ci: "true", setting: "true", want: failProcessTest},
		{short: true, ci: "1", setting: unset, want: failProcessTest},
		{short: false, setting: "1", want: runProcessTest},
		{short: false, setting: unset, want: runProcessTest},
		{short: false, setting: "", want: runProcessTest},
		{short: false, setting: "0", want: runProcessTest},
		{short: false, setting: "true", want: runProcessTest},
		{short: false, ci: "true", setting: "1", want: runProcessTest},
		{short: false, ci: "true", setting: unset, want: runProcessTest},
		{short: false, ci: "true", setting: "", want: runProcessTest},
		{short: false, ci: "true", setting: "0", want: runProcessTest},
		{short: false, ci: "true", setting: "true", want: runProcessTest},
	} {
		t.Run(fmt.Sprintf("short=%t CI=%q switch=%q", tc.short, tc.ci, tc.setting), func(t *testing.T) {
			original := testing.Short()
			t.Cleanup(func() { setShort(t, original) })
			setShort(t, tc.short)
			t.Setenv("CI", tc.ci)
			t.Setenv(processTestsEnv, tc.setting)
			if tc.setting == unset {
				if err := os.Unsetenv(processTestsEnv); err != nil {
					t.Fatal(err)
				}
			}
			var gate gateRecorder
			requireProcessTier(&gate)
			if gate.decision != tc.want {
				t.Errorf("process test decision = %d, want %d", gate.decision, tc.want)
			}
			for _, hint := range hints[tc.want] {
				if !strings.Contains(gate.message, hint) {
					t.Errorf("message %q does not mention %q", gate.message, hint)
				}
			}
		})
	}
}
