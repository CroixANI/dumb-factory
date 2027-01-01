package hostcmd

import (
	"context"
	"errors"
	"io"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"dumb-factory/internal/testcmd"
)

func TestRunProcessGroupIgnoresTerminalInterrupt(t *testing.T) {
	testcmd.InForegroundGroup(t, func(interrupt func()) {
		dir := t.TempDir()
		ready, release := filepath.Join(dir, "ready"), filepath.Join(dir, "release")
		program := testcmd.Install(t, filepath.Join(dir, "program"), "await-release", ready, release)
		type result struct {
			out string
			err error
		}
		done := make(chan result, 1)
		go func() {
			out, err := Run(context.Background(), Options{Timeout: time.Minute}, program)
			done <- result{out, err}
		}()
		testcmd.AwaitFile(t, ready)
		interrupt()
		testcmd.Write(release, "")
		if got := <-done; got.err != nil || got.out != "released" {
			t.Fatalf("command = %q, %v, want it to finish after the interrupt", got.out, got.err)
		}
	})
}

func TestRunProcessGroupEndsOnCancellation(t *testing.T) {
	dir := t.TempDir()
	heartbeat := filepath.Join(dir, "heartbeat")
	program := testcmd.Install(t, filepath.Join(dir, "program"), "parent-of-heartbeat", heartbeat)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := Run(ctx, Options{Timeout: time.Hour}, program)
		done <- err
	}()
	testcmd.AwaitHeartbeat(t, heartbeat)
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) || errors.Is(err, ErrTimeout) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	testcmd.AssertHeartbeatStopped(t, heartbeat)
}

func TestRunProcessGroupEndsOnTimeout(t *testing.T) {
	dir := t.TempDir()
	heartbeat := filepath.Join(dir, "heartbeat")
	program := testcmd.Install(t, filepath.Join(dir, "program"), "parent-of-heartbeat", heartbeat)
	for timeout := time.Second; !testcmd.Exists(heartbeat); timeout *= 4 {
		if timeout > time.Minute {
			t.Fatal("the child process did not start before the timeout")
		}
		if _, err := Run(context.Background(), Options{Timeout: timeout}, program); !errors.Is(err, ErrTimeout) {
			t.Fatalf("err = %v, want ErrTimeout", err)
		}
	}
	testcmd.AssertHeartbeatStopped(t, heartbeat)
}

func TestStopEndsADescendantThatOutlivesTheParent(t *testing.T) {
	dir := t.TempDir()
	heartbeat := filepath.Join(dir, "heartbeat")
	program := testcmd.Install(t, filepath.Join(dir, "program"), "orphan-heartbeat", heartbeat)
	tree := NewProcessTree(exec.Command(program))
	if err := tree.Start(); err != nil {
		t.Fatal(err)
	}
	defer tree.Close()
	if err := tree.Command().Wait(); err != nil {
		t.Fatalf("parent: %v", err)
	}
	testcmd.AwaitHeartbeat(t, heartbeat)
	if err := tree.Stop(10 * time.Second); err != nil {
		t.Fatalf("Stop = %v, want verified termination", err)
	}
	testcmd.AssertHeartbeatStopped(t, heartbeat)
	if err := tree.Stop(time.Second); err != nil {
		t.Errorf("repeated Stop = %v, want no survivors", err)
	}
}

func TestConverseProcessGroupEndsOnCancellation(t *testing.T) {
	dir := t.TempDir()
	heartbeat := filepath.Join(dir, "heartbeat")
	program := testcmd.Install(t, filepath.Join(dir, "program"), "parent-of-heartbeat", heartbeat)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	err := Converse(ctx, Options{Timeout: time.Hour}, func(_ io.Writer, out io.Reader) error {
		testcmd.AwaitHeartbeat(t, heartbeat)
		cancel()
		_, err := io.Copy(io.Discard, out)
		return err
	}, program)
	if !errors.Is(err, context.Canceled) && err != nil {
		t.Fatalf("err = %v", err)
	}
	testcmd.AssertHeartbeatStopped(t, heartbeat)
}
