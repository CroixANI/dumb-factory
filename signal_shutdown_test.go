package main

import (
	"context"
	"errors"
	"testing"

	"dumb-factory/internal/shutdown"
)

func TestFirstSignalStillCancelsExecution(t *testing.T) {
	signals, signal := context.WithCancel(context.Background())
	defer signal()
	c := signalShutdown(signals)
	turn := c.Execution()
	if err := shutdown.Admit(turn); err != nil {
		t.Fatal(err)
	}
	signal()
	if !errors.Is(turn.Err(), context.Canceled) || c.Scheduling().Err() == nil {
		t.Fatalf("first signal left work running: turn = %v, scheduling = %v", turn.Err(), c.Scheduling().Err())
	}
	if !c.Stopping() {
		t.Fatal("first signal did not close admission")
	}
	if err := shutdown.Admit(c.Execution()); !shutdown.IsStopped(err) {
		t.Fatalf("admission after the first signal = %v, want stopped by shutdown", err)
	}
}
