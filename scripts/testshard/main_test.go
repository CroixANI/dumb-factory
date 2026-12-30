package main

import (
	_ "embed"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

//go:embed testdata/internal_test.go.txt
var internalSample string

//go:embed testdata/external_test.go.txt
var externalSample string

//go:embed testdata/light_test.go.txt
var lightSample string

func sampleModule(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for name, data := range map[string]string{
		"go.mod":                 "module sample\n\ngo 1.21\n",
		"heavy/internal_test.go": internalSample,
		"heavy/external_test.go": externalSample,
		"light/light_test.go":    lightSample,
	} {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func sampleGo(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("go", args...)
	cmd.Dir = dir
	cmd.Env = append(cmd.Environ(), "GOFLAGS=", "GOWORK=off", "GOTOOLCHAIN=local", "GOPROXY=off")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return string(out)
}

func startedTests(output string) map[string]int {
	started := make(map[string]int)
	for _, line := range strings.Split(output, "\n") {
		if name, ok := strings.CutPrefix(strings.TrimSpace(line), "=== RUN   "); ok {
			started[name]++
		}
	}
	return started
}

func TestShardsRunWhatTheWholePackageRuns(t *testing.T) {
	dir := sampleModule(t)
	want := startedTests(sampleGo(t, dir, "test", "-v", "-count=1", "sample/heavy"))
	if want["TestShared"] != 2 || want["FuzzSeeds/seed#0"] != 1 || want["Example"] != 1 {
		t.Fatalf("sample package started %v", want)
	}
	got := make(map[string]int)
	s := suite{
		pkg:  "sample/heavy",
		list: func(args ...string) (string, error) { return sampleGo(t, dir, args...), nil },
		run: func(args ...string) error {
			for name, count := range startedTests(sampleGo(t, dir, append([]string{"test", "-v"}, args[1:]...)...)) {
				got[name] += count
			}
			return nil
		},
	}
	for _, shard := range []string{"1/4", "2/4", "3/4", "4/4"} {
		if err := s.execute([]string{shard, "-short", "-count=1"}); err != nil {
			t.Fatal(err)
		}
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("shards started %v, want %v", got, want)
	}
	got = make(map[string]int)
	if err := s.execute([]string{"rest", "-short", "-count=1"}); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, map[string]int{"TestLight": 1}) {
		t.Errorf("rest started %v, want only TestLight", got)
	}
}

func fakeSuite(listing string, listErr, runErr error, calls *[][]string) suite {
	return suite{
		pkg: "sample/heavy",
		list: func(args ...string) (string, error) {
			*calls = append(*calls, args)
			return listing, listErr
		},
		run: func(args ...string) error {
			*calls = append(*calls, args)
			return runErr
		},
	}
}

func TestCommands(t *testing.T) {
	const tests = "TestA\nTestB\nTestC\nok  \tsample/heavy\t0.005s\n"
	for _, tt := range []struct {
		name, listing string
		args          []string
		want          [][]string
	}{
		{"short shard", tests, []string{"1/2", "-short", "-race"}, [][]string{
			{"test", "-short", "-race", "-list", ".", "sample/heavy"},
			{"test", "-short", "-race", "-run", "^(TestA|TestC)$", "sample/heavy"},
		}},
		{"full shard", tests, []string{"2/2", "-race", "-count=1"}, [][]string{
			{"test", "-race", "-count=1", "-list", ".", "sample/heavy"},
			{"test", "-race", "-count=1", "-run", "^(TestB)$", "sample/heavy"},
		}},
		{"rest", "sample\nsample/heavy\nsample/heavy/part\n", []string{"rest", "-race", "-count=1"}, [][]string{
			{"list", "./..."},
			{"test", "-race", "-count=1", "sample", "sample/heavy/part"},
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var calls [][]string
			if err := fakeSuite(tt.listing, nil, nil, &calls).execute(tt.args); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(calls, tt.want) {
				t.Errorf("commands = %q, want %q", calls, tt.want)
			}
		})
	}
}

func TestFailuresStopTheJob(t *testing.T) {
	const tests = "TestA\nok  \tsample/heavy\t0.005s\n"
	failure := errors.New("exit status 1")
	for _, tt := range []struct {
		name, listing   string
		listErr, runErr error
		args            []string
		wantCalls       int
	}{
		{"no arguments", tests, nil, nil, nil, 0},
		{"unknown shard", tests, nil, nil, []string{"2/1"}, 0},
		{"failed test listing", tests, failure, nil, []string{"1/1"}, 1},
		{"incomplete test listing", "TestA\n", nil, nil, []string{"1/1"}, 1},
		{"empty shard", tests, nil, nil, []string{"2/2"}, 1},
		{"failed tests", tests, nil, failure, []string{"1/1"}, 2},
		{"failed package listing", "sample\nsample/heavy\n", failure, nil, []string{"rest"}, 1},
		{"renamed sharded package", "sample\nsample/other\n", nil, nil, []string{"rest"}, 1},
		{"no other packages", "sample/heavy\n", nil, nil, []string{"rest"}, 1},
		{"failed other packages", "sample\nsample/heavy\n", nil, failure, []string{"rest"}, 2},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var calls [][]string
			if err := fakeSuite(tt.listing, tt.listErr, tt.runErr, &calls).execute(tt.args); err == nil {
				t.Error("the command succeeded")
			}
			if len(calls) != tt.wantCalls {
				t.Errorf("commands = %q, want %d", calls, tt.wantCalls)
			}
		})
	}
}
