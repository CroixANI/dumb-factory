package release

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

func responseKey(path string) string {
	return strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			return r
		}
		return '_'
	}, path)
}

func publicationGitHub(c testcmd.Command) int {
	path := c.Arg(1)
	testcmd.Append(c.File("calls.log"), strings.Join(c.Args, " ")+"\n")
	key := c.File(responseKey(path))
	if c.Arg(0) != "api" || len(c.Args) != 2 {
		fmt.Fprintln(os.Stderr, "gh: unexpected arguments")
		return 2
	}
	if testcmd.Exists(key + ".err") {
		fmt.Fprint(os.Stderr, testcmd.Read(key+".err"))
		return 1
	}
	if testcmd.Exists(key + ".json") {
		fmt.Print(testcmd.Read(key + ".json"))
		return 0
	}
	fmt.Fprintln(os.Stderr, "gh: unexpected request "+path)
	return 2
}

type fakeGH struct {
	t   *testing.T
	dir string
}

func installPublicationGH(t *testing.T) *fakeGH {
	t.Helper()
	dir := t.TempDir()
	testcmd.Install(t, filepath.Join(dir, "gh"), "publications")
	t.Setenv("PATH", dir)
	gh := &fakeGH{t: t, dir: dir}
	gh.respond(milestonesPage1, []any{})
	return gh
}

func (f *fakeGH) file(path string) string { return filepath.Join(f.dir, responseKey(path)) }

func (f *fakeGH) respond(path string, body any) {
	f.t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		f.t.Fatal(err)
	}
	_ = os.Remove(f.file(path) + ".err")
	testcmd.Write(f.file(path)+".json", string(raw))
}

func (f *fakeGH) fail(path, stderr string) {
	f.t.Helper()
	_ = os.Remove(f.file(path) + ".json")
	testcmd.Write(f.file(path)+".err", stderr)
}

func (f *fakeGH) calls() []string {
	f.t.Helper()
	log := filepath.Join(f.dir, "calls.log")
	if !testcmd.Exists(log) {
		return nil
	}
	out := strings.Split(strings.TrimSpace(testcmd.Read(log)), "\n")
	testcmd.Write(log, "")
	if len(out) == 1 && out[0] == "" {
		return nil
	}
	return out
}

const (
	releasesPage1 = "repos/o/r/releases?per_page=100&page=1"
	releasesPage2 = "repos/o/r/releases?per_page=100&page=2"
	runsPage1     = "repos/o/r/actions/workflows/release.yml/runs?per_page=100&page=1"

	milestonesPage1 = "repos/o/r/milestones?state=all&per_page=100&page=1"
)

func attemptPath(run, attempt int) string {
	return "repos/o/r/actions/runs/" + strconv.Itoa(run) + "/attempts/" + strconv.Itoa(attempt)
}

var pubT0 = time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

func stamp(minutes int) string {
	return pubT0.Add(time.Duration(minutes) * time.Minute).Format(time.RFC3339)
}

func ghRelease(id int, published int) map[string]any {
	tag := "release/0.0." + strconv.Itoa(id)
	r := map[string]any{
		"id": id, "tag_name": tag, "draft": published < 0, "prerelease": false,
		"created_at": stamp(published - 1), "html_url": "https://github.com/o/r/releases/tag/" + tag,
	}
	if published >= 0 {
		r["published_at"] = stamp(published)
	}
	return r
}

func ghRun(id, attempt, created int, conclusion string) map[string]any {
	return map[string]any{
		"id": id, "run_attempt": attempt, "workflow_id": 9, "path": ".github/workflows/release.yml",
		"display_title": "Release | release/0.0.1", "event": "push", "head_branch": "release/0.0.1",
		"head_sha": "abc", "status": "completed", "conclusion": conclusion,
		"created_at": stamp(created), "run_started_at": stamp(created + attempt), "updated_at": stamp(created + attempt + 1),
		"html_url": "https://github.com/o/r/actions/runs/" + strconv.Itoa(id) + "/attempts/" + strconv.Itoa(attempt),
	}
}

func ghRuns(runs ...map[string]any) map[string]any {
	items := make([]any, len(runs))
	for i, r := range runs {
		items[i] = r
	}
	return map[string]any{"total_count": len(runs), "workflow_runs": items}
}

type testClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *testClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func newCache(t *testing.T) *store.Writer {
	t.Helper()
	st, err := store.Open(t.TempDir(), "o", "r")
	if err != nil {
		t.Fatal(err)
	}
	w, err := store.NewWriter(st, store.Recovery{}, store.WriterOptions{Repository: "o/r"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = w.Close(ctx)
	})
	return w
}

func observedAt(t *testing.T, w *store.Writer, at time.Time) store.ReleaseObservation {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if o, ok := w.ReleaseObservation(); ok && o.ObservedAt.Equal(at) {
			return o
		}
		if time.Now().After(deadline) {
			t.Fatalf("observation at %s never cached", at)
		}
		time.Sleep(time.Millisecond)
	}
}

func newTestCollector(cache PublicationCache, clock *testClock, budget int) *PublicationCollector {
	return NewPublicationCollector(PublicationOptions{
		Owner: "o", Repo: "r", Source: github.NewClient(nil), Cache: cache,
		Now: clock.Now, Interval: 10 * time.Minute, MaxBackoff: time.Hour, AttemptBudget: budget,
	})
}

func TestPublicationCollectorCachesPaginatedMetadataAndRetentionGaps(t *testing.T) {
	gh := installPublicationGH(t)
	page := make([]any, 0, 100)
	for i := 1; i <= 100; i++ {
		page = append(page, ghRelease(i, 30+i))
	}
	gh.respond(releasesPage1, page)
	gh.respond(releasesPage2, []any{ghRelease(101, 200), ghRelease(102, -1)})
	gh.respond(runsPage1, ghRuns(ghRun(11, 3, 40, "success"), ghRun(12, 1, 50, "failure")))
	gh.fail(attemptPath(11, 1), "gh: Not Found (HTTP 404)\n")
	gh.respond(attemptPath(11, 2), ghRun(11, 2, 40, "failure"))

	cache := newCache(t)
	clock := &testClock{now: pubT0.Add(time.Hour)}
	c := newTestCollector(cache, clock, 0)
	ran, err := c.Refresh(context.Background())
	if !ran || err != nil {
		t.Fatalf("Refresh = %v, %v", ran, err)
	}
	obs := observedAt(t, cache, clock.Now())
	if len(obs.Releases) != 102 || obs.Coverage.Releases.State != store.CoverageComplete {
		t.Errorf("releases = %d, coverage %+v", len(obs.Releases), obs.Coverage.Releases)
	}
	if len(obs.Attempts) != 3 || obs.Coverage.ExpiredAttempts != 1 {
		t.Fatalf("attempts = %+v, expired %d", obs.Attempts, obs.Coverage.ExpiredAttempts)
	}
	if a, ok := obs.Attempt(store.AttemptKey{RunID: 11, Attempt: 2}); !ok || a.Conclusion != "failure" || a.DisplayTitle != "Release | release/0.0.1" {
		t.Errorf("rerun attempt = %+v, %v", a, ok)
	}
	if obs.Coverage.Attempts.State != store.CoveragePartial || obs.Coverage.Attempts.Reason != store.CoverageReasonRetention {
		t.Errorf("attempt coverage = %+v", obs.Coverage.Attempts)
	}
	if obs.Repository != "o/r" {
		t.Errorf("repository = %q", obs.Repository)
	}
	if got := gh.calls(); len(got) != 6 {
		t.Errorf("first refresh calls = %q", got)
	}

	clock.advance(9 * time.Minute)
	if ran, err := c.Refresh(context.Background()); ran || err != nil {
		t.Errorf("throttled Refresh = %v, %v", ran, err)
	}
	if got := gh.calls(); len(got) != 0 {
		t.Errorf("throttled refresh calls = %q", got)
	}

	clock.advance(time.Minute)
	if ran, err := c.Refresh(context.Background()); !ran || err != nil {
		t.Fatalf("second Refresh = %v, %v", ran, err)
	}
	observedAt(t, cache, clock.Now())
	for _, call := range gh.calls() {
		if strings.Contains(call, "/attempts/") {
			t.Errorf("refetched a cached or expired attempt: %s", call)
		}
	}
	if !c.NextRefresh().Equal(clock.Now().Add(10 * time.Minute)) {
		t.Errorf("next refresh = %s", c.NextRefresh())
	}
}

func TestPublicationCollectorKeepsCacheOnMissingPermissions(t *testing.T) {
	gh := installPublicationGH(t)
	gh.respond(releasesPage1, []any{ghRelease(1, 10)})
	gh.respond(runsPage1, ghRuns(ghRun(11, 1, 5, "success")))
	cache := newCache(t)
	clock := &testClock{now: pubT0.Add(time.Hour)}
	c := newTestCollector(cache, clock, 0)
	if _, err := c.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	first := observedAt(t, cache, clock.Now())
	if first.Coverage.Attempts.State != store.CoverageComplete {
		t.Fatalf("covered history = %+v", first.Coverage.Attempts)
	}

	gh.fail(releasesPage1, "gh: Resource not accessible by integration (HTTP 403)\n")
	gh.fail(runsPage1, "gh: Not Found (HTTP 404)\n")
	clock.advance(10 * time.Minute)
	ran, err := c.Refresh(context.Background())
	if !ran || !errors.Is(err, github.ErrForbidden) || !errors.Is(err, github.ErrNotFound) {
		t.Fatalf("Refresh = %v, %v", ran, err)
	}
	obs := observedAt(t, cache, clock.Now())
	if len(obs.Releases) != 1 || len(obs.Attempts) != 1 {
		t.Errorf("cached metadata lost: %+v", obs)
	}
	if c := obs.Coverage.Releases; c.State != store.CoverageUnavailable || c.Reason != store.CoverageReasonForbidden ||
		c.CompleteAt == nil || !c.CompleteAt.Equal(first.ObservedAt) {
		t.Errorf("release coverage = %+v", c)
	}
	if c := obs.Coverage.Attempts; c.State != store.CoverageUnavailable || c.Reason != store.CoverageReasonNotFound {
		t.Errorf("attempt coverage = %+v", c)
	}
	if !c.NextRefresh().Equal(clock.Now().Add(10 * time.Minute)) {
		t.Errorf("permission failure must not back off like a rate limit: %s", c.NextRefresh())
	}
}

func TestPublicationCollectorBacksOffOnRateLimits(t *testing.T) {
	gh := installPublicationGH(t)
	gh.fail(releasesPage1, "gh: API rate limit exceeded for user ID 1. (HTTP 403)\n")
	gh.respond(runsPage1, ghRuns())
	cache := newCache(t)
	clock := &testClock{now: pubT0}
	c := newTestCollector(cache, clock, 0)

	ran, err := c.Refresh(context.Background())
	if !ran || !errors.Is(err, github.ErrRateLimited) {
		t.Fatalf("Refresh = %v, %v", ran, err)
	}
	if got := gh.calls(); len(got) != 1 || !strings.Contains(got[0], "releases") {
		t.Errorf("rate-limited refresh continued with %q", got)
	}
	obs := observedAt(t, cache, clock.Now())
	for name, c := range map[string]store.SourceCoverage{
		"releases": obs.Coverage.Releases, "attempts": obs.Coverage.Attempts,
		"milestones": obs.Coverage.Milestones, "pull requests": obs.Coverage.PullRequests,
	} {
		if c.State != store.CoverageUnavailable || c.Reason != store.CoverageReasonRateLimited {
			t.Errorf("%s coverage = %+v", name, c)
		}
	}
	if want := clock.Now().Add(20 * time.Minute); !c.NextRefresh().Equal(want) {
		t.Errorf("first backoff = %s, want %s", c.NextRefresh(), want)
	}

	clock.advance(20 * time.Minute)
	gh.fail(releasesPage1, "gh: Too Many Requests (HTTP 429)\n")
	if _, err := c.Refresh(context.Background()); !errors.Is(err, github.ErrRateLimited) {
		t.Fatalf("second Refresh err = %v", err)
	}
	if want := clock.Now().Add(40 * time.Minute); !c.NextRefresh().Equal(want) {
		t.Errorf("second backoff = %s, want %s", c.NextRefresh(), want)
	}

	clock.advance(40 * time.Minute)
	gh.fail(releasesPage1, "gh: Too Many Requests (HTTP 429)\n")
	_, _ = c.Refresh(context.Background())
	if want := clock.Now().Add(time.Hour); !c.NextRefresh().Equal(want) {
		t.Errorf("capped backoff = %s, want %s", c.NextRefresh(), want)
	}

	clock.advance(time.Hour)
	gh.respond(releasesPage1, []any{})
	if _, err := c.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if want := clock.Now().Add(10 * time.Minute); !c.NextRefresh().Equal(want) {
		t.Errorf("recovered interval = %s, want %s", c.NextRefresh(), want)
	}
}

func TestPublicationCollectorSpreadsAttemptFetchesOverRefreshes(t *testing.T) {
	gh := installPublicationGH(t)
	gh.respond(releasesPage1, []any{})
	gh.respond(runsPage1, ghRuns(ghRun(11, 4, 5, "success")))
	for n := 1; n <= 3; n++ {
		gh.respond(attemptPath(11, n), ghRun(11, n, 5, "failure"))
	}
	cache := newCache(t)
	clock := &testClock{now: pubT0}
	c := newTestCollector(cache, clock, 2)

	if ran, err := c.Refresh(context.Background()); !ran || err != nil {
		t.Fatalf("Refresh = %v, %v", ran, err)
	}
	obs := observedAt(t, cache, clock.Now())
	if len(obs.Attempts) != 3 || obs.Coverage.Attempts.State != store.CoveragePartial || obs.Coverage.Attempts.Reason != store.CoverageReasonIncomplete {
		t.Fatalf("budgeted observation = %d attempts, %+v", len(obs.Attempts), obs.Coverage.Attempts)
	}
	gh.calls()

	clock.advance(10 * time.Minute)
	if _, err := c.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	obs = observedAt(t, cache, clock.Now())
	if len(obs.Attempts) != 4 || obs.Coverage.Attempts.State != store.CoverageComplete {
		t.Errorf("completed observation = %d attempts, %+v", len(obs.Attempts), obs.Coverage.Attempts)
	}
	var fetched []string
	for _, call := range gh.calls() {
		if strings.Contains(call, "/attempts/") {
			fetched = append(fetched, call)
		}
	}
	if len(fetched) != 1 || !strings.HasSuffix(fetched[0], attemptPath(11, 3)) {
		t.Errorf("second refresh fetched %q", fetched)
	}
}

func TestPublicationCollectorStopsAttemptFetchesOnFailure(t *testing.T) {
	gh := installPublicationGH(t)
	gh.respond(releasesPage1, []any{})
	gh.respond(runsPage1, ghRuns(ghRun(11, 3, 5, "success")))
	gh.fail(attemptPath(11, 1), "gh: API rate limit exceeded (HTTP 403)\n")
	cache := newCache(t)
	clock := &testClock{now: pubT0}
	c := newTestCollector(cache, clock, 0)

	ran, err := c.Refresh(context.Background())
	if !ran || !errors.Is(err, github.ErrRateLimited) {
		t.Fatalf("Refresh = %v, %v", ran, err)
	}
	obs := observedAt(t, cache, clock.Now())
	if obs.Coverage.Attempts.State != store.CoveragePartial || obs.Coverage.Attempts.Reason != store.CoverageReasonRateLimited || len(obs.Attempts) != 1 {
		t.Errorf("observation = %+v", obs)
	}
	for _, call := range gh.calls() {
		if strings.HasSuffix(call, attemptPath(11, 2)) || strings.Contains(call, "milestone") {
			t.Errorf("kept fetching after a rate limit: %s", call)
		}
	}
	if c := obs.Coverage.Milestones; c.State != store.CoverageUnavailable || c.Reason != store.CoverageReasonRateLimited {
		t.Errorf("milestone coverage = %+v", c)
	}
	if want := clock.Now().Add(20 * time.Minute); !c.NextRefresh().Equal(want) {
		t.Errorf("next refresh = %s, want %s", c.NextRefresh(), want)
	}
}

func TestPublicationCollectorIgnoresCancelledRefresh(t *testing.T) {
	installPublicationGH(t)
	cache := newCache(t)
	clock := &testClock{now: pubT0}
	c := newTestCollector(cache, clock, 0)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	ran, err := c.Refresh(ctx)
	if ran || !errors.Is(err, context.Canceled) {
		t.Fatalf("Refresh = %v, %v", ran, err)
	}
	if _, ok := cache.ReleaseObservation(); ok {
		t.Error("cancelled refresh recorded an observation")
	}
	if !c.NextRefresh().IsZero() {
		t.Errorf("cancelled refresh throttled the next one until %s", c.NextRefresh())
	}
}

type blockingSource struct {
	entered chan struct{}
	release chan struct{}
	calls   int
	mu      sync.Mutex
}

func (b *blockingSource) ListReleases(context.Context, string, string) ([]github.Release, error) {
	b.mu.Lock()
	b.calls++
	b.mu.Unlock()
	b.entered <- struct{}{}
	<-b.release
	return nil, nil
}

func (b *blockingSource) ListWorkflowRuns(context.Context, string, string, string) ([]github.WorkflowRunAttempt, error) {
	return nil, nil
}

func (b *blockingSource) GetWorkflowRunAttempt(context.Context, string, string, int64, int) (github.WorkflowRunAttempt, error) {
	return github.WorkflowRunAttempt{}, errors.New("unexpected attempt fetch")
}

func (b *blockingSource) ListReleaseMilestones(context.Context, string, string) ([]github.ReleaseMilestone, error) {
	return nil, nil
}

func (b *blockingSource) ListMergedMilestonePullRequests(context.Context, string, string, int, int) ([]github.MergedPullRequest, error) {
	return nil, errors.New("unexpected pull request fetch")
}

func (b *blockingSource) ListOpenPRs(context.Context, string, string) ([]github.PullRequest, error) {
	return nil, errors.New("unexpected open pull request listing")
}

func TestPublicationCollectorCoalescesConcurrentRefreshes(t *testing.T) {
	src := &blockingSource{entered: make(chan struct{}), release: make(chan struct{})}
	cache := newCache(t)
	clock := &testClock{now: pubT0}
	c := NewPublicationCollector(PublicationOptions{Owner: "o", Repo: "r", Source: src, Cache: cache, Now: clock.Now})
	done := make(chan bool)
	go func() {
		ran, _ := c.Refresh(context.Background())
		done <- ran
	}()
	<-src.entered
	if ran, err := c.Refresh(context.Background()); ran || err != nil {
		t.Errorf("overlapping Refresh = %v, %v", ran, err)
	}
	close(src.release)
	if !<-done {
		t.Error("first refresh did not run")
	}
	if src.calls != 1 {
		t.Errorf("source calls = %d", src.calls)
	}
	if !c.NextRefresh().Equal(pubT0.Add(DefaultPublicationRefresh)) {
		t.Errorf("default interval not applied: %s", c.NextRefresh())
	}
}

func TestPublicationCollectorWithoutCache(t *testing.T) {
	c := NewPublicationCollector(PublicationOptions{Owner: "o", Repo: "r", Source: &blockingSource{}})
	if ran, err := c.Refresh(context.Background()); ran || err != nil {
		t.Errorf("Refresh without cache = %v, %v", ran, err)
	}
}
