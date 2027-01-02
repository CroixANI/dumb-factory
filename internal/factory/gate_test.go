package factory

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"dumb-factory/internal/github"
)

type fakeGate struct {
	mu        sync.Mutex
	ready     bool
	changed   chan struct{}
	next      time.Time
	exhausted []string
	checks    int
}

func newFakeGate(ready bool) *fakeGate {
	return &fakeGate{ready: ready, changed: make(chan struct{})}
}

func (g *fakeGate) DispatchReady() (bool, <-chan struct{}, time.Time) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.checks++
	return g.ready, g.changed, g.next
}

func (g *fakeGate) ExhaustedProviders() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.exhausted
}

func (g *fakeGate) resume() {
	g.mu.Lock()
	g.ready = true
	close(g.changed)
	g.changed = make(chan struct{})
	g.mu.Unlock()
}

func TestPoolGateSuspendsAndResumesDispatch(t *testing.T) {
	gh := &fakeGitHub{issues: []int{7}}
	gate := newFakeGate(false)
	started := make(chan int, 1)
	var idleCalls int
	var idleMu sync.Mutex
	p := newTestPool(gh, 1, false, func(ctx context.Context, _ int, issue github.Issue, _ func(string)) WorkResult {
		started <- issue.Number
		<-ctx.Done()
		return WorkCanceled
	})
	p.Poll = time.Millisecond
	p.Gate = gate
	p.OnIdle = func(context.Context) IdleResult {
		idleMu.Lock()
		idleCalls++
		idleMu.Unlock()
		return IdleResult{}
	}
	buf, _ := capturePool(p)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := runPool(ctx, t, p)

	time.Sleep(50 * time.Millisecond)
	if fetches, claims, _ := gh.snapshot(); fetches != 0 || claims != 0 {
		t.Fatalf("suspended pool polled GitHub: issues=%d claims=%d", fetches, claims)
	}
	idleMu.Lock()
	if idleCalls != 0 {
		t.Errorf("idle ran %d times while dispatch was suspended", idleCalls)
	}
	idleMu.Unlock()
	if !strings.Contains(logText(buf), "dispatch paused") {
		t.Errorf("pause not logged:\n%s", logText(buf))
	}

	gate.resume()
	select {
	case n := <-started:
		if n != 7 {
			t.Fatalf("dispatched #%d, want #7", n)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("dispatch did not resume after the gate changed")
	}
	cancel()
	waitDone(t, done)
	if !strings.Contains(logText(buf), "dispatch resumed") {
		t.Errorf("resume not logged:\n%s", logText(buf))
	}
}

func TestOnceReportAggregatesBatch(t *testing.T) {
	for _, tc := range []struct {
		name       string
		gh         *fakeGitHub
		result     func(github.Issue) WorkResult
		idleFail   bool
		gate       Gate
		want       Report
		wantFailed bool
	}{
		{
			name: "merged and handed off", gh: &fakeGitHub{issues: []int{1, 2}},
			result: func(i github.Issue) WorkResult {
				if i.Number == 2 {
					return WorkHandoff
				}
				return WorkMerged
			},
			want: Report{Dispatched: 2, Succeeded: 2},
		},
		{
			name: "failed and escalated", gh: &fakeGitHub{issues: []int{1, 2}},
			result: func(i github.Issue) WorkResult {
				if i.Number == 2 {
					return WorkEscalated
				}
				return WorkFailed
			},
			want: Report{Dispatched: 2, Failed: 2}, wantFailed: true,
		},
		{
			name: "idle failure", gh: &fakeGitHub{}, idleFail: true,
			want: Report{IdleFailed: true}, wantFailed: true,
		},
		{
			name: "quota exhausted", gh: &fakeGitHub{issues: []int{1}},
			result:     func(github.Issue) WorkResult { return WorkMerged },
			gate:       &fakeGate{ready: true, exhausted: []string{"claude@unknown"}},
			want:       Report{Dispatched: 1, Succeeded: 1, QuotaExhausted: []string{"claude@unknown"}},
			wantFailed: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newTestPool(tc.gh, 2, true, func(_ context.Context, _ int, issue github.Issue, _ func(string)) WorkResult {
				return tc.result(issue)
			})
			p.Poll = time.Hour
			p.Gate = tc.gate
			p.OnIdle = func(context.Context) IdleResult { return IdleResult{Failed: tc.idleFail} }
			res := p.Run(context.Background())

			if res.Report == nil {
				t.Fatal("missing batch report")
			}
			if res.Failed != tc.wantFailed || res.Report.AnyFailed() != tc.wantFailed {
				t.Errorf("failed = %v, AnyFailed = %v, want %v", res.Failed, res.Report.AnyFailed(), tc.wantFailed)
			}
			got := *res.Report
			if got.Dispatched != tc.want.Dispatched || got.Succeeded != tc.want.Succeeded || got.Failed != tc.want.Failed ||
				got.IdleFailed != tc.want.IdleFailed || got.DiscoveryFailed != tc.want.DiscoveryFailed ||
				strings.Join(got.QuotaExhausted, ",") != strings.Join(tc.want.QuotaExhausted, ",") {
				t.Errorf("report = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestPoolRecordsMergedReopenCounts(t *testing.T) {
	gh := &fakeGitHub{issues: []int{1, 2}}
	p := newTestPool(gh, 2, true, func(_ context.Context, _ int, issue github.Issue, _ func(string)) WorkResult {
		if issue.Number == 2 {
			return WorkFailed
		}
		return WorkMerged
	})
	p.Merged = map[int]int{}
	p.FetchIssues = func(ctx context.Context, exclude map[int]bool, limit int) ([]github.Issue, error) {
		issues, err := gh.fetchIssues(ctx, exclude, limit)
		for i := range issues {
			issues[i].ReopenCount = issues[i].Number * 10
		}
		return issues, err
	}
	res := p.Run(context.Background())
	if !res.Failed || res.Report == nil || res.Report.Dispatched != 2 || res.Report.Succeeded != 1 || res.Report.Failed != 1 {
		t.Fatalf("mixed single batch: failed = %v, report = %+v", res.Failed, res.Report)
	}
	if len(p.Merged) != 1 || p.Merged[1] != 10 {
		t.Errorf("merged = %v, want only #1 with reopen count 10", p.Merged)
	}
}

type notifyingGate struct{ *fakeGate }

func (g notifyingGate) DispatchChanges() <-chan struct{} {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.changed
}

func TestPausedIssuesSurviveAFailedDiscovery(t *testing.T) {
	gh := &fakeGitHub{claimErr: errors.New("page unavailable")}
	p := newTestPool(gh, 1, false, nil)
	ctx := context.Background()
	waiting := pausedIssues{{issue: github.Issue{Number: 2}}}
	run := poolRun{claims: newSlotClaims(1), paused: waiting}
	for _, step := range []string{"claims", "issues"} {
		if started, ok := p.dispatch(ctx, ctx, discardLogger(), time.Now(), &run, nil); started != 0 || ok || len(run.paused) != 1 {
			t.Fatalf("failed read of %s: started %d, ok %t, paused %v", step, started, ok, run.paused)
		}
		gh.claimErr, gh.issuesErr = nil, errors.New("issues unavailable")
	}
	gh.issuesErr = nil
	if _, ok := p.dispatch(ctx, ctx, discardLogger(), time.Now(), &run, nil); !ok || len(run.paused) != 0 {
		t.Fatalf("complete discovery: ok %t, paused %v", ok, run.paused)
	}
}
