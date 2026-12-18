package main

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"dumb-factory/internal/factory"
	"dumb-factory/internal/github"
)

// syncBuffer is a goroutine-safe log sink.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) lines() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return strings.Split(strings.TrimSpace(b.buf.String()), "\n")
}

func capturePool(p *factory.Pool) (*syncBuffer, *slog.Logger) {
	buf := &syncBuffer{}
	logger := slog.New(slog.NewTextHandler(buf, nil))
	p.Logger = logger
	return buf, logger
}

// indexOf returns the index of the first line containing s, or -1.
func indexOf(lines []string, s string) int {
	for i, l := range lines {
		if strings.Contains(l, s) {
			return i
		}
	}
	return -1
}

// TestOnceExitLoggedAfterIdle checks that under --once the exit message is
// logged exactly once, after idle reconciliation, as the last pool message.
func TestOnceExitLoggedAfterIdle(t *testing.T) {
	for name, issues := range map[string][]int{"no issues": nil, "after batch": {1}} {
		t.Run(name, func(t *testing.T) {
			gh := &fakeGitHub{issues: issues}
			p := newTestPool(gh, 2, true, func(context.Context, int, github.Issue) factory.WorkResult { return factory.WorkMerged })
			p.Poll = time.Hour
			buf, logger := capturePool(p)
			p.OnIdle = func(context.Context) factory.IdleResult {
				logger.Info("idle-marker")
				return factory.IdleResult{}
			}
			var logged bool
			done := make(chan struct{})
			go func() {
				res := p.Run(context.Background())
				logged = res.Report != nil
				if logged {
					logOnceReport(logger, res.Report)
				}
				close(done)
			}()
			waitDone(t, done)

			if !logged {
				t.Error("run reported no exit message logged")
			}
			lines := buf.lines()
			idle := indexOf(lines, "idle-marker")
			exit := indexOf(lines, onceExitMessage)
			if idle < 0 || exit < 0 || exit < idle || exit != len(lines)-1 {
				t.Fatalf("idle=%d exit=%d; want exit as last line after idle:\n%s", idle, exit, strings.Join(lines, "\n"))
			}
			for i, l := range lines[:idle] {
				if strings.Contains(l, "exiting") {
					t.Errorf("line %d announces exit before idle: %s", i, l)
				}
			}
			if n := strings.Count(strings.Join(lines, "\n"), "exiting"); n != 1 {
				t.Errorf("exit announced %d times, want 1", n)
			}
		})
	}
}
