package hostcmd

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/testcmd"
)

const (
	helperEnv   = "HOSTCMD_TEST_HELPER"
	finishedEnv = "HOSTCMD_TEST_FINISHED"
	releaseEnv  = "HOSTCMD_TEST_RELEASE"
	releasedEnv = "HOSTCMD_TEST_RELEASED"

	holderLifetime = time.Minute
)

func TestMain(m *testing.M) {
	testcmd.Dispatch(runFixture)
	switch os.Getenv(helperEnv) {
	case "":
		os.Exit(m.Run())
	case "echo":
		fmt.Println("  hello host  ")
		os.Exit(0)
	case "fail":
		fmt.Fprintln(os.Stderr, "  boom  ")
		os.Exit(3)
	case "stall":
		time.Sleep(time.Minute)
		os.Exit(0)
	case "orphan":
		time.Sleep(3 * time.Second)
		os.Exit(0)
	case "stall-with-child":
		child := exec.Command(os.Args[0])
		child.Env = append(os.Environ(), helperEnv+"=orphan")
		child.Stdout = os.Stdout
		child.Stderr = os.Stderr
		if err := child.Start(); err != nil {
			os.Exit(4)
		}
		time.Sleep(time.Minute)
		os.Exit(0)
	case "answer":
		line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
		fmt.Print("answer to ", line)
		_, _ = io.Copy(io.Discard, os.Stdin)
		if err := os.WriteFile(os.Getenv(finishedEnv), nil, 0o600); err != nil {
			os.Exit(4)
		}
		os.Exit(3)
	case "holder":
		holdUntilReleased(os.Getenv(releaseEnv), os.Getenv(releasedEnv))
	case "flood":
		for {
			if _, err := fmt.Println(strings.Repeat("x", 1000)); err != nil {
				os.Exit(3)
			}
		}
	}
	runLockHelper(os.Getenv(helperEnv))
	os.Exit(5)
}

func runFixture(c testcmd.Command) int {
	switch c.Mode {
	case "parent-of-heartbeat":
		c.StartHeartbeat(c.Data[0])
		time.Sleep(holderLifetime)
		return 0
	case "orphan-heartbeat":
		c.StartHeartbeat(c.Data[0])
		return 0
	case "await-release":
		testcmd.Write(c.Data[0], "")
		for deadline := time.Now().Add(holderLifetime); !testcmd.Exists(c.Data[1]); time.Sleep(time.Millisecond) {
			if time.Now().After(deadline) {
				return 4
			}
		}
		fmt.Println("released")
		return 0
	case "locale":
		fmt.Println(os.Getenv("LC_ALL"))
		return 0
	}
	return startHolder(c)
}

func startHolder(c testcmd.Command) int {
	holder := exec.Command(c.Data[0])
	holder.Env = append(os.Environ(), helperEnv+"=holder")
	holder.Stderr = os.Stderr
	testcmd.Must(detach(holder))
	testcmd.Must(holder.Start())
	fmt.Fprintln(os.Stderr, "boom")
	fmt.Println("ready")
	return 0
}

func holdUntilReleased(release, released string) {
	for deadline := time.Now().Add(holderLifetime); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		if testcmd.Exists(release) {
			testcmd.Write(released, "")
			os.Exit(0)
		}
	}
	os.Exit(4)
}

func helperOpts(mode string, timeout time.Duration) Options {
	return Options{
		Env:       append(os.Environ(), helperEnv+"="+mode),
		Timeout:   timeout,
		WaitDelay: 100 * time.Millisecond,
	}
}

func TestRunReturnsTrimmedStdout(t *testing.T) {
	out, err := Run(context.Background(), helperOpts("echo", time.Minute), os.Args[0])
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if out != "hello host" {
		t.Errorf("out = %q, want %q", out, "hello host")
	}
}

func TestRunIncludesStderrOnFailure(t *testing.T) {
	_, err := Run(context.Background(), helperOpts("fail", time.Minute), os.Args[0])
	if err == nil {
		t.Fatal("expected error")
	}
	var ee *exec.ExitError
	if !errors.As(err, &ee) || ee.ExitCode() != 3 {
		t.Errorf("error does not wrap exit status 3: %v", err)
	}
	if !strings.HasSuffix(err.Error(), ": boom") {
		t.Errorf("error lacks trimmed stderr: %q", err)
	}
	if errors.Is(err, ErrTimeout) || errors.Is(err, context.Canceled) {
		t.Errorf("plain failure reported as timeout or cancellation: %v", err)
	}
}

func TestRunStalledCommandTimesOut(t *testing.T) {
	start := time.Now()
	_, err := Run(context.Background(), helperOpts("stall", 200*time.Millisecond), os.Args[0])
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Fatalf("stalled command took %s", elapsed)
	}
	if !errors.Is(err, ErrTimeout) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want ErrTimeout and DeadlineExceeded", err)
	}
}

func TestRunStalledCommandHonorsCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(100*time.Millisecond, cancel)
	start := time.Now()
	_, err := Run(ctx, helperOpts("stall", time.Hour), os.Args[0])
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Fatalf("canceled command took %s", elapsed)
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if errors.Is(err, ErrTimeout) {
		t.Errorf("cancellation reported as timeout: %v", err)
	}
}

func TestRunBoundsPipeWaitAfterKill(t *testing.T) {
	start := time.Now()
	_, err := Run(context.Background(), helperOpts("stall-with-child", 300*time.Millisecond), os.Args[0])
	if elapsed := time.Since(start); elapsed > 2500*time.Millisecond {
		t.Fatalf("Run waited %s for pipes held by an orphaned child", elapsed)
	}
	if !errors.Is(err, ErrTimeout) {
		t.Fatalf("err = %v, want ErrTimeout", err)
	}
}

func TestRunRefusesCanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Run(ctx, helperOpts("echo", time.Minute), os.Args[0]); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

func TestGitTimeout(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want time.Duration
	}{
		{[]string{"fetch", "origin"}, NetworkTimeout},
		{[]string{"push", "origin"}, NetworkTimeout},
		{[]string{"-C", "checkout", "-c", "http.followRedirects=false", "fetch"}, NetworkTimeout},
		{[]string{"--no-replace-objects", "--no-lazy-fetch", "-c", "core.hooksPath=hooks", "push"}, NetworkTimeout},
		{[]string{"-C", "push", "-c", "fetch", "status"}, DefaultTimeout},
		{[]string{"--no-lazy-fetch", "-c", "core.hooksPath=push", "hook", "run", "pre-push"}, DefaultTimeout},
		{[]string{"-c", "remote.push.url=fetch", "ls-remote", "--get-url", "push"}, DefaultTimeout},
		{[]string{"status", "push", "fetch"}, DefaultTimeout},
		{[]string{"-c", "push"}, DefaultTimeout},
		{[]string{"--version", "push"}, DefaultTimeout},
		{nil, DefaultTimeout},
	} {
		if got := GitTimeout(tc.args...); got != tc.want {
			t.Errorf("GitTimeout(%q) = %s, want %s", tc.args, got, tc.want)
		}
	}
}

func TestGitFetchRunsWithUntranslatedMessages(t *testing.T) {
	bin := t.TempDir()
	testcmd.Install(t, filepath.Join(bin, "git"), "locale")
	t.Setenv("PATH", bin)
	t.Setenv("LC_ALL", "de_DE.UTF-8")
	for command, want := range map[string]string{"fetch": "C", "status": "de_DE.UTF-8"} {
		got, err := Git(context.Background(), bin, command)
		if err != nil || got != want {
			t.Errorf("git %s ran with LC_ALL = %q, %v; want %q", command, got, err, want)
		}
	}
}

func TestCleanupContextIsIndependent(t *testing.T) {
	ctx, cancel := CleanupContext()
	defer cancel()
	deadline, ok := ctx.Deadline()
	if !ok || time.Until(deadline) > CleanupTimeout {
		t.Fatalf("cleanup context deadline = %v, %v", deadline, ok)
	}
	if ctx.Err() != nil {
		t.Fatalf("cleanup context already done: %v", ctx.Err())
	}
}

func TestCommandErrorPreservesStopCause(t *testing.T) {
	failure := errors.New("process failed")
	for _, tc := range []struct {
		name               string
		stopErr            error
		wantCancel         bool
		wantLimit          bool
		wantParentDeadline bool
	}{
		{name: "failure before late cancellation"},
		{name: "command timeout before late cancellation", stopErr: ErrTimeout, wantLimit: true, wantParentDeadline: true},
		{name: "parent cancellation stops process", stopErr: context.Canceled, wantCancel: true},
		{name: "parent deadline stops process", stopErr: context.DeadlineExceeded, wantParentDeadline: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := commandError(failure, tc.stopErr, time.Second, "detail")
			if !errors.Is(err, failure) || errors.Is(err, context.Canceled) != tc.wantCancel ||
				errors.Is(err, ErrTimeout) != tc.wantLimit || errors.Is(err, context.DeadlineExceeded) != tc.wantParentDeadline {
				t.Fatalf("unexpected classification: %v", err)
			}
		})
	}
}

func TestProcessStopCauseKeepsNormalExit(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows does not distinguish killed processes with Exited")
	}
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), helperEnv+"=fail")
	if err := cmd.Run(); err == nil {
		t.Fatal("expected a failed process")
	}
	if got := processStopCause(context.Canceled, cmd.ProcessState); got != nil {
		t.Fatalf("normal exit classified as cancellation: %v", got)
	}
}

func TestRunCommandTimeoutBeforeStart(t *testing.T) {
	_, err := Run(context.Background(), helperOpts("echo", time.Nanosecond), os.Args[0])
	if !errors.Is(err, ErrTimeout) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want command timeout and deadline", err)
	}
}
