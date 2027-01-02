package repocmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/git/gittest"
	"dumb-factory/internal/testcmd"
)

const fixtureLifetime = time.Minute

func TestMain(m *testing.M) {
	testcmd.Dispatch(runFixture)
	os.Exit(m.Run())
}

func runFixture(c testcmd.Command) int {
	switch c.Mode {
	case "emit":
		fmt.Print(c.Data[0])
		fmt.Fprint(os.Stderr, c.Data[1])
		return exitCode(c.Data[2])
	case "write":
		for i := 0; i+1 < len(c.Data); i += 2 {
			testcmd.Must(os.MkdirAll(filepath.Dir(c.Data[i]), 0o750))
			testcmd.Write(c.Data[i], c.Data[i+1])
		}
		return exitCode(c.Data[len(c.Data)-1])
	case "remove":
		testcmd.Must(os.Remove(c.Data[0]))
		return 0
	case "flood":
		count, err := strconv.Atoi(c.Data[1])
		testcmd.Must(err)
		fmt.Print(strings.Repeat(c.Data[0], count))
		fmt.Print("END")
		return 0
	case "write-and-wait":
		testcmd.Write(c.Data[0], "")
		time.Sleep(fixtureLifetime)
		return 0
	case "parent-of-heartbeat":
		c.StartHeartbeat(c.Data[0])
		time.Sleep(fixtureLifetime)
		return 0
	case "leave-output-open":
		if slices.Equal(c.Args, []string{"hold"}) {
			for deadline := time.Now().Add(fixtureLifetime); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
				testcmd.Append(c.Data[0], ".")
			}
			return 0
		}
		child := exec.Command(c.Path, "hold")
		child.Stdout = os.Stdout
		testcmd.Must(child.Start())
		testcmd.Must(child.Process.Release())
		for _, heartbeat := range c.Data[1:] {
			c.StartHeartbeat(heartbeat)
		}
		for deadline := time.Now().Add(fixtureLifetime); !allExist(c.Data) && time.Now().Before(deadline); {
			time.Sleep(10 * time.Millisecond)
		}
		return 0
	}
	return 99
}

func allExist(paths []string) bool {
	for _, path := range paths {
		if !testcmd.Exists(path) {
			return false
		}
	}
	return true
}

func exitCode(text string) int {
	code, err := strconv.Atoi(text)
	testcmd.Must(err)
	return code
}

type repository struct {
	dir string
	bin string
}

func newRepository(t *testing.T) repository {
	t.Helper()
	gittest.Isolate(t)
	dir := t.TempDir()
	gittest.Git(t, dir, false, "init", "-q")
	gittest.WriteFile(t, dir, ".gitignore", "node_modules/\n*.log\n")
	gittest.WriteFile(t, dir, "tracked.txt", "original\n")
	gittest.CommitAll(t, dir, "initial")
	return repository{dir: dir, bin: t.TempDir()}
}

func (r repository) program(t *testing.T, name, mode string, data ...string) string {
	t.Helper()
	return testcmd.Install(t, filepath.Join(r.bin, name), mode, data...)
}

func (r repository) path(rel string) string { return filepath.Join(r.dir, filepath.FromSlash(rel)) }

func (r repository) runner() Runner { return Runner{Dir: r.dir, Timeout: time.Minute} }

func TestRunPasses(t *testing.T) {
	repo := newRepository(t)
	program := repo.program(t, "check", "emit", "all good\n", "warning\n", "0")
	res := repo.runner().Run(context.Background(), []string{program, "--flag"})
	if res.Outcome != Passed || !res.Passed() || res.ExitCode != 0 || res.Err() != nil {
		t.Fatalf("result = %+v, err %v, want a pass", res, res.Err())
	}
	if !strings.Contains(res.Output, "all good") || !strings.Contains(res.Output, "warning") || res.OmittedBytes != 0 {
		t.Errorf("output = %q, omitted %d, want stdout and stderr in full", res.Output, res.OmittedBytes)
	}
	if !slices.Equal(res.Args, []string{program, "--flag"}) || res.FinishedAt.Before(res.StartedAt) || res.Changed != nil {
		t.Errorf("result = %+v", res)
	}
}

func TestRunFails(t *testing.T) {
	repo := newRepository(t)
	program := repo.program(t, "check", "emit", "", "boom\n", "3")
	res := repo.runner().Run(context.Background(), []string{program})
	err := res.Err()
	if res.Outcome != Failed || res.Passed() || res.ExitCode != 3 || res.Cause != nil {
		t.Fatalf("result = %+v, want a failure with exit code 3", res)
	}
	if !errors.Is(err, ErrFailed) || errors.Is(err, ErrTimedOut) || errors.Is(err, ErrCanceled) || !strings.Contains(err.Error(), "exit code 3") {
		t.Errorf("err = %v, want ErrFailed with the exit code", err)
	}
	if res.Output != "boom\n" {
		t.Errorf("output = %q, want the error output", res.Output)
	}
}

func TestRunFailsWhenTheProgramCannotStart(t *testing.T) {
	repo := newRepository(t)
	res := repo.runner().Run(context.Background(), []string{filepath.Join(repo.bin, "missing")})
	if res.Outcome != Failed || res.ExitCode != -1 || res.Cause == nil || res.Passed() {
		t.Fatalf("result = %+v, want a failure to start", res)
	}
	if err := res.Err(); err == nil || !strings.Contains(err.Error(), "start") {
		t.Errorf("err = %v, want the start failure", err)
	}
}

func TestRunFailsWhenADescendantKeepsTheOutputOpen(t *testing.T) {
	repo := newRepository(t)
	heartbeat := filepath.Join(t.TempDir(), "heartbeat")
	program := repo.program(t, "check", "leave-output-open", heartbeat)
	runner := Runner{Dir: repo.dir, Timeout: time.Minute, WaitDelay: 100 * time.Millisecond}
	res := runner.Run(context.Background(), []string{program})
	err := res.Err()
	if res.Outcome != Failed || res.Passed() || res.ExitCode != 0 || !errors.Is(res.Cause, exec.ErrWaitDelay) {
		t.Fatalf("result = %+v, want a failure after a clean exit", res)
	}
	if !errors.Is(err, exec.ErrWaitDelay) || errors.Is(err, ErrFailed) || !strings.Contains(err.Error(), "wait for") {
		t.Errorf("err = %v, want the wait failure", err)
	}
	testcmd.AssertHeartbeatStopped(t, heartbeat)
}

func TestRunStopsEveryDescendantWhenOneKeepsTheOutputOpen(t *testing.T) {
	repo := newRepository(t)
	dir := t.TempDir()
	holder, orphan := filepath.Join(dir, "holder"), filepath.Join(dir, "orphan")
	program := repo.program(t, "check", "leave-output-open", holder, orphan)
	runner := Runner{Dir: repo.dir, Timeout: time.Minute, WaitDelay: 100 * time.Millisecond}
	res := runner.Run(context.Background(), []string{program})
	if res.Outcome != Failed || res.ExitCode != 0 || !errors.Is(res.Cause, exec.ErrWaitDelay) {
		t.Fatalf("result = %+v, want a failure after a clean exit", res)
	}
	testcmd.AssertHeartbeatStopped(t, holder)
	testcmd.AssertHeartbeatStopped(t, orphan)
}

func TestErrReportsCancellationWithoutACause(t *testing.T) {
	err := Result{Args: []string{"check"}, Outcome: Canceled}.Err()
	if !errors.Is(err, ErrCanceled) || err.Error() != "check: "+ErrCanceled.Error() {
		t.Errorf("err = %v, want only ErrCanceled", err)
	}
}

func TestRunRefusesAnEmptyCommand(t *testing.T) {
	repo := newRepository(t)
	for _, args := range [][]string{nil, {""}} {
		if res := repo.runner().Run(context.Background(), args); res.Outcome != Failed || res.Err() == nil {
			t.Errorf("Run(%q) = %+v, want a failure", args, res)
		}
	}
}

func TestRunTimesOutAndStopsTheProcessGroup(t *testing.T) {
	repo := newRepository(t)
	heartbeat := filepath.Join(t.TempDir(), "heartbeat")
	program := repo.program(t, "check", "parent-of-heartbeat", heartbeat)
	for timeout := time.Second; !testcmd.Exists(heartbeat); timeout *= 4 {
		if timeout > time.Minute {
			t.Fatal("the child process did not start before the time limit")
		}
		res := Runner{Dir: repo.dir, Timeout: timeout}.Run(context.Background(), []string{program})
		err := res.Err()
		if res.Outcome != TimedOut || res.Passed() || !errors.Is(err, ErrTimedOut) || errors.Is(err, ErrCanceled) || errors.Is(err, ErrFailed) {
			t.Fatalf("result = %+v, err %v, want a timeout", res, err)
		}
		if res.Timeout != timeout || !strings.Contains(err.Error(), timeout.String()) {
			t.Fatalf("timeout = %s, err %v, want %s", res.Timeout, err, timeout)
		}
	}
	testcmd.AssertHeartbeatStopped(t, heartbeat)
}

func TestRunCancellationStopsTheProcessGroup(t *testing.T) {
	repo := newRepository(t)
	heartbeat := filepath.Join(t.TempDir(), "heartbeat")
	program := repo.program(t, "check", "parent-of-heartbeat", heartbeat)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan Result, 1)
	go func() { done <- Runner{Dir: repo.dir, Timeout: time.Hour}.Run(ctx, []string{program}) }()
	testcmd.AwaitHeartbeat(t, heartbeat)
	cancel()
	res := <-done
	err := res.Err()
	if res.Outcome != Canceled || res.Passed() || res.Changed != nil {
		t.Fatalf("result = %+v, want a cancellation", res)
	}
	if !errors.Is(err, ErrCanceled) || !errors.Is(err, context.Canceled) || errors.Is(err, ErrTimedOut) || errors.Is(err, ErrFailed) {
		t.Errorf("err = %v, want ErrCanceled and context.Canceled", err)
	}
	testcmd.AssertHeartbeatStopped(t, heartbeat)
}

func TestRunDoesNotStartAfterCancellation(t *testing.T) {
	repo := newRepository(t)
	marker := filepath.Join(t.TempDir(), "started")
	program := repo.program(t, "check", "write", marker, "", "0")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	res := repo.runner().Run(ctx, []string{program})
	if res.Outcome != Canceled || !errors.Is(res.Err(), context.Canceled) {
		t.Fatalf("result = %+v, want a cancellation", res)
	}
	if testcmd.Exists(marker) {
		t.Error("the program started after cancellation")
	}
}

func TestRunKeepsTheEndOfLongOutput(t *testing.T) {
	repo := newRepository(t)
	const limit, count = 100, 1000
	program := repo.program(t, "check", "flood", "x", strconv.Itoa(count))
	res := Runner{Dir: repo.dir, Timeout: time.Minute, OutputLimit: limit}.Run(context.Background(), []string{program})
	if !res.Passed() {
		t.Fatalf("result = %+v, want a pass", res)
	}
	if len(res.Output) != limit || !strings.HasSuffix(res.Output, "END") || res.OmittedBytes != count+3-limit {
		t.Errorf("output = %q (%d bytes), omitted %d, want the last %d bytes", res.Output, len(res.Output), res.OmittedBytes, limit)
	}
}

func TestRunUsesTheDefaultLimits(t *testing.T) {
	repo := newRepository(t)
	program := repo.program(t, "check", "flood", "y", strconv.Itoa(DefaultOutputLimit))
	res := Runner{Dir: repo.dir}.Run(context.Background(), []string{program})
	if !res.Passed() || res.Timeout != config.DefaultCheckTimeout {
		t.Fatalf("result outcome %s, timeout %s, want a pass with the default time limit", res.Outcome, res.Timeout)
	}
	if len(res.Output) != DefaultOutputLimit || res.OmittedBytes != 3 || !strings.HasSuffix(res.Output, "END") {
		t.Errorf("output %d bytes, omitted %d, want the last %d bytes", len(res.Output), res.OmittedBytes, DefaultOutputLimit)
	}
}

func TestRunAcceptsIgnoredFiles(t *testing.T) {
	repo := newRepository(t)
	program := repo.program(t, "setup", "write",
		repo.path("node_modules/pkg/index.js"), "module.exports = 1\n",
		repo.path("build.log"), "built\n", "0")
	res := repo.runner().Run(context.Background(), []string{program})
	if !res.Passed() || res.Changed != nil || res.Err() != nil {
		t.Fatalf("result = %+v, err %v, want ignored files accepted", res, res.Err())
	}
	if !testcmd.Exists(repo.path("node_modules/pkg/index.js")) {
		t.Error("the ignored file was not left in place")
	}
}

func TestRunReportsFilesThatGitDoesNotIgnore(t *testing.T) {
	for _, code := range []string{"0", "5"} {
		t.Run("exit "+code, func(t *testing.T) {
			repo := newRepository(t)
			program := repo.program(t, "setup", "write",
				repo.path("node_modules/pkg/index.js"), "ignored\n",
				repo.path("generated/new file.txt"), "new\n",
				repo.path("tracked.txt"), "changed\n", code)
			res := repo.runner().Run(context.Background(), []string{program})
			want := []string{"generated/new file.txt", "tracked.txt"}
			if !slices.Equal(res.Changed, want) || res.Passed() {
				t.Fatalf("changed = %q, want %q", res.Changed, want)
			}
			err := res.Err()
			if !errors.Is(err, ErrUnignoredChanges) || !strings.Contains(err.Error(), `"generated/new file.txt", "tracked.txt"`) {
				t.Errorf("err = %v, want the paths named", err)
			}
		})
	}
}

func TestRunReportsAPathChangedOnTimeout(t *testing.T) {
	repo := newRepository(t)
	written := repo.path("partial.out")
	program := repo.program(t, "check", "write-and-wait", written)
	var res Result
	for timeout := time.Second; !testcmd.Exists(written); timeout *= 4 {
		if timeout > time.Minute {
			t.Fatal("the program did not write its file before the time limit")
		}
		res = Runner{Dir: repo.dir, Timeout: timeout}.Run(context.Background(), []string{program})
		if res.Outcome != TimedOut {
			t.Fatalf("outcome = %s, want a timeout", res.Outcome)
		}
	}
	if !slices.Equal(res.Changed, []string{"partial.out"}) || !errors.Is(res.Err(), ErrUnignoredChanges) {
		t.Errorf("changed = %q, err %v, want the written file reported", res.Changed, res.Err())
	}
}

func TestRunComparesWithTheStateBeforeTheCommand(t *testing.T) {
	repo := newRepository(t)
	gittest.WriteFile(t, repo.dir, "kept.txt", "before\n")
	gittest.WriteFile(t, repo.dir, "removed.txt", "before\n")
	program := repo.program(t, "check", "remove", repo.path("removed.txt"))
	res := repo.runner().Run(context.Background(), []string{program})
	if !slices.Equal(res.Changed, []string{"removed.txt"}) {
		t.Fatalf("changed = %q, want only the removed file", res.Changed)
	}
}

func TestRunFailsOutsideARepository(t *testing.T) {
	gittest.Isolate(t)
	dir := t.TempDir()
	t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(dir))
	program := testcmd.Install(t, filepath.Join(t.TempDir(), "check"), "emit", "", "", "0")
	res := Runner{Dir: dir, Timeout: time.Minute}.Run(context.Background(), []string{program})
	if res.Outcome != Failed || res.Cause == nil || res.Passed() || res.ExitCode != -1 {
		t.Fatalf("result = %+v, want a failure before the command", res)
	}
	if err := res.Err(); err == nil || !strings.Contains(err.Error(), "worktree status before") {
		t.Errorf("err = %v, want the status failure", err)
	}
}

func TestParseStatus(t *testing.T) {
	raw := "1 .M N... 100644 100644 100644 abc abc a file.txt\x00" +
		"u UU N... 100644 100644 100644 100644 a b c conflict.txt\x00" +
		"? new dir/x.txt\x00"
	got, err := parseStatus(raw)
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for path := range got {
		paths = append(paths, path)
	}
	slices.Sort(paths)
	if want := []string{"a file.txt", "conflict.txt", "new dir/x.txt"}; !slices.Equal(paths, want) {
		t.Errorf("paths = %q, want %q", paths, want)
	}
	for _, bad := range []string{"# branch.oid abc\x00", "1 .M N...\x00", "? \x00", "2 R. N... 100644 100644 100644 a b R100 new\x00old\x00"} {
		if _, err := parseStatus(bad); err == nil {
			t.Errorf("parseStatus(%q) accepted the entry", bad)
		}
	}
}

func TestTailBufferKeepsWholeRunes(t *testing.T) {
	b := newTailBuffer(3)
	_, _ = b.Write([]byte("ab"))
	_, _ = b.Write([]byte("cé"))
	_, _ = b.Write([]byte("ü"))
	got, omitted := b.tail()
	if got != "ü" || omitted != 5 {
		t.Errorf("tail = %q, omitted %d, want %q and 5", got, omitted, "ü")
	}
	b = newTailBuffer(3)
	_, _ = b.Write([]byte("abc"))
	if got, omitted := b.tail(); got != "abc" || omitted != 0 {
		t.Errorf("tail = %q, omitted %d, want everything", got, omitted)
	}
}
