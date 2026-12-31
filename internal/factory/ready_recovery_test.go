package factory

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"dumb-factory/internal/github"
	"dumb-factory/internal/readypr"
	"dumb-factory/internal/store"
)

func TestStartupRetriesCompleteDiscoveryBeforeDispatch(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	first, held := openPR(20, 10), openPR(21, 11)
	var listings, registrations, heldReads, observations, idle int
	p := Pool{MaxOpenIssuePRs: 3, Slots: 1, Poll: time.Millisecond, Logger: discardLogger(), Merged: map[int]int{}}
	p.FetchClaims = func(context.Context) ([]github.OpenPRClaim, error) {
		listings++
		switch listings {
		case 1:
			return []github.OpenPRClaim{first}, github.ErrIncomplete
		case 2, 3:
			return []github.OpenPRClaim{first, held}, nil
		default:
			return []github.OpenPRClaim{held}, nil
		}
	}
	var merge bool
	p.RecoverReady = func(_ context.Context, pr github.OpenPRClaim) (*readypr.Recovered, error) {
		if listings < 2 {
			t.Fatal("started recovery from a partial claim listing")
		}
		if pr.Number == held.Number {
			heldReads++
			if heldReads == 1 {
				return nil, github.ErrIncomplete
			}
			return nil, nil
		}
		registrations++
		return &readypr.Recovered{
			Issue: github.Issue{Number: 10, ReopenCount: 3},
			Monitor: &testReadyMonitor{
				observe: func(context.Context) readypr.Observation {
					observations++
					if merge {
						return readypr.Observation{Terminal: readypr.Merged}
					}
					return readypr.Observation{After: time.Millisecond}
				},
				finish: func(o readypr.Outcome) {
					if o != readypr.Merged {
						t.Errorf("recovered PR finished with %s", o)
					}
				},
			},
		}, nil
	}
	p.FetchIssues = func(_ context.Context, exclude map[int]bool, _ int) ([]github.Issue, error) {
		if heldReads != 2 || !exclude[11] || observations == 0 {
			t.Fatalf("premature selection with %v after %d eligibility reads and %d observations", exclude, heldReads, observations)
		}
		if _, merged := p.Merged[10]; !merged && !exclude[10] {
			t.Fatal("listing omission lost a recovered claim")
		}
		merge = true
		return nil, nil
	}
	p.OnIdle = func(context.Context) IdleResult {
		if p.Merged[10] != 3 {
			t.Fatalf("idle before the recovered run drained: %v", p.Merged)
		}
		idle++
		cancel()
		return IdleResult{}
	}
	p.Run(ctx)
	if registrations != 1 || idle != 1 {
		t.Fatalf("registrations = %d, idle calls = %d", registrations, idle)
	}
}

func TestIdleCheckExcludesConcurrentIdleAndResume(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	p := Pool{OnIdle: func(context.Context) IdleResult {
		if calls.Add(1) == 1 {
			close(entered)
			<-release
		}
		return IdleResult{Changed: true}
	}}
	slots := newSlotClaims(1)
	run := poolRun{claims: slots}
	first := make(chan IdleResult, 1)
	go func() { first <- p.idle(context.Background(), context.Background(), &run, discardLogger(), time.Now) }()
	waitDone(t, entered)
	second := p.idle(context.Background(), context.Background(), &run, discardLogger(), time.Now)
	admitted := slots.canResume()
	close(release)
	if !(<-first).Changed || second.Changed || admitted || calls.Load() != 1 || !slots.canResume() {
		t.Fatal("concurrent idle check or resume crossed the idle boundary")
	}
}

func TestShutdownCancelsRecoveredWatchAndDrainsWorker(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	reading, working := make(chan struct{}), make(chan struct{})
	released, cleanup := make(chan struct{}), make(chan struct{})
	finishCleanup := sync.OnceFunc(func() { close(cleanup) })
	defer finishCleanup()
	pr := openPR(20, 10)
	p := newTestPool(&fakeGitHub{claims: []github.OpenPRClaim{pr}, issues: []int{12}}, 1, false,
		func(ctx context.Context, _ int, _ github.Issue, _ func(string)) WorkResult {
			close(working)
			<-ctx.Done()
			<-cleanup
			return WorkCanceled
		})
	p.MaxOpenIssuePRs = 2
	p.RecoverReady = func(context.Context, github.OpenPRClaim) (*readypr.Recovered, error) {
		return &readypr.Recovered{Issue: github.Issue{Number: 10}, Monitor: &testReadyMonitor{
			observe: func(ctx context.Context) readypr.Observation {
				select {
				case <-working:
					close(reading)
					<-ctx.Done()
					return readypr.Observation{Repair: readypr.Repair{Head: "late", Conflict: true}}
				default:
					return readypr.Observation{After: time.Millisecond}
				}
			},
			finish: func(outcome readypr.Outcome) {
				if outcome != readypr.Canceled {
					t.Errorf("watcher ended with %s", outcome)
				}
				close(released)
			},
		}}, nil
	}
	done := runPool(ctx, t, p)
	waitDone(t, reading)
	cancel()
	waitDone(t, released)
	select {
	case <-done:
		t.Fatal("returned before worker cleanup")
	default:
	}
	finishCleanup()
	waitDone(t, done)
}

func TestCancellationDuringStartupWhileProviderPaused(t *testing.T) {
	f := newResumePoolTest(t, 1)
	p := f.p
	p.MaxOpenIssuePRs = 2
	p.Gate = newFakeGate(false)
	pr := openPR(20, 10)
	p.FetchClaims = func(context.Context) ([]github.OpenPRClaim, error) { return []github.OpenPRClaim{pr}, nil }
	reading := make(chan struct{})
	finished := make(chan readypr.Outcome, 1)
	p.RecoverReady = func(ctx context.Context, _ github.OpenPRClaim) (*readypr.Recovered, error) {
		close(reading)
		<-ctx.Done()
		return &readypr.Recovered{Issue: github.Issue{Number: 10}, Monitor: &testReadyMonitor{
			finish: func(o readypr.Outcome) { finished <- o },
		}}, nil
	}
	p.FetchIssues = func(context.Context, map[int]bool, int) ([]github.Issue, error) {
		t.Error("selected issues during startup")
		return nil, nil
	}
	p.OnIdle = func(context.Context) IdleResult {
		t.Error("started idle release during recovery")
		return IdleResult{}
	}
	done := f.start(t)
	waitDone(t, reading)
	_, err := store.SubmitResume(f.ctx, f.root, "o", "r", 20, strings.Repeat("a", 40))
	if !errors.Is(err, store.ErrResumeUnavailable) {
		t.Fatalf("resume was advertised before recovery finished: %v", err)
	}
	f.stop()
	waitDone(t, done)
	select {
	case o := <-finished:
		if o != readypr.Canceled {
			t.Fatalf("late recovery outcome = %s", o)
		}
	default:
		t.Fatal("late registry acquisition survived shutdown")
	}
}
