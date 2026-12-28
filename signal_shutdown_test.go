package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"dumb-factory/internal/shutdown"
)

func TestFirstSignalStillCancelsExecution(t *testing.T) {
	signals, signal := context.WithCancel(context.Background())
	defer signal()
	c := signalShutdown(signals)
	turn, err := shutdown.Admit(c.Execution())
	if err != nil {
		t.Fatal(err)
	}
	signal()
	if !errors.Is(turn.Err(), context.Canceled) || c.Scheduling().Err() == nil {
		t.Fatalf("first signal left work running: turn = %v, scheduling = %v", turn.Err(), c.Scheduling().Err())
	}
	if _, err := shutdown.Admit(c.Execution()); !shutdown.IsStopped(err) {
		t.Fatalf("admission after the first signal = %v, want stopped by shutdown", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for !c.Stopping() {
		if time.Now().After(deadline) {
			t.Fatal("first signal did not close admission")
		}
		time.Sleep(time.Millisecond)
	}
}
