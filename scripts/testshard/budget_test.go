package main

import (
	"bytes"
	"crypto/sha256"
	_ "embed"
	"fmt"
	"os"
	"path/filepath"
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
	testcmd.Write(c.File("env"), environmentDigest())
	fmt.Println("test output")
	if c.Mode == "broken" {
		return 3
	}
	return 0
}

func environmentDigest() string {
	env := os.Environ()
	slices.Sort(env)
	return fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join(env, "\x00"))))
}

func TestMeasurementRecordsTimeAndKeepsTheCommand(t *testing.T) {
	for _, tt := range []struct {
		mode, flag string
		want       record
	}{
		{"passed", "-short", record{"test root (2/2)", "short", 42.5, 0, 3}},
		{"broken", "-count=1", record{"test root (2/2)", "full", 42.5, 3, 3}},
	} {
		t.Run(tt.mode, func(t *testing.T) {
			bin := t.TempDir()
			testcmd.Install(t, filepath.Join(bin, "go"), tt.mode)
			t.Setenv("PATH", bin)
			t.Setenv("GITHUB_RUN_ATTEMPT", "3")
			t.Setenv("TESTSHARD_MULTILINE", "first line\nsecond line")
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
			if testcmd.Read(filepath.Join(bin, "env")) != environmentDigest() {
				t.Error("the go command got another environment than testshard")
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

const firstAttempt = `[{"root-1": "1", "root-2": "1"}, {"rest": "1"}]`

func annotations(output string) []string {
	var lines []string
	for _, line := range strings.Split(output, "\n") {
		if strings.HasPrefix(line, "::") {
			lines = append(lines, line)
		}
	}
	return lines
}

func TestBudget(t *testing.T) {
	fast := record{"test root (1/2)", "short", 61.25, 0, 1}
	edge := record{"test root (2/2)", "short", 120, 0, 1}
	rest := record{"test other packages", "short", 30, 0, 1}
	slow := record{"test root (2/2)", "short", 125.5, 0, 1}
	failed := record{"test other packages", "short", 30, 1, 1}
	rerun := record{"test root (2/2)", "short", 90, 0, 2}
	const rerunShard = `[{"root-1": "1", "root-2": "2"}, {"rest": "1"}]`
	for _, tt := range []struct {
		name     string
		records  []record
		results  string
		problems []string
		attempts string
		download string
	}{
		{"within the budget", []record{fast, edge, rest}, "success success", nil, firstAttempt, "success"},
		{"over the budget", []record{fast, slow, rest}, "success success", []string{
			"test root (2/2) took 125.50 s, 5.50 s over the budget of 120 s",
		}, firstAttempt, "success"},
		{"missing record", []record{fast, rest}, "success success", []string{
			"test root (2/2) has no record",
		}, firstAttempt, "success"},
		{"failed tests", []record{fast, edge, failed}, "success success", []string{
			"test other packages exited with code 1, so its time does not confirm the budget",
		}, firstAttempt, "success"},
		{"stale record of a canceled job", []record{fast, edge, rest}, "success cancelled", []string{
			"the test jobs did not all succeed: success cancelled",
		}, firstAttempt, "success"},
		{"unexpected job", []record{fast, edge, rest, {"test git (1/2)", "short", 1, 0, 1}}, "success success", []string{
			"a record is invalid: it does not name an expected job",
		}, firstAttempt, "success"},
		{"invalid time", []record{fast, edge, {"test other packages", "short", 0, 0, 1}}, "success success", []string{
			"a record is invalid: the job or the time is missing",
			"test other packages has no record",
		}, firstAttempt, "success"},
		{"two records", []record{fast, edge, rest, rest}, "success success", []string{
			"test other packages has more than one record",
		}, firstAttempt, "success"},
		{"no records", nil, "failure skipped", []string{
			"the test jobs did not all succeed: failure skipped",
			"test root (1/2) has no record",
			"test root (2/2) has no record",
			"test other packages has no record",
		}, firstAttempt, "success"},
		{"rerun of one job", []record{fast, rerun, rest}, "success success", nil, rerunShard, "success"},
		{"record lost in a rerun", []record{fast, edge, rest}, "success success", []string{
			"test root (2/2) has a record of attempt 1 but last ran in attempt 2",
		}, rerunShard, "success"},
		{"slow run with a record lost in a rerun of all jobs", []record{
			fast, {"test root (2/2)", "short", 125.5, 0, 2}, {"test other packages", "short", 30, 0, 2},
		}, "success success", []string{
			"test root (1/2) has a record of attempt 1 but last ran in attempt 2",
			"test root (2/2) took 125.50 s, 5.50 s over the budget of 120 s",
		}, `[{"root-1": "2", "root-2": "2"}, {"rest": "2"}]`, "success"},
		{"unreported attempt", []record{fast, edge, rest}, "success success", []string{
			"test other packages has a record but did not report its attempt",
		}, `[{"root-1": "1", "root-2": "1"}, {}]`, "success"},
		{"unreadable attempts", nil, "success success", []string{
			"the attempts of the test jobs cannot be read",
			"test root (1/2) has no record",
			"test root (2/2) has no record",
			"test other packages has no record",
		}, "", "success"},
		{"failed download", []record{fast, edge, rest}, "success success", []string{
			"the download of the records failed, so they do not confirm the budget",
		}, firstAttempt, "failure"},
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
					"-results", tt.results, "-attempts", tt.attempts, "-download", tt.download,
					"-summary", filepath.Join(dir, "summary.md"), "root/2", "rest",
				}, &out)
				if code != wantCode {
					t.Errorf("enforce %t: exit code = %d, want %d", enforce, code, wantCode)
				}
				if got := annotations(out.String()); !slices.Equal(got, want) {
					t.Errorf("enforce %t: annotations = %q, want %q", enforce, got, want)
				}
			}
		})
	}
}

func TestBudgetShowsEveryExcess(t *testing.T) {
	for _, tt := range []struct {
		seconds      float64
		time, excess string
	}{
		{120.001, "120.00", "<0.01"},
		{120.004, "120.00", "<0.01"},
		{120.006, "120.01", "0.01"},
		{120.01, "120.01", "0.01"},
	} {
		dir := t.TempDir()
		if err := (record{"test other packages", "short", tt.seconds, 0, 1}).write(filepath.Join(dir, "time.json")); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(t.TempDir(), "summary.md")
		var out bytes.Buffer
		code := checkBudget([]string{"-enforce", "-records", dir, "-attempts", firstAttempt, "-download", "success", "-summary", path, "rest"}, &out)
		problem := "test other packages took " + tt.time + " s, " + tt.excess + " s over the budget of 120 s"
		if got, want := annotations(out.String()), []string{"::error title=Test budget::" + problem}; code != 1 || !slices.Equal(got, want) {
			t.Errorf("%g s: exit code = %d, annotations = %q, want %q", tt.seconds, code, got, want)
		}
		row := "| test other packages | short | " + tt.time + " | 120 | **" + tt.excess + "** | 0 |"
		for name, text := range map[string]string{"log": out.String(), "summary": testcmd.Read(path)} {
			for _, want := range []string{row, "- " + problem} {
				if !strings.Contains(text, want) {
					t.Errorf("%g s: the %s lacks %q:\n%s", tt.seconds, name, want, text)
				}
			}
		}
	}
}

func TestBudgetRejectsMalformedRecords(t *testing.T) {
	for _, tt := range []struct{ name, data, problem string }{
		{"only the job and the time", `{"job": "test other packages", "seconds": 30}`, "the mode is unknown"},
		{"unknown mode", `{"job": "test other packages", "mode": "short\n::error::injected", "seconds": 30, "exit_code": 0, "attempt": 1}`, "the mode is unknown"},
		{"no exit code", `{"job": "test other packages", "mode": "short", "seconds": 30, "attempt": 1}`, "the exit code is missing"},
		{"null exit code", `{"job": "test other packages", "mode": "short", "seconds": 30, "exit_code": null, "attempt": 1}`, "the exit code is missing"},
		{"unknown job", `{"job": "test\n::error::injected", "mode": "short", "seconds": 30, "exit_code": 0, "attempt": 1}`, "it does not name an expected job"},
		{"wrong type", `{"job": "test other packages", "seconds": "\n::error::injected"}`, "the file is not a JSON record"},
		{"no JSON", "\n::error::injected\n", "the file is not a JSON record"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			testcmd.Write(filepath.Join(dir, "injected.json"), tt.data)
			path := filepath.Join(t.TempDir(), "summary.md")
			var out bytes.Buffer
			code := checkBudget([]string{"-enforce", "-records", dir, "-attempts", firstAttempt, "-download", "success", "-summary", path, "rest"}, &out)
			want := []string{
				"::error title=Test budget::a record is invalid: " + tt.problem,
				"::error title=Test budget::test other packages has no record",
			}
			if got := annotations(out.String()); code != 1 || !slices.Equal(got, want) {
				t.Errorf("exit code = %d, annotations = %q, want %q", code, got, want)
			}
			if strings.Contains(out.String()+testcmd.Read(path), "injected") {
				t.Errorf("the log or the summary contains text from the record:\n%s", out.String())
			}
		})
	}
}

func TestBudgetSummary(t *testing.T) {
	dir := t.TempDir()
	for i, r := range []record{
		{"test root (1/2)", "full", 61.25, 0, 1},
		{"test root (2/2)", "full", 125.5, 1, 1},
	} {
		if err := r.write(filepath.Join(dir, fmt.Sprint(i))); err != nil {
			t.Fatal(err)
		}
	}
	for enforce, want := range map[bool]string{true: enforcedSummary, false: reportSummary} {
		path := filepath.Join(t.TempDir(), "summary.md")
		testcmd.Write(path, "earlier step\n")
		var out bytes.Buffer
		checkBudget([]string{fmt.Sprintf("-enforce=%t", enforce), "-records", dir, "-attempts", firstAttempt, "-download", "success", "-summary", path, "root/2", "rest"}, &out)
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

func labels(jobs []part) []string {
	var names []string
	for _, job := range jobs {
		names = append(names, job.String())
	}
	return names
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
	if want := []string{"test delivery (1/2)", "test delivery (2/2)", "test other packages"}; err != nil || !slices.Equal(labels(got), want) {
		t.Errorf("jobs = %q, %v, want %q", got, err, want)
	}
}
