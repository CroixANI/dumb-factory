package hostcmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// helperEnv selects a helper mode when the test binary re-executes itself.
const helperEnv = "HOSTCMD_TEST_HELPER"

func TestMain(m *testing.M) {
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
		// Briefly outlive the parent while holding its stdout and stderr.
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
	}
	os.Exit(5)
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

// TestRunBoundsPipeWaitAfterKill checks that a child process holding the
// output pipes after the command is killed cannot extend the wait beyond
// WaitDelay.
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
	cases := map[string]time.Duration{
		"fetch":  NetworkTimeout,
		"push":   NetworkTimeout,
		"status": DefaultTimeout,
		"":       DefaultTimeout,
	}
	for arg, want := range cases {
		var args []string
		if arg != "" {
			args = []string{arg, "origin"}
		}
		if got := GitTimeout(args...); got != want {
			t.Errorf("GitTimeout(%q) = %s, want %s", arg, got, want)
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
