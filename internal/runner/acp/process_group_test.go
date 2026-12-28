package acp

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"dumb-factory/internal/testcmd"
)

func TestSessionProcessGroupIgnoresTerminalInterrupt(t *testing.T) {
	testcmd.InForegroundGroup(t, func(interrupt func()) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		s, cmd, err := openTestSession(ctx, t, "release", &Report{})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = s.close() }()
		done := make(chan error, 1)
		go func() { done <- s.prompt(ctx, "1", nil, &Report{}) }()
		testcmd.AwaitFile(t, filepath.Join(cmd.Dir, "prompt"))
		interrupt()
		testcmd.Write(filepath.Join(cmd.Dir, "release"), "")
		if err := <-done; err != nil {
			t.Fatalf("prompt = %v, want the agent to finish after the interrupt", err)
		}
		if err := s.close(); err != nil {
			t.Fatalf("close = %v", err)
		}
	})
}

func TestSessionProcessGroupEndsOnCancellation(t *testing.T) {
	for _, mode := range []string{"wait-heartbeat", "stubborn-heartbeat"} {
		t.Run(mode, func(t *testing.T) {
			owner, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			s, cmd, err := openTestSession(owner, t, mode, &Report{})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = s.close() }()
			turn, finish := context.WithCancel(owner)
			defer finish()
			done := make(chan error, 1)
			go func() { done <- s.prompt(turn, "1", nil, &Report{}) }()
			heartbeat := filepath.Join(cmd.Dir, "heartbeat")
			testcmd.AwaitHeartbeat(t, heartbeat)
			finish()
			if err := <-done; !errors.Is(err, context.Canceled) {
				t.Fatalf("prompt = %v, want context.Canceled", err)
			}
			if cmd.ProcessState == nil {
				t.Fatal("the agent was not reaped")
			}
			testcmd.AssertHeartbeatStopped(t, heartbeat)
		})
	}
}
