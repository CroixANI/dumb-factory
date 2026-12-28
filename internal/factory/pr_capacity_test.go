package factory

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"dumb-factory/internal/github"
	"dumb-factory/internal/readypr"
)

func openPR(number int, issues ...int) github.OpenPRClaim {
	return github.OpenPRClaim{
		Repo: "o/r", Number: number, URL: fmt.Sprintf("https://github.com/o/r/pull/%d", number), Issues: issues,
	}
}

func TestSimultaneousPRReservations(t *testing.T) {
	slots := newSlotClaims(2)
	capacity := newPRCapacity(3, []github.OpenPRClaim{openPR(20, 10, 11), openPR(21, 10)})
	ready := make(chan struct{})
	results := make(chan int, 2)
	for _, number := range []int{1, 2} {
		go func(issue int) {
			<-ready
			slot, _ := slots.reserveNew(context.Background(), github.Issue{Number: issue}, capacity)
			results <- slot
		}(number)
	}
	close(ready)
	first, second := <-results, <-results
	if (first == 0) == (second == 0) || slots.free() != 1 {
		t.Fatalf("reserved slots %d and %d, want one reservation", first, second)
	}
}

func TestDispatchCountsEarlyPublicationAndPendingPR(t *testing.T) {
	manual, draft := openPR(20, 10, 11), openPR(21, 10)
	gh := &fakeGitHub{issues: []int{10, 11, 1, 2, 3}, claims: []github.OpenPRClaim{manual, draft}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	callback := make(chan func(string), 1)
	cleanup := make(chan struct{})
	p := newTestPool(gh, 2, false, func(ctx context.Context, _ int, issue github.Issue, published func(string)) WorkResult {
		if issue.Number == 1 {
			callback <- published
			select {
			case <-cleanup:
			case <-ctx.Done():
				return WorkCanceled
			}
		}
		return WorkMerged
	})
	p.MaxOpenIssuePRs = 3
	run := poolRun{claims: newSlotClaims(2)}
	done := make(chan claimCompletion, 2)
	dispatch := func(want int) {
		t.Helper()
		got, ok := p.dispatch(ctx, ctx, p.Logger, time.Now(), &run, done)
		if !ok || got != want {
			t.Fatalf("dispatched %d, ok = %v, want %d", got, ok, want)
		}
	}
	dispatch(1)
	if !run.claims.excluded()[1] {
		t.Fatalf("expected to start issue 1, got %v", run.claims.excluded())
	}
	published := <-callback
	early := openPR(22, 1)
	gh.claims = []github.OpenPRClaim{draft, early}
	dispatch(0)
	published("invalid")
	dispatch(0)
	published("https://github.com/O/R/pull/22")
	published(early.URL)
	dispatch(1)
	second := <-done
	if second.owner.issue != 11 {
		t.Fatalf("started issue %d, want newly unclaimed issue 11", second.owner.issue)
	}
	close(cleanup)
	first := <-done
	if _, ok := run.claims.transferToPending(first.owner, readypr.Identify("o/r", 22)); !ok {
		t.Fatal("transfer to pending refused")
	}
	p.finish(&run, first, p.Logger, time.Now)
	gh.claimErr = github.ErrIncomplete
	if got, ok := p.dispatch(ctx, ctx, p.Logger, time.Now(), &run, done); got != 0 || ok {
		t.Fatalf("incomplete discovery dispatched %d, ok = %v", got, ok)
	}
	gh.claimErr = nil
	gh.claims = []github.OpenPRClaim{draft}
	dispatch(0)
	if !run.claims.excluded()[1] {
		t.Fatal("missing discovery entry retired pending claim")
	}
	p.finish(&run, second, p.Logger, time.Now)
	gh.claims = []github.OpenPRClaim{early, draft, manual, openPR(23, 3)}
	dispatch(0)
	if !run.claims.excluded()[1] {
		t.Fatal("external oversubscription retired pending claim")
	}
	gh.claims = []github.OpenPRClaim{early, draft}
	dispatch(1)
	<-done
}

func TestFailedPublicationRequiresFreshCompleteDiscovery(t *testing.T) {
	gh := &fakeGitHub{issues: []int{1, 2}}
	p := newTestPool(gh, 2, false, func(context.Context, int, github.Issue, func(string)) WorkResult {
		return WorkFailed
	})
	p.MaxOpenIssuePRs = 1
	run := poolRun{claims: newSlotClaims(2), cooldowns: make(map[int]time.Time)}
	done := make(chan claimCompletion, 1)
	dispatch := func(want int, complete bool) {
		t.Helper()
		got, ok := p.dispatch(context.Background(), context.Background(), p.Logger, time.Now(), &run, done)
		if ok != complete || got != want {
			t.Fatalf("dispatch = (%d, %v), want (%d, %v)", got, ok, want, complete)
		}
	}
	dispatch(1, true)
	failed := <-done
	dispatch(0, true)
	p.finish(&run, failed, p.Logger, time.Now)
	p.FetchClaims = func(context.Context) ([]github.OpenPRClaim, error) {
		return []github.OpenPRClaim{}, github.ErrIncomplete
	}
	dispatch(0, false)
	p.FetchClaims = gh.fetchClaims
	gh.claims = []github.OpenPRClaim{openPR(20, 1)}
	dispatch(0, true)
	gh.claims = nil
	dispatch(1, true)
	if next := <-done; next.owner.issue != 2 || gh.fetches != 2 {
		t.Fatalf("next issue %d, issue selections %d", next.owner.issue, gh.fetches)
	}
}

func TestDispatchRechecksResumedPRDuringIssueSelection(t *testing.T) {
	for _, tc := range []struct {
		name      string
		resumedPR int
		want      int
	}{
		{"already counted", 20, 1},
		{"missing from discovery", 21, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			run := poolRun{claims: newSlotClaims(2)}
			gh := &fakeGitHub{claims: []github.OpenPRClaim{openPR(20, 10)}}
			p := newTestPool(gh, 2, false, func(context.Context, int, github.Issue, func(string)) WorkResult {
				return WorkMerged
			})
			p.MaxOpenIssuePRs = 2
			p.FetchIssues = func(_ context.Context, exclude map[int]bool, limit int) ([]github.Issue, error) {
				if limit != 1 || !exclude[10] {
					t.Fatalf("issue selection got limit %d and exclusions %v", limit, exclude)
				}
				run.claims.mu.Lock()
				run.claims.reserve(11, 1, 0, false, readypr.Identify("O/R", tc.resumedPR))
				run.claims.mu.Unlock()
				return []github.Issue{{Number: 1}}, nil
			}
			done := make(chan claimCompletion, 1)
			got, ok := p.dispatch(context.Background(), context.Background(), p.Logger, time.Now(), &run, done)
			if !ok || got != tc.want {
				t.Fatalf("started %d, ok = %v, want %d", got, ok, tc.want)
			}
			if got > 0 {
				<-done
			}
		})
	}
}

func TestPoolPollsForExternalClosureAtCapacity(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	gh := &fakeGitHub{issues: []int{1}}
	p := newTestPool(gh, 1, false, func(context.Context, int, github.Issue, func(string)) WorkResult {
		cancel()
		return WorkCanceled
	})
	p.MaxOpenIssuePRs = 1
	reads := 0
	p.FetchClaims = func(context.Context) ([]github.OpenPRClaim, error) {
		reads++
		switch reads {
		case 1:
			return []github.OpenPRClaim{openPR(20, 10), openPR(21, 11)}, nil
		case 2:
			return []github.OpenPRClaim{openPR(20, 10)}, nil
		default:
			return nil, nil
		}
	}
	p.Run(ctx)
	if reads != 3 || gh.fetches != 1 || !errors.Is(ctx.Err(), context.Canceled) {
		t.Fatalf("discovery reads %d, selections %d, context %v", reads, gh.fetches, ctx.Err())
	}
}
