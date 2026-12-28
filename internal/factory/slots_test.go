package factory

import (
	"context"
	"testing"
	"time"

	"dumb-factory/internal/github"
	"dumb-factory/internal/readypr"
)

func TestPendingClaimSurvivesSlotReuseAndMergedIssueReopens(t *testing.T) {
	claims := newSlotClaims(1)
	run := poolRun{claims: claims, cooldowns: make(map[int]time.Time)}
	p := newTestPool(&fakeGitHub{}, 1, false, func(_ context.Context, slot int, _ github.Issue, _ func(string)) WorkResult {
		if slot != 1 {
			t.Errorf("worker assigned slot %d, want 1", slot)
		}
		return WorkMerged
	})
	p.Merged = make(map[int]int)
	src := &fakeSource{issues: []github.Issue{{Number: 10}, {Number: 11}}}
	reopens := 3
	src.state = func(context.Context, int) (int, bool, error) { return reopens, true, nil }
	p.FetchIssues = func(ctx context.Context, exclude map[int]bool, limit int) ([]github.Issue, error) {
		return SelectIssues(ctx, src, SelectOptions{Logger: p.Logger, Exclude: exclude, Merged: p.Merged}, limit)
	}
	done := make(chan claimCompletion, 1)
	dispatch := func(want int) claimCompletion {
		t.Helper()
		count, ok := p.dispatch(context.Background(), context.Background(), p.Logger, time.Now(), &run, done)
		if !ok || count != 1 {
			t.Fatalf("dispatch #%d started %d workers, ok = %v", want, count, ok)
		}
		event := <-done
		if event.owner.issue != want {
			t.Fatalf("dispatched #%d, want #%d", event.owner.issue, want)
		}
		return event
	}
	finish := func(event claimCompletion) { p.finish(&run, event, p.Logger, time.Now) }

	first := dispatch(10)
	pending, ok := claims.transferToPending(first.owner, readypr.Identify("o/r", 116))
	if !ok || pending.runID != first.owner.runID || pending.generation == first.owner.generation {
		t.Fatalf("transfer from %+v returned %+v, ok = %v", first.owner, pending, ok)
	}
	if claims.free() != 1 || claims.drained() || claims.startIdle() || !claims.excluded()[10] {
		t.Fatal("waiting issue must retain its claim and block idle work while freeing the slot")
	}
	second := dispatch(11)
	if _, ok := claims.transferToPending(first.owner, readypr.Identify("o/r", 116)); ok {
		t.Fatal("accepted a duplicate transfer")
	}
	finish(first)
	if !claims.excluded()[10] || len(p.Merged) != 0 || run.report.Succeeded != 0 {
		t.Fatal("stale worker completion retired the pending claim")
	}

	terminal := claimCompletion{owner: pending, result: WorkMerged}
	finish(terminal)
	finish(terminal)
	if count, ok := p.Merged[10]; !ok || count != 3 || run.report.Succeeded != 1 || claims.free() != 0 || !claims.excluded()[11] {
		t.Fatalf("merged = %v, report = %+v, free = %d, claims = %v", p.Merged, run.report, claims.free(), claims.excluded())
	}
	finish(second)
	if count, ok := p.dispatch(context.Background(), context.Background(), p.Logger, time.Now(), &run, done); !ok || count != 0 {
		t.Fatalf("dispatched %d workers before reopen, ok = %v", count, ok)
	}

	reopens++
	reopened := dispatch(10)
	if reopened.owner.runID == first.owner.runID {
		t.Fatal("reopened issue reused its old run identity")
	}
	finish(first)
	finish(terminal)
	if run.report.Succeeded != 2 || !claims.excluded()[10] || claims.free() != 0 {
		t.Fatal("old run completion affected reopened issue")
	}
	finish(reopened)
	if p.Merged[10] != reopens || run.report.Succeeded != 3 || !claims.drained() {
		t.Fatalf("merged = %v, report = %+v, claims = %v", p.Merged, run.report, claims.excluded())
	}
}

func TestPendingClosureAppliesFailurePolicyOnce(t *testing.T) {
	for _, tc := range []struct {
		name   string
		public bool
		hold   bool
	}{
		{name: "cooldown"},
		{name: "public approval hold", public: true},
		{name: "configured hold", hold: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newTestPool(&fakeGitHub{issues: []int{10}}, 1, false, func(context.Context, int, github.Issue, func(string)) WorkResult {
				return WorkFailed
			})
			p.HoldFailedIssues = tc.hold
			p.Merged = make(map[int]int)
			start := time.Unix(100, 0)
			at := start
			now := func() time.Time { return at }
			claims := newSlotClaims(1)
			run := poolRun{claims: claims, cooldowns: make(map[int]time.Time)}
			pr := readypr.Identify("O/R", 116)
			owner := claims.reserve(10, 1, 2, tc.public, pr)
			pending, ok := claims.transferToPending(owner, readypr.Identify("o/r", 116))
			if !ok || len(claims.issues) != 1 || claims.issues[10].pr != pr {
				t.Fatal("transfer refused")
			}
			closed := claimCompletion{owner: pending, result: WorkFailed}
			p.finish(&run, closed, p.Logger, now)
			at = at.Add(p.Poll / 2)
			p.finish(&run, closed, p.Logger, now)
			held := tc.public || tc.hold
			deadline, ok := run.cooldowns[10]
			if !ok || (held && !deadline.IsZero()) || (!held && !deadline.Equal(start.Add(p.Poll))) {
				t.Fatalf("cooldown = %v, exists = %v", deadline, ok)
			}
			if !claims.drained() || len(p.Merged) != 0 || run.report.Failed != 1 || run.report.Succeeded != 0 {
				t.Fatalf("claims = %v, merged = %v, report = %+v", claims.excluded(), p.Merged, run.report)
			}
			done := make(chan claimCompletion, 1)
			dispatch := func() int {
				t.Helper()
				count, ok := p.dispatch(context.Background(), context.Background(), p.Logger, at, &run, done)
				if !ok {
					t.Fatal("discovery failed")
				}
				return count
			}
			if dispatch() != 0 {
				t.Fatal("issue eligible before cooldown elapsed")
			}
			at = start.Add(p.Poll)
			if count := dispatch(); (held && count != 0) || (!held && count != 1) {
				t.Fatalf("at cooldown deadline, dispatched %d, held = %v", count, held)
			}
			if !held {
				p.finish(&run, <-done, p.Logger, now)
			}
		})
	}
}
