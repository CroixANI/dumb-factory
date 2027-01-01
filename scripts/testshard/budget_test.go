package main

import (
	"bytes"
	_ "embed"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/testcmd"
)

//go:embed testdata/summary-enforced.golden
var enforcedSummary string

//go:embed testdata/summary-report.golden
var reportSummary string

func TestMain(m *testing.M) {
	testcmd.Dispatch(runFakeGo)
	os.Exit(m.Run())
}

func runFakeGo(c testcmd.Command) int {
	if slices.Contains(c.Args, "-list") {
		fmt.Print("TestA\nTestB\nok  \tsample\t0.005s\n")
		return 0
	}
	testcmd.Write(c.File("args"), strings.Join(c.Args, "\n"))
	testcmd.Write(c.File("env"), strings.Join(os.Environ(), "\n"))
	fmt.Println("test output")
	if c.Mode == "broken" {
		return 3
	}
	return 0
}

func TestMeasurementRecordsTimeAndKeepsTheCommand(t *testing.T) {
	for _, tt := range []struct {
		mode, flag string
		want       record
	}{
		{"passed", "-short", record{"test root (2/2)", "short", 42.5, 0}},
		{"broken", "-count=1", record{"test root (2/2)", "full", 42.5, 3}},
	} {
		t.Run(tt.mode, func(t *testing.T) {
			bin := t.TempDir()
			testcmd.Install(t, filepath.Join(bin, "go"), tt.mode)
			t.Setenv("PATH", bin)
			path := filepath.Join(t.TempDir(), "time.json")
			s := suite{packages: shardedPackages, list: goOutput, run: goRun}
			elapsed := func() time.Duration {
				if !testcmd.Exists(filepath.Join(bin, "args")) {
					t.Error("the time was taken before the tests ran")
				}
				return 42500 * time.Millisecond
			}
			if code := s.measure([]string{"-record", path, "root", "2/2", tt.flag, "-race"}, elapsed); code != tt.want.ExitCode {
				t.Errorf("exit code = %d, want %d", code, tt.want.ExitCode)
			}
			got, err := readRecord(path)
			if err != nil || got != tt.want {
				t.Errorf("record = %+v, %v, want %+v", got, err, tt.want)
			}
			want := strings.Join([]string{"test", tt.flag, "-race", "-run", "^(TestB)$", "dumb-factory"}, "\n")
			if args := testcmd.Read(filepath.Join(bin, "args")); args != want {
				t.Errorf("go arguments = %q, want %q", args, want)
			}
			env, parent := strings.Split(testcmd.Read(filepath.Join(bin, "env")), "\n"), os.Environ()
			slices.Sort(env)
			slices.Sort(parent)
			if !slices.Equal(env, parent) {
				t.Errorf("go environment = %q, want %q", env, parent)
			}
		})
	}
}

func TestMeasurementDoesNotChangeTheResult(t *testing.T) {
	elapsed := func() time.Duration { return time.Second }
	var calls [][]string
	s := fakeSuite("TestA\nok  \tsample\t0.005s\n", nil, nil, &calls)
	if code := s.measure([]string{"root", "1/1"}, elapsed); code != 0 {
		t.Errorf("exit code without a record = %d", code)
	}
	if code := s.measure([]string{"-record", filepath.Join(t.TempDir(), "missing", "time.json"), "root", "1/1"}, elapsed); code != 0 {
		t.Errorf("exit code after a failed write = %d", code)
	}
	if code := s.measure([]string{"root", "2/1"}, elapsed); code != 2 {
		t.Errorf("exit code for invalid arguments = %d", code)
	}
}

func TestBudget(t *testing.T) {
	fast := record{"test root (1/2)", "short", 61.25, 0}
	edge := record{"test root (2/2)", "short", 120, 0}
	rest := record{"test other packages", "short", 30, 0}
	slow := record{"test root (2/2)", "short", 125.5, 0}
	failed := record{"test other packages", "short", 30, 1}
	for _, tt := range []struct {
		name     string
		records  []record
		results  string
		problems []string
	}{
		{"within the budget", []record{fast, edge, rest}, "success success", nil},
		{"over the budget", []record{fast, slow, rest}, "success success", []string{
			"test root (2/2) took 125.50 s, 5.50 s over the budget of 120 s",
		}},
		{"missing record", []record{fast, rest}, "success success", []string{
			"test root (2/2) has no record: its test command did not finish",
		}},
		{"failed tests", []record{fast, edge, failed}, "success success", []string{
			"test other packages exited with code 1, so its time does not confirm the budget",
		}},
		{"stale record of a canceled job", []record{fast, edge, rest}, "success cancelled", []string{
			"the test jobs did not all succeed: success cancelled",
		}},
		{"unexpected job", []record{fast, edge, rest, {"test git (1/2)", "short", 1, 0}}, "success success", []string{
			"test git (1/2) has a record but is not an expected job",
		}},
		{"invalid time", []record{fast, edge, {"test other packages", "short", 0, 0}}, "success success", []string{
			"the record time.json is invalid: the job or the time is missing",
			"test other packages has no record: its test command did not finish",
		}},
		{"two records", []record{fast, edge, rest, rest}, "success success", []string{
			"test other packages has more than one record",
		}},
		{"no records", nil, "failure skipped", []string{
			"the test jobs did not all succeed: failure skipped",
			"test root (1/2) has no record: its test command did not finish",
			"test root (2/2) has no record: its test command did not finish",
			"test other packages has no record: its test command did not finish",
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			for i, r := range tt.records {
				job := filepath.Join(dir, "records", fmt.Sprint(i))
				if err := os.MkdirAll(job, 0700); err != nil {
					t.Fatal(err)
				}
				if err := r.write(filepath.Join(job, "time.json")); err != nil {
					t.Fatal(err)
				}
			}
			for _, enforce := range []bool{true, false} {
				wantCode := 0
				var want []string
				if enforce && len(tt.problems) > 0 {
					wantCode = 1
					for _, problem := range tt.problems {
						want = append(want, "::error title=Test budget::"+problem)
					}
				}
				var out bytes.Buffer
				code := checkBudget([]string{
					fmt.Sprintf("-enforce=%t", enforce), "-records", filepath.Join(dir, "records"),
					"-results", tt.results, "-summary", filepath.Join(dir, "summary.md"), "root/2", "rest",
				}, &out)
				if code != wantCode {
					t.Errorf("enforce %t: exit code = %d, want %d", enforce, code, wantCode)
				}
				var got []string
				for _, line := range strings.Split(out.String(), "\n") {
					if strings.HasPrefix(line, "::") {
						got = append(got, line)
					}
				}
				if !slices.Equal(got, want) {
					t.Errorf("enforce %t: annotations = %q, want %q", enforce, got, want)
				}
			}
		})
	}
}

func TestBudgetSummary(t *testing.T) {
	dir := t.TempDir()
	for i, r := range []record{
		{"test root (1/2)", "full", 61.25, 0},
		{"test root (2/2)", "full", 125.5, 1},
	} {
		if err := r.write(filepath.Join(dir, fmt.Sprint(i))); err != nil {
			t.Fatal(err)
		}
	}
	for enforce, want := range map[bool]string{true: enforcedSummary, false: reportSummary} {
		path := filepath.Join(t.TempDir(), "summary.md")
		testcmd.Write(path, "earlier step\n")
		var out bytes.Buffer
		checkBudget([]string{fmt.Sprintf("-enforce=%t", enforce), "-records", dir, "-summary", path, "root/2", "rest"}, &out)
		want = strings.ReplaceAll(want, "\r\n", "\n")
		if got := strings.ReplaceAll(out.String(), "\r\n", "\n"); !strings.HasPrefix(got, want) {
			t.Errorf("enforce %t: log = %s\nwant %s", enforce, got, want)
		}
		want = "earlier step\n" + want
		if got := strings.ReplaceAll(testcmd.Read(path), "\r\n", "\n"); got != want {
			t.Errorf("enforce %t: summary = %s\nwant %s", enforce, got, want)
		}
	}
}

func TestBudgetRejectsInvalidArguments(t *testing.T) {
	for _, suites := range [][]string{nil, {"root"}, {"root/0"}, {"root/x"}, {"light/2"}} {
		if jobs, err := expectedJobs(suites); err == nil {
			t.Errorf("%q expects %q", suites, jobs)
		}
		if code := checkBudget(append([]string{"-enforce=false"}, suites...), &bytes.Buffer{}); code != 2 {
			t.Errorf("%q: exit code = %d, want 2", suites, code)
		}
	}
	got, err := expectedJobs([]string{"delivery/2", "rest"})
	if want := []string{"test delivery (1/2)", "test delivery (2/2)", "test other packages"}; err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("jobs = %q, %v, want %q", got, err, want)
	}
}
