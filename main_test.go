package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/factory"
	"dumb-factory/internal/github"
)

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func writeSkill(t *testing.T) (string, *config.Config) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("SKILL"), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir, &config.Config{WorkflowSkill: "SKILL.md"}
}

func TestBuildPromptWithMilestone(t *testing.T) {
	dir, cfg := writeSkill(t)
	issue := &github.Issue{
		Number:    14,
		Title:     "Wire pool",
		Body:      "do it",
		Milestone: &github.Milestone{Title: "release/0.0.2"},
	}
	got, err := buildPrompt(cfg, dir, issue)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"SKILL", "## GitHub Issue #14", "**Title:** Wire pool", "**Milestone:** release/0.0.2", "**Body:**\n\ndo it"} {
		if !strings.Contains(got, want) {
			t.Errorf("prompt missing %q:\n%s", want, got)
		}
	}
	if strings.Index(got, "**Milestone:**") > strings.Index(got, "**Body:**") {
		t.Errorf("milestone should precede body:\n%s", got)
	}
}

func TestBuildPromptWithoutMilestone(t *testing.T) {
	dir, cfg := writeSkill(t)
	for name, ms := range map[string]*github.Milestone{"nil": nil, "empty": {Title: "  "}} {
		t.Run(name, func(t *testing.T) {
			got, err := buildPrompt(cfg, dir, &github.Issue{Number: 1, Title: "t", Body: "b", Milestone: ms})
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(got, "Milestone") {
				t.Errorf("prompt should omit milestone:\n%s", got)
			}
		})
	}
}

func TestBuildPromptMissingSkill(t *testing.T) {
	_, err := buildPrompt(&config.Config{WorkflowSkill: "nope.md"}, t.TempDir(), &github.Issue{Number: 1})
	if err == nil {
		t.Fatal("expected error for missing skill file")
	}
}

func TestResolveSlots(t *testing.T) {
	cfg3 := &config.Config{Slots: 3}
	tests := []struct {
		name    string
		flag    int
		set     bool
		cfg     *config.Config
		want    int
		wantErr bool
	}{
		{"default from empty config", 0, false, &config.Config{}, 1, false},
		{"config value", 0, false, cfg3, 3, false},
		{"flag overrides config", 5, true, cfg3, 5, false},
		{"flag zero", 0, true, cfg3, 0, true},
		{"flag negative", -2, true, cfg3, 0, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := resolveSlots(tt.flag, tt.set, tt.cfg)
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
			if got != tt.want {
				t.Errorf("got %d, want %d", got, tt.want)
			}
		})
	}
}

// fakeGitHub serves a fixed list of open issues honoring exclude and limit,
// and records every exclude set passed to fetchIssues.
type fakeGitHub struct {
	mu        sync.Mutex
	issues    []int
	claims    map[int]string
	claimErr  error
	issuesErr error
	excludes  []map[int]bool
	fetches   int
	claimCall int
}

func (f *fakeGitHub) fetchClaims(context.Context) (map[int]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.claimCall++
	if f.claimErr != nil {
		return nil, f.claimErr
	}
	return f.claims, nil
}

func (f *fakeGitHub) fetchIssues(_ context.Context, exclude map[int]bool, limit int) ([]github.Issue, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fetches++
	if f.issuesErr != nil {
		return nil, f.issuesErr
	}
	cp := make(map[int]bool, len(exclude))
	for k, v := range exclude {
		cp[k] = v
	}
	f.excludes = append(f.excludes, cp)
	var out []github.Issue
	for _, n := range f.issues {
		if len(out) >= limit {
			break
		}
		if !exclude[n] {
			out = append(out, github.Issue{Number: n})
		}
	}
	return out, nil
}

// closeIssue removes n from the open issues (as a merged PR would).
func (f *fakeGitHub) closeIssue(n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i, v := range f.issues {
		if v == n {
			f.issues = append(f.issues[:i], f.issues[i+1:]...)
			return
		}
	}
}

func (f *fakeGitHub) snapshot() (fetches, claimCalls int, excludes []map[int]bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.fetches, f.claimCall, append([]map[int]bool(nil), f.excludes...)
}

func newTestPool(gh *fakeGitHub, slots int, once bool, work workFunc) *pool {
	return &pool{
		slots:       slots,
		poll:        10 * time.Millisecond,
		once:        once,
		logger:      discardLogger(),
		fetchClaims: gh.fetchClaims,
		fetchIssues: gh.fetchIssues,
		work:        work,
	}
}

func runPool(ctx context.Context, t *testing.T, p *pool) <-chan struct{} {
	t.Helper()
	done := make(chan struct{})
	go func() {
		p.run(ctx)
		close(done)
	}()
	return done
}

func waitDone(t *testing.T, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("pool did not return in time")
	}
}

func TestPoolBoundedConcurrentDispatch(t *testing.T) {
	gh := &fakeGitHub{issues: []int{10, 11, 12}}
	var (
		cur, maxSeen atomic.Int32
		mu           sync.Mutex
		processed    = map[int]int{} // issue -> slot
	)
	release := make(chan struct{})
	started := make(chan int, 3)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	p := newTestPool(gh, 2, false, func(ctx context.Context, slot int, issue github.Issue) workResult {
		n := cur.Add(1)
		for {
			m := maxSeen.Load()
			if n <= m || maxSeen.CompareAndSwap(m, n) {
				break
			}
		}
		mu.Lock()
		processed[issue.Number] = slot
		mu.Unlock()
		started <- issue.Number
		select {
		case <-release:
			gh.closeIssue(issue.Number) // PR merged
		case <-ctx.Done():
		}
		cur.Add(-1)
		return workMerged
	})
	done := runPool(ctx, t, p)

	first := map[int]bool{<-started: true, <-started: true}
	if !first[10] || !first[11] {
		t.Fatalf("expected #10 and #11 first, got %v", first)
	}
	select {
	case n := <-started:
		t.Fatalf("issue #%d dispatched while both slots busy", n)
	case <-time.After(50 * time.Millisecond):
	}

	// Free one slot: #12 should be dispatched into it.
	release <- struct{}{}
	if n := <-started; n != 12 {
		t.Fatalf("expected #12 next, got #%d", n)
	}
	cancel()
	waitDone(t, done)

	if maxSeen.Load() != 2 {
		t.Errorf("max concurrent workers = %d, want 2", maxSeen.Load())
	}
	mu.Lock()
	defer mu.Unlock()
	if processed[10] == processed[11] {
		t.Errorf("#10 and #11 shared slot %d", processed[10])
	}
	for n, s := range processed {
		if s < 1 || s > 2 {
			t.Errorf("issue #%d ran in invalid slot %d", n, s)
		}
	}
	_, _, excludes := gh.snapshot()
	last := excludes[len(excludes)-1]
	if !last[10] && !last[11] {
		t.Errorf("active issue not excluded from later fetch: %v", last)
	}
}

func TestPoolOnceBatch(t *testing.T) {
	gh := &fakeGitHub{issues: []int{1, 2, 3}}
	var mu sync.Mutex
	var ran []int
	p := newTestPool(gh, 2, true, func(_ context.Context, _ int, issue github.Issue) workResult {
		time.Sleep(20 * time.Millisecond)
		mu.Lock()
		ran = append(ran, issue.Number)
		mu.Unlock()
		if issue.Number == 2 {
			return workFailed // a failure must not trigger a retry
		}
		return workMerged
	})
	waitDone(t, runPool(context.Background(), t, p))

	if len(ran) != 2 {
		t.Fatalf("--once ran %v, want exactly 2 issues", ran)
	}
	if fetches, _, _ := gh.snapshot(); fetches != 1 {
		t.Errorf("--once fetched issues %d times, want 1", fetches)
	}
}

func TestPoolOnceNoWorkableIssues(t *testing.T) {
	gh := &fakeGitHub{}
	p := newTestPool(gh, 2, true, func(context.Context, int, github.Issue) workResult {
		t.Error("worker must not run")
		return workMerged
	})
	p.poll = time.Hour // must not sleep
	waitDone(t, runPool(context.Background(), t, p))
}

func TestPoolFailureCooldownDoesNotDisruptSibling(t *testing.T) {
	gh := &fakeGitHub{issues: []int{10, 11}}
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	siblingCanceled := make(chan bool, 1)
	failedDone := make(chan struct{})
	var runs10 atomic.Int32

	p := newTestPool(gh, 2, false, func(ctx context.Context, _ int, issue github.Issue) workResult {
		if issue.Number == 10 {
			if runs10.Add(1) == 1 {
				defer close(failedDone)
			}
			return workFailed
		}
		select {
		case <-failedDone:
		case <-ctx.Done():
		}
		// Sibling keeps running after #10 fails.
		time.Sleep(30 * time.Millisecond)
		siblingCanceled <- ctx.Err() != nil
		<-ctx.Done()
		return workMerged
	})
	p.poll = time.Hour
	p.now = func() time.Time { return now }
	done := runPool(ctx, t, p)

	if canceled := <-siblingCanceled; canceled {
		t.Fatal("sibling slot was canceled by #10's failure")
	}
	// After the failure the coordinator refetches immediately with #10 on
	// cooldown and #11 still active.
	deadline := time.Now().Add(2 * time.Second)
	var excl map[int]bool
	for time.Now().Before(deadline) {
		_, _, excludes := gh.snapshot()
		if len(excludes) >= 2 {
			excl = excludes[len(excludes)-1]
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if excl == nil {
		t.Fatal("coordinator did not refetch after a slot was freed")
	}
	if !excl[10] || !excl[11] {
		t.Errorf("exclude after failure = %v, want #10 (cooldown) and #11 (active)", excl)
	}
	if runs10.Load() != 1 {
		t.Errorf("#10 retried %d times during cooldown", runs10.Load())
	}
	cancel()
	waitDone(t, done)
}

func TestPoolCooldownExpires(t *testing.T) {
	gh := &fakeGitHub{issues: []int{10}}
	var nowNanos atomic.Int64
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	nowNanos.Store(base.UnixNano())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var runs atomic.Int32
	second := make(chan struct{})
	p := newTestPool(gh, 1, false, func(context.Context, int, github.Issue) workResult {
		if runs.Add(1) == 2 {
			close(second)
		}
		return workFailed
	})
	p.now = func() time.Time { return time.Unix(0, nowNanos.Load()) }
	done := runPool(ctx, t, p)

	// While the fake clock is frozen #10 stays on cooldown.
	time.Sleep(50 * time.Millisecond)
	if runs.Load() != 1 {
		t.Fatalf("#10 ran %d times before cooldown expired", runs.Load())
	}
	nowNanos.Store(base.Add(time.Hour).UnixNano())
	select {
	case <-second:
	case <-time.After(2 * time.Second):
		t.Fatal("#10 not retried after cooldown expired")
	}
	cancel()
	waitDone(t, done)
}

func TestPoolClaimFetchErrorBacksOff(t *testing.T) {
	gh := &fakeGitHub{issues: []int{1}, claimErr: errors.New("gh down")}
	ctx, cancel := context.WithCancel(context.Background())
	p := newTestPool(gh, 2, false, func(context.Context, int, github.Issue) workResult {
		t.Error("must not dispatch without claim info")
		return workMerged
	})
	done := runPool(ctx, t, p)
	time.Sleep(50 * time.Millisecond)
	cancel()
	waitDone(t, done)

	fetches, claimCalls, _ := gh.snapshot()
	if fetches != 0 {
		t.Errorf("issues fetched %d times despite claim error", fetches)
	}
	if claimCalls < 2 {
		t.Errorf("claims fetched %d times; expected retries on poll", claimCalls)
	}
}

func TestPoolExcludesOpenPRClaims(t *testing.T) {
	gh := &fakeGitHub{issues: []int{1, 2}, claims: map[int]string{1: "https://example/pr/9"}}
	var got []int
	p := newTestPool(gh, 2, true, func(_ context.Context, _ int, issue github.Issue) workResult {
		got = append(got, issue.Number)
		return workMerged
	})
	waitDone(t, runPool(context.Background(), t, p))
	if len(got) != 1 || got[0] != 2 {
		t.Errorf("dispatched %v, want only #2", got)
	}
}

func TestPoolGracefulCancellation(t *testing.T) {
	gh := &fakeGitHub{issues: []int{1, 2, 3}}
	ctx, cancel := context.WithCancel(context.Background())
	started := make(chan struct{}, 3)
	cleanup := make(chan struct{})
	var cleaned atomic.Int32
	p := newTestPool(gh, 2, false, func(ctx context.Context, _ int, _ github.Issue) workResult {
		started <- struct{}{}
		<-ctx.Done()
		<-cleanup
		cleaned.Add(1)
		return workCanceled
	})
	buf, _ := capturePool(p)
	done := runPool(ctx, t, p)
	<-started
	<-started
	cancel()
	close(cleanup)
	waitDone(t, done)

	if cleaned.Load() != 2 {
		t.Errorf("pool returned before all workers cleaned up: %d/2", cleaned.Load())
	}
	if len(started) != 0 {
		t.Error("new issue dispatched after cancellation")
	}
	if logs := logText(buf); strings.Contains(logs, "cooldown") || strings.Count(logs, "result=canceled failed=false") != 2 {
		t.Errorf("expected two canceled slots and no cooldown:\n%s", logs)
	}
}

// blockingDiscovery wraps the pool's fetches so that the selected one blocks
// like a stalled gh query until its context is canceled.
func blockingDiscovery(p *pool, blockClaims bool, entered chan<- struct{}) {
	claims, issues := p.fetchClaims, p.fetchIssues
	stall := func(ctx context.Context) error {
		entered <- struct{}{}
		<-ctx.Done()
		return ctx.Err()
	}
	if blockClaims {
		p.fetchClaims = func(ctx context.Context) (map[int]string, error) {
			if err := stall(ctx); err != nil {
				return nil, err
			}
			return claims(ctx)
		}
		return
	}
	p.fetchIssues = func(ctx context.Context, exclude map[int]bool, limit int) ([]github.Issue, error) {
		if err := stall(ctx); err != nil {
			return nil, err
		}
		return issues(ctx, exclude, limit)
	}
}

// TestPoolCancellationDuringDiscovery checks that shutdown during a stalled
// GitHub query cancels it, dispatches nothing and skips idle reconciliation.
func TestPoolCancellationDuringDiscovery(t *testing.T) {
	for _, tc := range []struct {
		name        string
		blockClaims bool
		once        bool
	}{
		{"claims continuous", true, false},
		{"issues continuous", false, false},
		{"claims once", true, true},
		{"issues once", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gh := &fakeGitHub{issues: []int{1, 2}}
			p := newTestPool(gh, 2, tc.once, func(context.Context, int, github.Issue) workResult {
				t.Error("worker dispatched after cancellation during discovery")
				return workMerged
			})
			p.onIdle = func(context.Context) idleResult {
				t.Error("idle reconciliation ran after cancellation during discovery")
				return idleResult{}
			}
			entered := make(chan struct{}, 1)
			blockingDiscovery(p, tc.blockClaims, entered)

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan bool, 1)
			go func() { done <- (p.run(ctx).report != nil) }()
			<-entered
			cancel()
			select {
			case loggedExit := <-done:
				if loggedExit {
					t.Error("pool logged the --once exit message after cancellation")
				}
			case <-time.After(5 * time.Second):
				t.Fatal("pool did not return after cancellation during discovery")
			}
		})
	}
}

// TestPoolDrainsActiveWorkerWhenDiscoveryIsCanceled checks that shutdown while
// one worker is active and a refill query is stalled dispatches nothing new
// and waits for the active worker's cleanup before returning.
func TestPoolDrainsActiveWorkerWhenDiscoveryIsCanceled(t *testing.T) {
	gh := &fakeGitHub{issues: []int{1}}
	started := make(chan int, 4)
	var cleaned atomic.Bool
	p := newTestPool(gh, 2, false, func(ctx context.Context, _ int, issue github.Issue) workResult {
		started <- issue.Number
		<-ctx.Done() // a stalled host command honors cancellation
		cleaned.Store(true)
		return workCanceled
	})
	entered := make(chan struct{}, 4)
	issues := p.fetchIssues
	var calls atomic.Int32
	p.fetchIssues = func(ctx context.Context, exclude map[int]bool, limit int) ([]github.Issue, error) {
		if calls.Add(1) == 1 {
			return issues(ctx, exclude, limit)
		}
		// The refill query for the free slot stalls until shutdown, then
		// reports more work that must not be dispatched.
		entered <- struct{}{}
		<-ctx.Done()
		return []github.Issue{{Number: 2}}, nil
	}
	p.poll = time.Millisecond

	ctx, cancel := context.WithCancel(context.Background())
	done := runPool(ctx, t, p)
	if n := <-started; n != 1 {
		t.Fatalf("first worker ran #%d, want #1", n)
	}
	<-entered
	cancel()
	waitDone(t, done)

	if !cleaned.Load() {
		t.Error("pool returned before the active worker finished cleanup")
	}
	select {
	case n := <-started:
		t.Errorf("issue #%d dispatched after cancellation", n)
	default:
	}
}

// Keep the open list stale across a merge. The second slot stays occupied
// while the first must advance past both a completed and an unverifiable issue.
func TestPoolVerifiesDispatchAfterMerge(t *testing.T) {
	for _, tc := range []struct {
		name, state string
		want        int
	}{
		{"closure delayed", `"state":"OPEN","timelineItems":{"totalCount":1}`, 111},
		{"stale list", `"state":"CLOSED","timelineItems":{"totalCount":1}`, 111},
		{"missing history", `"state":"OPEN"`, 111},
		{"reopened", `"state":"OPEN","timelineItems":{"totalCount":2}`, 109},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			const script = `#!/bin/sh
case "$*" in
 "api repos/o/r/issues?"*) echo '[{"number":107,"state":"open"},{"number":108,"state":"open"},{"number":109,"state":"open"},{"number":110,"state":"open"},{"number":111,"state":"open"}]' ;;
 *blockedBy*) echo '{"data":{"repository":{"issue":{"blockedBy":{"pageInfo":{"hasNextPage":false},"nodes":[]}}}}}' ;;
 *timelineItems*)
  case "$*" in
   *number=107*) exit 1 ;;
   *number=108*) echo '{"data":{"repository":{"issue":{"number":108,"state":"CLOSED","timelineItems":{"totalCount":0}}}}}' ; exit 0 ;;
   *number=109*) n=109 ;;
   *number=110*) n=110 ;;
   *number=111*) n=111 ;;
   *) exit 1 ;;
  esac
  state='"state":"OPEN","timelineItems":{"totalCount":1}'
  if [ "$n" = 109 ] && [ -f "$PATH/merged" ]; then state=$AFTER; fi
  echo '{"data":{"repository":{"issue":{"number":'$n','"$state"'}}}}' ;;
 *) exit 1 ;;
esac
`
			if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", dir)
			t.Setenv("AFTER", tc.state)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			var calls, cleaned [3]atomic.Int32
			p := newTestPool(&fakeGitHub{}, 2, false, func(ctx context.Context, _ int, issue github.Issue) workResult {
				if issue.Number < 109 {
					t.Errorf("started unverified or closed issue #%d", issue.Number)
					cancel()
					return workFailed
				}
				i := issue.Number - 109
				defer cleaned[i].Add(1)
				count := calls[i].Add(1)
				switch {
				case issue.Number == 110:
					<-ctx.Done()
				case issue.Number == 109 && count == 1:
					if err := os.WriteFile(filepath.Join(dir, "merged"), nil, 0600); err != nil {
						t.Error(err)
					}
				default:
					if cleaned[0].Load() != 1 {
						t.Error("dispatched before cleanup")
					}
					cancel()
				}
				return workMerged
			})
			p.merged = make(map[int]int)
			p.fetchIssues = func(ctx context.Context, exclude map[int]bool, limit int) ([]github.Issue, error) {
				return factory.SelectIssues(ctx, factory.GitHubIssues{Owner: "o", Repo: "r"}, factory.SelectOptions{Repo: "o/r", Merged: p.merged, Exclude: exclude, Logger: p.logger}, limit)
			}
			p.run(ctx)
			if ctx.Err() != context.Canceled {
				t.Fatal("no next worker dispatched")
			}
			for i := range calls {
				var want int32
				if i < 2 {
					want++
				}
				if i+109 == tc.want {
					want++
				}
				if calls[i].Load() != want || cleaned[i].Load() != want {
					t.Errorf("#%d starts=%d cleanup=%d want %d", 109+i, calls[i].Load(), cleaned[i].Load(), want)
				}
			}
		})
	}
}
