package factory

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"dumb-factory/internal/github"
)

func TestPoolSettlesOutcomesAtStartupAndOnRefresh(t *testing.T) {
	gh := &fakeGitHub{}
	p := newTestPool(gh, 1, false, func(context.Context, int, github.Issue, func(string)) WorkResult {
		t.Error("worker must not run")
		return WorkMerged
	})
	p.Poll = time.Hour
	p.SettleEvery = 5 * time.Millisecond
	calls := make(chan struct{}, 16)
	var running atomic.Int32
	p.SettleOutcomes = func(context.Context) {
		running.Add(1)
		defer running.Add(-1)
		select {
		case calls <- struct{}{}:
		default:
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := runPool(ctx, t, p)
	for i := 0; i < 3; i++ {
		select {
		case <-calls:
		case <-time.After(5 * time.Second):
			t.Fatalf("settlement pass %d never ran", i+1)
		}
	}
	cancel()
	waitDone(t, done)
	if n := running.Load(); n != 0 {
		t.Errorf("%d settlement passes still running after the pool returned", n)
	}
}

func TestPoolSettlementDoesNotBlockDispatch(t *testing.T) {
	gh := &fakeGitHub{issues: []int{4}}
	release := make(chan struct{})
	ran := make(chan struct{}, 1)
	p := newTestPool(gh, 1, true, func(context.Context, int, github.Issue, func(string)) WorkResult {
		ran <- struct{}{}
		return WorkMerged
	})
	var settled atomic.Int32
	p.SettleOutcomes = func(ctx context.Context) {
		select {
		case <-release:
		case <-ctx.Done():
		}
		settled.Add(1)
	}
	done := runPool(context.Background(), t, p)
	select {
	case <-ran:
	case <-time.After(5 * time.Second):
		t.Fatal("dispatch waited for settlement")
	}
	select {
	case <-done:
		t.Fatal("--once returned before the startup settlement finished")
	case <-time.After(20 * time.Millisecond):
	}
	close(release)
	waitDone(t, done)
	if n := settled.Load(); n != 1 {
		t.Errorf("--once settlement passes = %d, want 1", n)
	}
}

func TestPoolWithoutSettlement(t *testing.T) {
	p := &Pool{}
	stop := make(chan struct{})
	go func() {
		p.startOutcomeSettlement(context.Background())()
		close(stop)
	}()
	select {
	case <-stop:
	case <-time.After(5 * time.Second):
		t.Fatal("stopping an unconfigured settlement blocked")
	}
}
