package main

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"strings"
	"syscall"
	"testing"

	"dumb-factory/internal/shutdown"
)

func startSignalForwarding(t *testing.T) (*shutdown.Controller, chan<- os.Signal, *syncBuffer) {
	t.Helper()
	var logs syncBuffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	c := shutdown.New(context.Background())
	signals := make(chan os.Signal)
	done := make(chan struct{})
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		forwardSignals(c, logger, signals, done)
	}()
	t.Cleanup(func() {
		close(done)
		<-stopped
	})
	return c, signals, &logs
}

func TestFirstSignalDrainsAndSecondForces(t *testing.T) {
	for _, first := range []os.Signal{os.Interrupt, syscall.SIGTERM} {
		t.Run(first.String(), func(t *testing.T) {
			c, signals, logs := startSignalForwarding(t)
			turn := c.Execution()
			if err := shutdown.Admit(turn); err != nil {
				t.Fatal(err)
			}
			signals <- first
			waitDone(t, c.Scheduling().Done())
			if turn.Err() != nil {
				t.Fatalf("first signal canceled an admitted turn: %v", turn.Err())
			}
			if !c.Stopping() || shutdown.Forced(turn) {
				t.Fatal("first signal did not close admission or forced the stop")
			}
			if err := shutdown.Admit(c.Execution()); !shutdown.IsStopped(err) {
				t.Fatalf("admission after the first signal = %v, want stopped by shutdown", err)
			}
			if stoppedExitCode(turn) != exitOK {
				t.Fatal("drain without failure does not exit 0")
			}

			signals <- syscall.SIGTERM
			waitDone(t, turn.Done())
			if !errors.Is(turn.Err(), context.Canceled) || !shutdown.Forced(turn) {
				t.Fatalf("second signal left the turn running: %v", turn.Err())
			}
			if stoppedExitCode(turn) != exitFailure {
				t.Fatal("second signal does not exit 1")
			}
			out := logText(logs)
			if !strings.Contains(out, shutdownRequestedMessage) ||
				!strings.Contains(out, shutdownForcedMessage) {
				t.Fatalf("missing shutdown messages:\n%s", out)
			}
		})
	}
}
