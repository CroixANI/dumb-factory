package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"dumb-factory/internal/github"
	"dumb-factory/internal/store"
	"dumb-factory/internal/testcmd"
)

const (
	reviewHeadA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	reviewHeadB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

var reviewEpoch = time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)

func reviewAt(minutes int) time.Time { return reviewEpoch.Add(time.Duration(minutes) * time.Minute) }

type reviewLedger struct {
	mu       sync.Mutex
	targets  []store.ReviewTarget
	cached   *store.ReviewObservation
	recorded []store.ReviewObservation
	reject   bool
}

func (l *reviewLedger) ReviewTargets() []store.ReviewTarget {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]store.ReviewTarget(nil), l.targets...)
}

func (l *reviewLedger) ReviewObservation() (store.ReviewObservation, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.cached == nil {
		return store.ReviewObservation{}, false
	}
	return *l.cached, true
}

func (l *reviewLedger) RecordReviews(o store.ReviewObservation) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.reject {
		return false
	}
	l.recorded = append(l.recorded, o)
	return true
}

type reviewFetcher struct {
	mu      sync.Mutex
	calls   []int
	results map[int]github.PRReviews
	errs    map[int]error
	started chan struct{}
	release chan struct{}
}

func (f *reviewFetcher) fetch(_ context.Context, repo string, n int) (github.PRReviews, error) {
	f.mu.Lock()
	f.calls = append(f.calls, n)
	started, release := f.started, f.release
	res, err := f.results[n], f.errs[n]
	f.mu.Unlock()
	if repo != "o/r" {
		return github.PRReviews{}, fmt.Errorf("unexpected repository %q", repo)
	}
	if started != nil {
		started <- struct{}{}
		<-release
	}
	if err != nil {
		return github.PRReviews{}, err
	}
	if res.URL == "" {
		res = github.PRReviews{URL: outcomePR(n), Number: n, HeadSHA: reviewHeadA, Viewer: "factory"}
	}
	return res, nil
}

func (f *reviewFetcher) called() []int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]int(nil), f.calls...)
}

func submitted(id int64, login, typ, state string, at time.Time, commit string) github.ReviewSubmission {
	return github.ReviewSubmission{ID: id, Author: github.PRActor{Login: login, Type: typ}, State: state, SubmittedAt: at, CommitID: commit}
}

func target(n int) store.ReviewTarget { return store.ReviewTarget{PRURL: outcomePR(n), PR: n} }

func TestReviewCollectorEmptyAllowlistReadsNothing(t *testing.T) {
	for _, logins := range [][]string{nil, {}, {" "}} {
		ledger := &reviewLedger{targets: []store.ReviewTarget{target(1)}}
		f := &reviewFetcher{}
		c := NewReviewCollector("o/r", logins, ledger, f.fetch, nil, func() time.Time { return reviewEpoch }, discardLogger())
		if rep := c.Collect(context.Background()); rep != (ReviewReport{}) || len(f.called()) != 0 || len(ledger.recorded) != 0 {
			t.Errorf("logins %q: report %+v, calls %v, recorded %v", logins, rep, f.called(), ledger.recorded)
		}
	}
}

func TestClassifyReviewsCountsOnlyVerifiedHumans(t *testing.T) {
	got := github.PRReviews{URL: outcomePR(7), Number: 7, HeadSHA: reviewHeadB, Viewer: "Factory", Reviews: []github.ReviewSubmission{
		submitted(1, "factory", "User", "APPROVED", reviewAt(1), reviewHeadB),
		submitted(2, "copilot-pull-request-reviewer", "Bot", "COMMENTED", reviewAt(2), reviewHeadB),
		submitted(3, "renovate[bot]", "User", "APPROVED", reviewAt(3), reviewHeadB),
		submitted(4, "Alice", "User", "CHANGES_REQUESTED", reviewAt(4), reviewHeadA),
		submitted(5, "alice", "User", "APPROVED", reviewAt(9), reviewHeadB),
		submitted(6, "alice", "User", "APPROVED", reviewAt(6), reviewHeadB),
		submitted(7, "alice", "User", github.ReviewStatePending, time.Time{}, reviewHeadB),
		submitted(8, "", "", "COMMENTED", reviewAt(1), reviewHeadB),
		submitted(9, "carol", "User", "APPROVED", reviewAt(1), reviewHeadB),
		submitted(10, "alice", "Mannequin", "APPROVED", reviewAt(1), reviewHeadB),
		submitted(11, "alice", "User", "APPROVED", reviewAt(1), ""),
	}}
	obs := classifyReviews(target(7), got, map[string]bool{"alice": true, "factory": true}, reviewAt(10))
	if obs.Automated != 3 || obs.Unverified != 4 || obs.HeadSHA != reviewHeadB || obs.Coverage.State != store.CoverageComplete {
		t.Fatalf("observation = %+v", obs)
	}
	if at, ok := obs.CurrentHumanReview(); !ok || !at.Equal(reviewAt(6)) {
		t.Errorf("current head human review = %v, %v, want the earliest verified submission", at, ok)
	}
	if at, ok := obs.HumanReviewAt(reviewHeadA); !ok || !at.Equal(reviewAt(4)) {
		t.Errorf("previous head human review = %v, %v", at, ok)
	}

	shared := github.PRReviews{URL: outcomePR(7), HeadSHA: reviewHeadB, Viewer: "factory", Reviews: got.Reviews[:1]}
	obs = classifyReviews(target(7), shared, map[string]bool{"factory": true}, reviewAt(10))
	if _, ok := obs.CurrentHumanReview(); ok || obs.Automated != 1 {
		t.Errorf("shared factory login produced a human review: %+v", obs)
	}
	userOnly := classifyReviews(target(7), github.PRReviews{HeadSHA: reviewHeadB, Viewer: "factory", Reviews: got.Reviews[8:9]},
		map[string]bool{"alice": true}, reviewAt(10))
	if _, ok := userOnly.CurrentHumanReview(); ok || userOnly.Unverified != 1 {
		t.Errorf("account type alone produced a human review: %+v", userOnly)
	}
}

func TestReviewCollectorRefreshesEachPROncePerMinute(t *testing.T) {
	clock := &stepClock{now: reviewEpoch}
	closed := reviewAt(-60)
	finalAt, staleAt, recentAt := reviewAt(-30), reviewAt(-120), reviewAt(0).Add(-10*time.Second)
	ledger := &reviewLedger{
		targets: []store.ReviewTarget{
			target(1),
			{PRURL: outcomePR(2), PR: 2, ClosedAt: &closed},
			{PRURL: outcomePR(3), PR: 3, ClosedAt: &closed},
			{PRURL: "https://github.com/x/y/pull/4", PR: 4},
			target(5),
			{PRURL: outcomePR(6), PR: 7},
		},
		cached: &store.ReviewObservation{HumanLogins: []string{"alice"}, PRs: []store.PRReviewObservation{
			{PRURL: outcomePR(2), PR: 2, Coverage: store.SourceCoverage{State: store.CoverageComplete, CheckedAt: &finalAt, CompleteAt: &finalAt}},
			{PRURL: outcomePR(3), PR: 3, Coverage: store.SourceCoverage{State: store.CoverageComplete, CheckedAt: &staleAt, CompleteAt: &staleAt}},
			{PRURL: outcomePR(5), PR: 5, Coverage: store.SourceCoverage{State: store.CoverageComplete, CheckedAt: &recentAt, CompleteAt: &recentAt}},
		}},
	}
	f := &reviewFetcher{}
	c := NewReviewCollector("O/R", []string{"Alice"}, ledger, f.fetch, nil, clock.Now, discardLogger())
	if rep := c.Collect(context.Background()); rep.Checked != 2 || rep.Recorded != 2 || rep.Failed != 0 {
		t.Fatalf("first pass = %+v", rep)
	}
	if got := f.called(); len(got) != 2 || got[0] != 1 || got[1] != 3 {
		t.Fatalf("calls = %v, want the unchecked PR, then the stale closed PR", got)
	}
	rec := ledger.recorded[0]
	if rec.Repository != "o/r" || len(rec.HumanLogins) != 1 || rec.HumanLogins[0] != "alice" || len(rec.PRs) != 2 {
		t.Errorf("recorded = %+v", rec)
	}
	clock.advance(30 * time.Second)
	if rep := c.Collect(context.Background()); rep.Checked != 0 {
		t.Errorf("pass within a minute = %+v", rep)
	}
	clock.advance(30 * time.Second)
	if rep := c.Collect(context.Background()); rep.Checked != 3 {
		t.Errorf("pass after a minute = %+v, calls %v", rep, f.called())
	}

	ledger.cached.HumanLogins = []string{"bob"}
	clock.advance(time.Minute)
	c.Collect(context.Background())
	if got := f.called(); len(got) != 9 || fmt.Sprint(got[5:]) != "[2 1 3 5]" {
		t.Errorf("calls after an allowlist change = %v, want every PR including the finalized one", got)
	}

	var many []store.ReviewTarget
	for i := 1; i <= reviewBatch+2; i++ {
		many = append(many, target(i))
	}
	f = &reviewFetcher{}
	ledger = &reviewLedger{targets: many, reject: true}
	c = NewReviewCollector("o/r", []string{"alice"}, ledger, f.fetch, nil, clock.Now, discardLogger())
	if rep := c.Collect(context.Background()); rep.Checked != reviewBatch || rep.Recorded != 0 {
		t.Errorf("bounded pass = %+v", rep)
	}
}

func TestReviewCollectorCoalescesConcurrentPasses(t *testing.T) {
	f := &reviewFetcher{started: make(chan struct{}), release: make(chan struct{})}
	ledger := &reviewLedger{targets: []store.ReviewTarget{target(1)}}
	c := NewReviewCollector("o/r", []string{"alice"}, ledger, f.fetch, nil, func() time.Time { return reviewEpoch }, discardLogger())
	done := make(chan ReviewReport)
	go func() { done <- c.Collect(context.Background()) }()
	<-f.started
	if rep := c.Collect(context.Background()); rep.Checked != 0 {
		t.Errorf("overlapping pass = %+v", rep)
	}
	close(f.release)
	if rep := <-done; rep.Checked != 1 || len(f.called()) != 1 {
		t.Errorf("first pass = %+v, calls %v", rep, f.called())
	}
}

func TestReviewCollectorBacksOffAndSharesBudget(t *testing.T) {
	clock := &stepClock{now: reviewEpoch}
	budget := NewRequestBudget(0, 0)
	f := &reviewFetcher{errs: map[int]error{1: fmt.Errorf("reviews of o/r#1: %w", github.ErrRateLimited)}}
	ledger := &reviewLedger{targets: []store.ReviewTarget{target(1)}}
	c := NewReviewCollector("o/r", []string{"alice"}, ledger, f.fetch, budget, clock.Now, discardLogger())
	snapshots := 0
	o := NewOutcomeReconciler("o/r", &fakeLedger{pending: []store.UnresolvedDelivery{{CycleID: "c", PRURL: outcomePR(3)}}},
		func(context.Context, string, string) (github.PRSnapshot, error) {
			snapshots++
			return github.PRSnapshot{}, nil
		}, clock.Now, discardLogger()).ShareBudget(budget)

	rep := c.Collect(context.Background())
	if !rep.Limited || rep.Checked != 1 || rep.Failed != 1 || !budget.RetryAt().Equal(reviewAt(1)) {
		t.Fatalf("rate-limited pass = %+v, retry at %v", rep, budget.RetryAt())
	}
	cov := ledger.recorded[0].PRs[0].Coverage
	if cov.State != store.CoverageUnavailable || cov.Reason != store.CoverageReasonRateLimited {
		t.Errorf("coverage = %+v", cov)
	}
	if o.Reconcile(context.Background()); snapshots != 0 {
		t.Error("outcome reconciliation ignored the shared pause")
	}
	clock.advance(time.Minute)
	c.Collect(context.Background())
	if !budget.RetryAt().Equal(reviewAt(3)) {
		t.Errorf("second backoff until %v, want doubled", budget.RetryAt())
	}
	if got := f.called(); len(got) != 2 || got[1] != 1 {
		t.Errorf("calls = %v", got)
	}

	clock.advance(2 * time.Minute)
	f.mu.Lock()
	delete(f.errs, 1)
	f.results = map[int]github.PRReviews{1: {URL: outcomePR(1), Number: 1, HeadSHA: reviewHeadA, Viewer: "factory",
		RateLimit: &github.RateLimit{Remaining: 10, ResetAt: reviewAt(30)}}}
	f.mu.Unlock()
	if rep := c.Collect(context.Background()); rep.Checked != 1 || rep.Limited || !budget.RetryAt().Equal(reviewAt(30)) {
		t.Fatalf("low remaining quota pass = %+v, retry at %v", rep, budget.RetryAt())
	}
	clock.advance(time.Minute)
	if rep := c.Collect(context.Background()); rep.Checked != 0 || !rep.Limited {
		t.Errorf("pass before the GitHub reset = %+v", rep)
	}
	clock.advance(26 * time.Minute)
	o.Reconcile(context.Background())
	if snapshots != 1 {
		t.Errorf("snapshots after the reset = %d", snapshots)
	}

	f = &reviewFetcher{errs: map[int]error{1: errors.New("network down"), 2: fmt.Errorf("partial: %w", github.ErrIncomplete)}}
	ledger = &reviewLedger{targets: []store.ReviewTarget{target(1), target(2)}}
	c = NewReviewCollector("o/r", []string{"alice"}, ledger, f.fetch, nil, clock.Now, discardLogger())
	if rep := c.Collect(context.Background()); rep.Checked != 2 || rep.Failed != 2 || rep.Limited {
		t.Fatalf("failure pass = %+v", rep)
	}
	reasons := []string{ledger.recorded[0].PRs[0].Coverage.Reason, ledger.recorded[0].PRs[1].Coverage.Reason}
	if reasons[0] != store.CoverageReasonError || reasons[1] != store.CoverageReasonIncomplete {
		t.Errorf("coverage reasons = %v", reasons)
	}
}

func TestRequestBudgetWindow(t *testing.T) {
	b := NewRequestBudget(2, time.Minute)
	var taken []bool
	for i := 0; i < 3; i++ {
		taken = append(taken, b.Take(reviewAt(0)))
	}
	if fmt.Sprint(taken) != "[true true false]" {
		t.Fatalf("takes = %v, want the budget to stop after two requests", taken)
	}
	if !b.Take(reviewAt(1)) {
		t.Error("budget did not refill after the window")
	}
	b.Observe(5000, reviewAt(60))
	if !b.RetryAt().IsZero() {
		t.Error("ample remaining quota paused the budget")
	}
	var none *RequestBudget
	if !none.Take(reviewAt(0)) || !none.RetryAt().IsZero() {
		t.Error("nil budget limited requests")
	}
	none.Observe(0, reviewAt(1))
	none.Succeeded()
	for i := 0; i < 10; i++ {
		b.RateLimited(reviewAt(0))
	}
	if !b.RetryAt().Equal(reviewAt(60)) {
		t.Errorf("backoff until %v, want capped at one hour", b.RetryAt())
	}
}

func reviewsResponse(t *testing.T, head string, total int, nodes []map[string]any) string {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"data": map[string]any{
		"viewer":    map[string]any{"login": "factory"},
		"rateLimit": map[string]any{"remaining": 4000, "resetAt": "2026-12-25T10:00:00Z"},
		"repository": map[string]any{"pullRequest": map[string]any{
			"number": 7, "url": outcomePR(7), "headRefOid": head,
			"repository": map[string]any{"nameWithOwner": "o/r"},
			"reviews": map[string]any{"totalCount": total, "nodes": nodes,
				"pageInfo": map[string]any{"hasNextPage": false, "endCursor": nil}},
		}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func reviewJSON(id int, login, typ, submitted, commit string) map[string]any {
	return map[string]any{"databaseId": id, "state": "APPROVED", "submittedAt": submitted, "body": "private review text",
		"commit": map[string]any{"oid": commit}, "author": map[string]any{"__typename": typ, "login": login}}
}

func TestReviewCollectorThroughWriterAndGH(t *testing.T) {
	requireProcessTier(t)
	dir := t.TempDir()
	testcmd.Install(t, filepath.Join(dir, "gh"), "reviews-gh")
	calls, fail := filepath.Join(dir, "calls"), filepath.Join(dir, "fail")
	t.Setenv("PATH", dir)
	t.Setenv("REVIEWS_CALLS", calls)
	t.Setenv("REVIEWS_FAIL", fail)
	first := []map[string]any{
		reviewJSON(1, "factory", "User", "2026-12-25T08:00:00Z", reviewHeadA),
		reviewJSON(2, "github-actions", "Bot", "2026-12-25T08:01:00Z", reviewHeadA),
		reviewJSON(3, "Alice", "User", "2026-12-25T08:10:00Z", reviewHeadA),
	}
	t.Setenv("REVIEWS_PR_7", reviewsResponse(t, reviewHeadA, 3, first))

	clock := &stepClock{now: reviewEpoch}
	env := startTeleEnv(t, 1, clock.Now)
	beginWaiting(t, env.w, issueAt(7), store.StatusSucceeded, store.SummaryReady)
	deadline := time.Now().Add(5 * time.Second)
	for len(env.w.ReviewTargets()) != 1 {
		if time.Now().After(deadline) {
			t.Fatalf("targets = %+v", env.w.ReviewTargets())
		}
		time.Sleep(time.Millisecond)
	}
	c := NewReviewCollector("o/r", []string{"alice", "factory"}, env.w, github.FetchPRReviews, NewRequestBudget(0, 0), clock.Now, env.logger)
	observe := func(check func(store.PRReviewObservation) bool) store.PRReviewObservation {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for {
			if o, ok := env.w.ReviewObservation(); ok {
				if p, ok := o.PR(outcomePR(7)); ok && check(p) {
					return p
				}
			}
			if time.Now().After(deadline) {
				o, _ := env.w.ReviewObservation()
				t.Fatalf("observation never matched: %+v", o)
			}
			time.Sleep(time.Millisecond)
		}
	}

	if rep := c.Collect(context.Background()); rep.Recorded != 1 {
		t.Fatalf("first pass = %+v", rep)
	}
	p := observe(func(p store.PRReviewObservation) bool { return p.HeadSHA == reviewHeadA })
	if at, ok := p.CurrentHumanReview(); !ok || !at.Equal(reviewAt(-50)) || p.Automated != 2 {
		t.Errorf("human review = %v, %v in %+v", at, ok, p)
	}

	moved := append(first, reviewJSON(4, "github-actions", "Bot", "2026-12-25T09:00:30Z", reviewHeadB))
	t.Setenv("REVIEWS_PR_7", reviewsResponse(t, reviewHeadB, 4, moved))
	clock.advance(time.Minute)
	c.Collect(context.Background())
	p = observe(func(p store.PRReviewObservation) bool { return p.HeadSHA == reviewHeadB })
	if _, ok := p.CurrentHumanReview(); ok {
		t.Error("the new head inherited the human review of the old head")
	}
	if at, ok := p.HumanReviewAt(reviewHeadA); !ok || !at.Equal(reviewAt(-50)) {
		t.Errorf("old head review = %v, %v", at, ok)
	}

	t.Setenv("REVIEWS_PR_7", reviewsResponse(t, reviewHeadA, 9, first))
	clock.advance(time.Minute)
	if rep := c.Collect(context.Background()); rep.Failed != 1 {
		t.Fatalf("partial pass = %+v", rep)
	}
	p = observe(func(p store.PRReviewObservation) bool { return p.Coverage.State == store.CoveragePartial })
	if p.HeadSHA != reviewHeadB || p.Automated != 3 || p.Coverage.CompleteAt == nil || !p.Coverage.CompleteAt.Equal(reviewAt(1)) {
		t.Errorf("partial read replaced the last complete observation: %+v", p)
	}

	testcmd.Write(fail, "")
	clock.advance(time.Minute)
	if rep := c.Collect(context.Background()); !rep.Limited {
		t.Fatalf("rate-limited pass = %+v", rep)
	}
	observe(func(p store.PRReviewObservation) bool { return p.Coverage.Reason == store.CoverageReasonRateLimited })
	clock.advance(30 * time.Second)
	if rep := c.Collect(context.Background()); rep.Checked != 0 {
		t.Errorf("pass during the backoff = %+v", rep)
	}
	if err := os.Remove(fail); err != nil {
		t.Fatal(err)
	}
	t.Setenv("REVIEWS_PR_7", reviewsResponse(t, reviewHeadB, 4, moved))
	clock.advance(30 * time.Second)
	if rep := c.Collect(context.Background()); rep.Checked != 1 || rep.Failed != 0 {
		t.Errorf("pass after the backoff = %+v", rep)
	}
	if got := strings.Fields(testcmd.Read(calls)); len(got) != 5 || got[0] != strconv.Itoa(7) {
		t.Errorf("gh calls = %v, want one per pass without a retry during the backoff", got)
	}

	env.close(5 * time.Second)
	data, err := os.ReadFile(env.store().ReviewsPath())
	if err != nil || strings.Contains(string(data), "private review text") || !strings.Contains(string(data), reviewHeadA) {
		t.Errorf("reviews.json = %s, %v", data, err)
	}
}
