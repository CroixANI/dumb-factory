package main

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"dumb-factory/internal/factory"
	"dumb-factory/internal/github"
	"dumb-factory/internal/shutdown"
)

type drainSlot struct {
	started  chan struct{}
	release  chan struct{}
	finished chan error
}

func newDrainSlot() drainSlot {
	return drainSlot{started: make(chan struct{}), release: make(chan struct{}), finished: make(chan error, 1)}
}

func (s drainSlot) turn(ctx context.Context) factory.WorkResult {
	close(s.started)
	select {
	case <-s.release:
	case <-ctx.Done():
		s.finished <- ctx.Err()
		return factory.WorkCanceled
	}
	if ctx.Err() != nil || !shutdown.IsStopped(shutdown.Admit(ctx)) {
		s.finished <- ctx.Err()
		return factory.WorkFailed
	}
	s.finished <- nil
	return factory.WorkCanceled
}

func runDrainPool(t *testing.T, p *factory.Pool, c *shutdown.Controller) (<-chan struct{}, *factory.Result) {
	t.Helper()
	var res factory.Result
	done := make(chan struct{})
	go func() { res = p.Run(c.Execution()); close(done) }()
	return done, &res
}

func requireOnceReport(t *testing.T, p *factory.Pool, res factory.Result, code int, parts ...string) {
	t.Helper()
	if res.Report == nil {
		t.Fatal("missing --once report after a shutdown")
	}
	if got := exitCode(res); got != code {
		t.Errorf("exit code = %d, want %d", got, code)
	}
	buf, logger := capturePool(p)
	logOnceReport(logger, res.Report)
	requireCLIText(t, logText(buf), parts...)
}

func TestDrainMixedSlots(t *testing.T) {
	for _, tc := range []struct {
		name  string
		order []int
	}{
		{"coder first", []int{1, 2}},
		{"reviewer first", []int{2, 1}},
	} {
		for _, once := range []bool{true, false} {
			t.Run(tc.name+map[bool]string{true: " once", false: " continuous"}[once], func(t *testing.T) {
				c := shutdown.New(context.Background())
				defer c.Force()
				slots := map[int]drainSlot{1: newDrainSlot(), 2: newDrainSlot()}
				waiting, waitEnded := make(chan struct{}), make(chan struct{})
				gh := &fakeGitHub{issues: []int{1, 2, 3, 4}}
				var runs atomic.Int32
				p := newTestPool(gh, 3, once, func(ctx context.Context, _ int, issue github.Issue, _ func(string)) factory.WorkResult {
					runs.Add(1)
					if slot, ok := slots[issue.Number]; ok {
						return slot.turn(ctx)
					}
					if issue.Number != 3 {
						t.Errorf("issue %d dispatched during the drain", issue.Number)
						return factory.WorkFailed
					}
					close(waiting)
					<-shutdown.Done(ctx)
					close(waitEnded)
					return factory.WorkCanceled
				})
				p.Poll = time.Hour
				var idle atomic.Int32
				p.OnIdle = func(context.Context) factory.IdleResult {
					idle.Add(1)
					return factory.IdleResult{}
				}
				done, res := runDrainPool(t, p, c)
				waitDone(t, slots[1].started)
				waitDone(t, slots[2].started)
				waitDone(t, waiting)
				c.Stop()
				waitDone(t, waitEnded)
				for _, issue := range tc.order {
					select {
					case <-done:
						t.Fatal("the pool returned before the admitted turns finished")
					default:
					}
					close(slots[issue].release)
					if err := <-slots[issue].finished; err != nil {
						t.Fatalf("issue %d lost its execution context during the drain: %v", issue, err)
					}
				}
				waitDone(t, done)
				if got := runs.Load(); got != 3 {
					t.Errorf("worker runs = %d, want 3", got)
				}
				if fetches, _, _ := gh.snapshot(); fetches != 1 {
					t.Errorf("issue discovery ran %d times, want once", fetches)
				}
				if idle.Load() != 0 {
					t.Error("idle work ran after the first signal")
				}
				if !once {
					if res.Report != nil || res.Failed {
						t.Errorf("continuous result = %+v, want no report and no failure", res)
					}
					return
				}
				requireOnceReport(t, p, *res, exitOK,
					"dispatched=3 succeeded=0 failed=0 stopped=3 shutdown=drained", "exit_code=0")
			})
		}
	}
}

func TestDrainSecondSignalStopsAllAgents(t *testing.T) {
	c := shutdown.New(context.Background())
	slots := map[int]drainSlot{1: newDrainSlot(), 2: newDrainSlot()}
	p := newTestPool(&fakeGitHub{issues: []int{1, 2}}, 2, true, func(ctx context.Context, _ int, issue github.Issue, _ func(string)) factory.WorkResult {
		return slots[issue.Number].turn(ctx)
	})
	done, res := runDrainPool(t, p, c)
	waitDone(t, slots[1].started)
	waitDone(t, slots[2].started)
	c.Stop()
	c.Force()
	for issue, slot := range slots {
		if err := <-slot.finished; err == nil {
			t.Errorf("issue %d kept running after the second signal", issue)
		}
	}
	waitDone(t, done)
	requireOnceReport(t, p, *res, exitFailure, "stopped=2 shutdown=forced", "exit_code=1", "level=ERROR")
}

func TestDrainBeforeOrDuringScheduling(t *testing.T) {
	for _, tc := range []struct {
		name  string
		stage string
		once  bool
	}{
		{"startup once", "startup", true},
		{"startup continuous", "startup", false},
		{"claims once", "claims", true},
		{"issues once", "issues", true},
		{"issues continuous", "issues", false},
		{"idle once", "idle", true},
		{"idle continuous", "idle", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := shutdown.New(context.Background())
			defer c.Force()
			gh := &fakeGitHub{}
			if tc.stage != "idle" {
				gh.issues = []int{1}
			}
			p := newTestPool(gh, 1, tc.once, func(context.Context, int, github.Issue, func(string)) factory.WorkResult {
				t.Error("worker dispatched after the first signal")
				return factory.WorkFailed
			})
			p.Poll = time.Hour
			entered := make(chan struct{})
			block := func(ctx context.Context, stage string) error {
				if tc.stage != stage {
					return nil
				}
				close(entered)
				<-ctx.Done()
				return ctx.Err()
			}
			p.FetchClaims = func(ctx context.Context) ([]github.OpenPRClaim, error) {
				if err := block(ctx, "claims"); err != nil {
					return nil, err
				}
				return gh.fetchClaims(ctx)
			}
			p.FetchIssues = func(ctx context.Context, exclude map[int]bool, limit int) ([]github.Issue, error) {
				if err := block(ctx, "issues"); err != nil {
					return nil, err
				}
				return gh.fetchIssues(ctx, exclude, limit)
			}
			var later atomic.Int32
			p.OnIdle = factory.CombineIdle(
				func(ctx context.Context) factory.IdleResult {
					if tc.stage != "idle" {
						t.Error("idle work ran after the first signal")
						return factory.IdleResult{}
					}
					close(entered)
					<-shutdown.Done(ctx)
					if ctx.Err() != nil {
						t.Error("the first signal canceled an admitted idle turn")
					}
					return factory.IdleResult{}
				},
				func(context.Context) factory.IdleResult {
					later.Add(1)
					return factory.IdleResult{}
				},
			)
			if tc.stage == "startup" {
				c.Stop()
				close(entered)
			}
			buf, _ := capturePool(p)
			done, res := runDrainPool(t, p, c)
			waitDone(t, entered)
			c.Stop()
			waitDone(t, done)
			if later.Load() != 0 {
				t.Error("an idle action started after the first signal")
			}
			if _, claims, _ := gh.snapshot(); tc.stage == "startup" && claims != 0 {
				t.Errorf("discovery ran %d times after a signal during startup", claims)
			}
			if strings.Contains(logText(buf), "level=ERROR") {
				t.Errorf("a canceled scheduling step was logged as a failure:\n%s", logText(buf))
			}
			if !tc.once {
				if res.Report != nil || res.Failed {
					t.Errorf("continuous result = %+v, want no failure", res)
				}
				return
			}
			requireOnceReport(t, p, *res, exitOK, "dispatched=0", "stopped=0 shutdown=drained", "discovery_failed=false", "exit_code=0")
		})
	}
}
