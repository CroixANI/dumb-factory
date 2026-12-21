package factory

import (
	"bytes"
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

	"dumb-factory/internal/github"
)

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

func newTestPool(gh *fakeGitHub, slots int, once bool, work WorkFunc) *Pool {
	return &Pool{
		Slots:       slots,
		Poll:        10 * time.Millisecond,
		Once:        once,
		Logger:      discardLogger(),
		FetchClaims: gh.fetchClaims,
		FetchIssues: gh.fetchIssues,
		Work:        work,
	}
}

func runPool(ctx context.Context, t *testing.T, p *Pool) <-chan struct{} {
	t.Helper()
	done := make(chan struct{})
	go func() {
		p.Run(ctx)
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

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// logText returns the captured log output.
func logText(b *syncBuffer) string { return strings.Join(b.lines(), "\n") }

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

func capturePool(p *Pool) (*syncBuffer, *slog.Logger) {
	buf := &syncBuffer{}
	logger := slog.New(slog.NewTextHandler(buf, nil))
	p.Logger = logger
	return buf, logger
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

	p := newTestPool(gh, 2, false, func(ctx context.Context, slot int, issue github.Issue) WorkResult {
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
		return WorkMerged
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
	p := newTestPool(gh, 2, true, func(_ context.Context, _ int, issue github.Issue) WorkResult {
		time.Sleep(20 * time.Millisecond)
		mu.Lock()
		ran = append(ran, issue.Number)
		mu.Unlock()
		if issue.Number == 2 {
			return WorkFailed // a failure must not trigger a retry
		}
		return WorkMerged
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
	p := newTestPool(gh, 2, true, func(context.Context, int, github.Issue) WorkResult {
		t.Error("worker must not run")
		return WorkMerged
	})
	p.Poll = time.Hour // must not sleep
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

	p := newTestPool(gh, 2, false, func(ctx context.Context, _ int, issue github.Issue) WorkResult {
		if issue.Number == 10 {
			if runs10.Add(1) == 1 {
				defer close(failedDone)
			}
			return WorkFailed
		}
		select {
		case <-failedDone:
		case <-ctx.Done():
		}
		// Sibling keeps running after #10 fails.
		time.Sleep(30 * time.Millisecond)
		siblingCanceled <- ctx.Err() != nil
		<-ctx.Done()
		return WorkMerged
	})
	p.Poll = time.Hour
	p.Now = func() time.Time { return now }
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
	p := newTestPool(gh, 1, false, func(context.Context, int, github.Issue) WorkResult {
		if runs.Add(1) == 2 {
			close(second)
		}
		return WorkFailed
	})
	p.Now = func() time.Time { return time.Unix(0, nowNanos.Load()) }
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
	p := newTestPool(gh, 2, false, func(context.Context, int, github.Issue) WorkResult {
		t.Error("must not dispatch without claim info")
		return WorkMerged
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
	p := newTestPool(gh, 2, true, func(_ context.Context, _ int, issue github.Issue) WorkResult {
		got = append(got, issue.Number)
		return WorkMerged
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
	p := newTestPool(gh, 2, false, func(ctx context.Context, _ int, _ github.Issue) WorkResult {
		started <- struct{}{}
		<-ctx.Done()
		<-cleanup
		cleaned.Add(1)
		return WorkCanceled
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
func blockingDiscovery(p *Pool, blockClaims bool, entered chan<- struct{}) {
	claims, issues := p.FetchClaims, p.FetchIssues
	stall := func(ctx context.Context) error {
		entered <- struct{}{}
		<-ctx.Done()
		return ctx.Err()
	}
	if blockClaims {
		p.FetchClaims = func(ctx context.Context) (map[int]string, error) {
			if err := stall(ctx); err != nil {
				return nil, err
			}
			return claims(ctx)
		}
		return
	}
	p.FetchIssues = func(ctx context.Context, exclude map[int]bool, limit int) ([]github.Issue, error) {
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
			p := newTestPool(gh, 2, tc.once, func(context.Context, int, github.Issue) WorkResult {
				t.Error("worker dispatched after cancellation during discovery")
				return WorkMerged
			})
			p.OnIdle = func(context.Context) IdleResult {
				t.Error("idle reconciliation ran after cancellation during discovery")
				return IdleResult{}
			}
			entered := make(chan struct{}, 1)
			blockingDiscovery(p, tc.blockClaims, entered)

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan bool, 1)
			go func() { done <- (p.Run(ctx).Report != nil) }()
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
	p := newTestPool(gh, 2, false, func(ctx context.Context, _ int, issue github.Issue) WorkResult {
		started <- issue.Number
		<-ctx.Done() // a stalled host command honors cancellation
		cleaned.Store(true)
		return WorkCanceled
	})
	entered := make(chan struct{}, 4)
	issues := p.FetchIssues
	var calls atomic.Int32
	p.FetchIssues = func(ctx context.Context, exclude map[int]bool, limit int) ([]github.Issue, error) {
		if calls.Add(1) == 1 {
			return issues(ctx, exclude, limit)
		}
		// The refill query for the free slot stalls until shutdown, then
		// reports more work that must not be dispatched.
		entered <- struct{}{}
		<-ctx.Done()
		return []github.Issue{{Number: 2}}, nil
	}
	p.Poll = time.Millisecond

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
			p := newTestPool(&fakeGitHub{}, 2, false, func(ctx context.Context, _ int, issue github.Issue) WorkResult {
				if issue.Number < 109 {
					t.Errorf("started unverified or closed issue #%d", issue.Number)
					cancel()
					return WorkFailed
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
				return WorkMerged
			})
			p.Merged = make(map[int]int)
			p.FetchIssues = func(ctx context.Context, exclude map[int]bool, limit int) ([]github.Issue, error) {
				return SelectIssues(ctx, GitHubIssues{Owner: "o", Repo: "r"}, SelectOptions{Repo: "o/r", Merged: p.Merged, Exclude: exclude, Logger: p.Logger}, limit)
			}
			p.Run(ctx)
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

// TestOnceNoFalseBackoff checks that --once never promises a retry: fetch
// failures do not announce a backoff and failed workers get no cooldown.
func TestOnceNoFalseBackoff(t *testing.T) {
	cases := map[string]*fakeGitHub{
		"claim fetch failure": {issues: []int{1}, claimErr: errors.New("gh down")},
		"issue fetch failure": {issues: []int{1}, issuesErr: errors.New("gh down")},
		"failed worker":       {issues: []int{1, 2}},
	}
	for name, gh := range cases {
		t.Run(name, func(t *testing.T) {
			p := newTestPool(gh, 2, true, func(context.Context, int, github.Issue) WorkResult { return WorkFailed })
			p.Poll = time.Hour
			buf, _ := capturePool(p)
			var idleCalls int
			p.OnIdle = func(context.Context) IdleResult { idleCalls++; return IdleResult{} }
			waitDone(t, runPool(context.Background(), t, p))

			out := strings.Join(buf.lines(), "\n")
			for _, banned := range []string{"backing off", "cooldown", "wait="} {
				if strings.Contains(out, banned) {
					t.Errorf("--once log promises a retry (%q):\n%s", banned, out)
				}
			}
			if _, claimCalls, _ := gh.snapshot(); claimCalls != 1 {
				t.Errorf("claims fetched %d times, want 1", claimCalls)
			}
			if (gh.claimErr != nil || gh.issuesErr != nil) && idleCalls != 0 {
				t.Errorf("idle ran %d times after failed discovery, want 0", idleCalls)
			}
		})
	}
}

// TestContinuousModeStillAnnouncesBackoff checks that continuous mode keeps
// announcing the scheduled retry on fetch failure.
func TestContinuousModeStillAnnouncesBackoff(t *testing.T) {
	gh := &fakeGitHub{claimErr: errors.New("gh down")}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p := newTestPool(gh, 1, false, func(context.Context, int, github.Issue) WorkResult { return WorkMerged })
	buf, _ := capturePool(p)
	// The backoff is logged right after the first failed claim fetch returns,
	// so a second fetch proves the first failure was already logged.
	retried := make(chan struct{})
	var calls int
	fetch := p.FetchClaims
	p.FetchClaims = func(ctx context.Context) (map[int]string, error) {
		calls++ // only the pool goroutine calls fetchClaims
		if calls == 2 {
			close(retried)
		}
		return fetch(ctx)
	}
	var res Result
	done := make(chan struct{})
	go func() { res = p.Run(ctx); close(done) }()
	select {
	case <-retried:
	case <-time.After(5 * time.Second):
		t.Fatal("pool did not retry the claim fetch")
	}
	cancel()
	waitDone(t, done)
	out := strings.Join(buf.lines(), "\n")
	if !strings.Contains(out, "backing off") {
		t.Errorf("continuous mode lost backoff log:\n%s", out)
	}
	// Only a single batch reports; the caller logs the --once exit from it.
	if res.Report != nil {
		t.Errorf("continuous mode returned a --once report:\n%s", out)
	}
}

// TestContinuousModeRetriesUnchanged checks that continuous mode still cools
// down failed issues, never cools down escalated ones (their open Draft PR
// claims them) and never reports a failure exit code on shutdown.
func TestContinuousModeRetriesUnchanged(t *testing.T) {
	for _, tc := range []struct {
		name      string
		result    WorkResult
		wantRetry bool
	}{
		{"failed cools down", WorkFailed, false},
		{"escalated without cooldown", WorkEscalated, true},
		{"handoff without cooldown", WorkHandoff, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gh := &fakeGitHub{issues: []int{10}}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var runs atomic.Int32
			second := make(chan struct{})
			p := newTestPool(gh, 1, false, func(context.Context, int, github.Issue) WorkResult {
				if runs.Add(1) == 2 {
					close(second)
				}
				return tc.result
			})
			p.Poll = 20 * time.Millisecond
			frozen := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
			p.Now = func() time.Time { return frozen } // a cooldown never expires

			var res Result
			done := make(chan struct{})
			go func() { res = p.Run(ctx); close(done) }()
			retried := false
			select {
			case <-second:
				retried = true
			case <-time.After(200 * time.Millisecond):
			}
			cancel()
			waitDone(t, done)
			if retried != tc.wantRetry {
				t.Errorf("retried = %v, want %v (runs=%d)", retried, tc.wantRetry, runs.Load())
			}
			if res.Report != nil || res.Failed {
				t.Errorf("continuous result = %+v, want no report and no failure", res)
			}
		})
	}
}

func TestCombineIdle(t *testing.T) {
	calls := 0
	step := func(r IdleResult) func(context.Context) IdleResult {
		return func(context.Context) IdleResult { calls++; return r }
	}
	got := CombineIdle(step(IdleResult{Changed: true}), step(IdleResult{Failed: true}))(context.Background())
	if !got.Changed || !got.Failed || calls != 2 {
		t.Fatalf("got=%+v calls=%d", got, calls)
	}
}

func TestPoolOnIdleRunsOnlyWhenIdle(t *testing.T) {
	gh := &fakeGitHub{issues: []int{1}}
	var idleCalls atomic.Int32
	var working atomic.Bool
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	p := newTestPool(gh, 1, false, func(_ context.Context, _ int, issue github.Issue) WorkResult {
		working.Store(true)
		time.Sleep(30 * time.Millisecond)
		gh.closeIssue(issue.Number)
		working.Store(false)
		return WorkMerged
	})
	p.OnIdle = func(context.Context) IdleResult {
		if working.Load() {
			t.Error("onIdle called while a worker is active")
		}
		if idleCalls.Add(1) >= 2 {
			cancel()
		}
		return IdleResult{}
	}
	waitDone(t, runPool(ctx, t, p))
	if idleCalls.Load() < 2 {
		t.Errorf("onIdle calls = %d, want >= 2", idleCalls.Load())
	}
}

func TestPoolOnIdleChangeReevaluatesImmediately(t *testing.T) {
	gh := &fakeGitHub{}
	var calls atomic.Int32
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p := newTestPool(gh, 1, false, func(context.Context, int, github.Issue) WorkResult { return WorkMerged })
	p.Poll = time.Hour // a sleep would hang the test
	p.OnIdle = func(context.Context) IdleResult {
		if calls.Add(1) == 3 {
			cancel()
			return IdleResult{}
		}
		return IdleResult{Changed: true}
	}
	waitDone(t, runPool(ctx, t, p))
	if calls.Load() != 3 {
		t.Errorf("onIdle calls = %d, want 3", calls.Load())
	}
}

func TestPoolOnceRunsOnIdleAfterBatch(t *testing.T) {
	for name, issues := range map[string][]int{"no issues": nil, "after batch": {1, 2}} {
		t.Run(name, func(t *testing.T) {
			gh := &fakeGitHub{issues: issues}
			var active, idleCalls atomic.Int32
			p := newTestPool(gh, 2, true, func(context.Context, int, github.Issue) WorkResult {
				active.Add(1)
				time.Sleep(10 * time.Millisecond)
				active.Add(-1)
				return WorkMerged
			})
			p.Poll = time.Hour
			p.OnIdle = func(context.Context) IdleResult {
				if active.Load() != 0 {
					t.Error("onIdle called with active workers")
				}
				idleCalls.Add(1)
				return IdleResult{Changed: true}
			}
			waitDone(t, runPool(context.Background(), t, p))
			if idleCalls.Load() != 1 {
				t.Errorf("onIdle calls under --once = %d, want 1", idleCalls.Load())
			}
		})
	}
}

func TestHoldFailedIssuesUntilRestart(t *testing.T) {
	gh := &fakeGitHub{issues: []int{1, 2}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var calls atomic.Int32
	p := newTestPool(gh, 1, false, func(_ context.Context, _ int, i github.Issue) WorkResult {
		if i.Number == 1 {
			calls.Add(1)
			return WorkFailed
		}
		gh.closeIssue(i.Number)
		return WorkMerged
	})
	p.HoldFailedIssues = true
	p.OnIdle = func(context.Context) IdleResult { cancel(); return IdleResult{} }
	// Advance beyond every ordinary cooldown on each discovery.
	var tick atomic.Int64
	p.Now = func() time.Time { return time.Unix(tick.Add(60), 0) }
	waitDone(t, runPool(ctx, t, p))
	if calls.Load() != 1 {
		t.Fatalf("paid attempts = %d", calls.Load())
	}
}
