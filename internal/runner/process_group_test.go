package runner

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"dumb-factory/internal/testcmd"
)

func TestHarnessProcessGroupIgnoresTerminalInterrupt(t *testing.T) {
	testcmd.InForegroundGroup(t, func(interrupt func()) {
		logger := slog.New(slog.NewTextHandler(io.Discard, nil))
		payloads := map[string]string{"coder": coderSuccessJSON, "reviewer": reviewApproveJSON}
		for role, payload := range payloads {
			dir := t.TempDir()
			binary := writeFakeBinary(t, dir, "fake", "await-release", payload)
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			done := make(chan error, 1)
			go func() { done <- runTestHarness(ctx, role, binary, dir, logger, nil, harnessExecution{}) }()
			testcmd.AwaitFile(t, filepath.Join(dir, "ready"))
			interrupt()
			testcmd.Write(filepath.Join(dir, "release"), "")
			err := <-done
			cancel()
			if err != nil {
				t.Fatalf("%s: err = %v, want the agent to finish after the interrupt", role, err)
			}
		}
	})
}

func TestHarnessProcessGroupEndsOnCancellation(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	for _, role := range []string{"coder", "reviewer"} {
		t.Run(role, func(t *testing.T) {
			dir := t.TempDir()
			heartbeat := filepath.Join(dir, "heartbeat")
			binary := writeFakeBinary(t, dir, "fake", "parent-of-heartbeat")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- runTestHarness(ctx, role, binary, dir, logger, nil, harnessExecution{}) }()
			testcmd.AwaitHeartbeat(t, heartbeat)
			cancel()
			select {
			case err := <-done:
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("err = %v, want context.Canceled", err)
				}
			case <-time.After(30 * time.Second):
				t.Fatal("the agent kept running after cancellation")
			}
			testcmd.AssertHeartbeatStopped(t, heartbeat)
		})
	}
}
