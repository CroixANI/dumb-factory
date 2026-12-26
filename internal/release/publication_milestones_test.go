package release

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"testing"
	"time"

	"dumb-factory/internal/github"
	"dumb-factory/internal/store"
)

type milestoneSource struct {
	releases   []github.Release
	releaseErr error
	onReleases func()
	runsErr    error
	milestones []github.ReleaseMilestone
	listErr    error
	merged     map[int][]github.MergedPullRequest
	readErr    map[int]error
	onRead     func()
	openPRs    []github.PullRequest
	openPRsErr error
	onOpenPRs  func()
	runs       int
	listings   int
	prListings int
	reads      []int
}

func (s *milestoneSource) ListReleases(context.Context, string, string) ([]github.Release, error) {
	if s.onReleases != nil {
		s.onReleases()
	}
	return s.releases, s.releaseErr
}

func (s *milestoneSource) ListWorkflowRuns(context.Context, string, string, string) ([]github.WorkflowRunAttempt, error) {
	s.runs++
	return nil, s.runsErr
}

func (s *milestoneSource) GetWorkflowRunAttempt(context.Context, string, string, int64, int) (github.WorkflowRunAttempt, error) {
	return github.WorkflowRunAttempt{}, errors.New("unexpected attempt fetch")
}

func (s *milestoneSource) ListReleaseMilestones(_ context.Context, owner, repo string) ([]github.ReleaseMilestone, error) {
	if owner != "Example-Org" || repo != "Widget-App" {
		return nil, errors.New("unexpected repository " + owner + "/" + repo)
	}
	s.listings++
	return s.milestones, s.listErr
}

func (s *milestoneSource) ListMergedMilestonePullRequests(_ context.Context, owner, repo string, milestone, assignedItems int) ([]github.MergedPullRequest, error) {
	if owner != "Example-Org" || repo != "Widget-App" {
		return nil, errors.New("unexpected repository " + owner + "/" + repo)
	}
	if want := s.assignedItems(milestone); assignedItems != want {
		return nil, fmt.Errorf("milestone %d read with %d assigned items, want %d", milestone, assignedItems, want)
	}
	s.reads = append(s.reads, milestone)
	if s.onRead != nil {
		s.onRead()
	}
	if err := s.readErr[milestone]; err != nil {
		return nil, err
	}
	return append([]github.MergedPullRequest{}, s.merged[milestone]...), nil
}

func (s *milestoneSource) ListOpenPRs(_ context.Context, owner, repo string) ([]github.PullRequest, error) {
	if owner != "Example-Org" || repo != "Widget-App" {
		return nil, errors.New("unexpected repository " + owner + "/" + repo)
	}
	s.prListings++
	if s.onOpenPRs != nil {
		s.onOpenPRs()
	}
	return s.openPRs, s.openPRsErr
}

func (s *milestoneSource) assignedItems(milestone int) int {
	for _, m := range s.milestones {
		if m.Number == milestone {
			return m.OpenIssues + m.ClosedIssues
		}
	}
	return -1
}

func (s *milestoneSource) takeReads() []int {
	reads := s.reads
	s.reads = nil
	return reads
}

func newMilestoneSource(versions int) *milestoneSource {
	s := &milestoneSource{merged: map[int][]github.MergedPullRequest{}, readErr: map[int]error{}}
	for i := 1; i <= versions; i++ {
		tag := "release/0.0." + strconv.Itoa(i)
		published := pubT0.Add(time.Duration(i) * time.Minute)
		s.releases = append(s.releases, github.Release{ID: int64(i), Tag: tag, CreatedAt: published, PublishedAt: &published})
		s.milestones = append(s.milestones, github.ReleaseMilestone{
			Number: i, Title: tag + " Notes", State: "closed", ClosedIssues: 1, ClosedAt: &published,
			URL: "https://github.com/Example-Org/Widget-App/milestone/" + strconv.Itoa(i),
		})
		s.merged[i] = []github.MergedPullRequest{{Number: 100 + i, URL: "https://github.com/Example-Org/Widget-App/pull/" + strconv.Itoa(100+i), MergedAt: published}}
	}
	return s
}

type milestoneHarness struct {
	t     *testing.T
	st    *store.Store
	w     *store.Writer
	clock *testClock
	c     *PublicationCollector
	src   *milestoneSource
}

func newMilestoneHarness(t *testing.T, src *milestoneSource, budget int) *milestoneHarness {
	t.Helper()
	st, err := store.Open(t.TempDir(), "Example-Org", "Widget-App")
	if err != nil {
		t.Fatal(err)
	}
	h := &milestoneHarness{t: t, st: st, clock: &testClock{now: pubT0.Add(time.Hour)}, src: src}
	h.start(budget)
	t.Cleanup(h.stop)
	return h
}

func (h *milestoneHarness) start(budget int) {
	h.t.Helper()
	w, err := store.NewWriter(h.st, store.Recovery{}, store.WriterOptions{Repository: "Example-Org/Widget-App"})
	if err != nil {
		h.t.Fatal(err)
	}
	h.w = w
	h.c = NewPublicationCollector(PublicationOptions{
		Owner: "Example-Org", Repo: "Widget-App", Source: h.src, Cache: w, Now: h.clock.Now,
		Interval: 10 * time.Minute, MaxBackoff: time.Hour, MilestoneBudget: budget,
	})
}

func (h *milestoneHarness) stop() {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := h.w.Close(ctx); err != nil {
		h.t.Errorf("close writer: %v", err)
	}
}

func (h *milestoneHarness) refresh(want error) store.ReleaseOutcomes {
	h.t.Helper()
	h.clock.advance(time.Hour)
	ran, err := h.c.Refresh(context.Background())
	if !ran || !errors.Is(err, want) {
		h.t.Fatalf("Refresh = %v, %v, want error %v", ran, err, want)
	}
	observedAt(h.t, h.w, h.clock.Now())
	out, _ := h.w.ReleaseOutcomes()
	return out
}

func wantCoverage(t *testing.T, name string, got store.SourceCoverage, state, reason string) {
	t.Helper()
	if got.State != state || got.Reason != reason {
		t.Errorf("%s coverage = %+v, want %s %s", name, got, state, reason)
	}
}

func TestMilestoneCollectionReadsUnchangedMilestonesOnce(t *testing.T) {
	src := newMilestoneSource(2)
	src.merged[2] = nil
	src.milestones = append(src.milestones, github.ReleaseMilestone{Number: 3, Title: "release/0.0.3", State: "open", OpenIssues: 4})
	h := newMilestoneHarness(t, src, 0)

	got := h.refresh(nil)
	if reads := src.takeReads(); !slices.Equal(reads, []int{2, 1}) {
		t.Errorf("first refresh read %v, want only milestones of known versions", reads)
	}
	v := versionOutcome(t, got, "release/0.0.1")
	if v.Milestone == nil || v.Milestone.Title != "release/0.0.1 Notes" || len(v.PullRequests) != 1 || v.PullRequests[0].Number != 101 {
		t.Errorf("release/0.0.1 = %+v", v)
	}
	if empty := versionOutcome(t, got, "release/0.0.2"); empty.PullRequests == nil || len(empty.PullRequests) != 0 {
		t.Errorf("release without merged pull requests = %#v", empty.PullRequests)
	}
	wantCoverage(t, "milestone", got.Coverage.Milestones, store.CoverageComplete, "")
	wantCoverage(t, "pull request", got.Coverage.PullRequests, store.CoverageComplete, "")

	again := h.refresh(nil)
	h.stop()
	h.start(0)
	restarted := h.refresh(nil)
	if reads := src.takeReads(); len(reads) != 0 || src.listings != 3 {
		t.Errorf("unchanged milestones read again: %v after %d listings", reads, src.listings)
	}
	if !reflect.DeepEqual(again.Versions, got.Versions) || !reflect.DeepEqual(restarted.Versions, got.Versions) {
		t.Errorf("versions changed without new data: %+v, then %+v", again.Versions, restarted.Versions)
	}
}

func TestMilestoneCollectionReadsChangedMilestonesAgain(t *testing.T) {
	src := newMilestoneSource(1)
	h := newMilestoneHarness(t, src, 0)
	h.refresh(nil)
	src.takeReads()

	src.milestones[0].ClosedIssues++
	src.merged[1] = append(src.merged[1], github.MergedPullRequest{Number: 150, MergedAt: pubT0})
	got := versionOutcome(t, h.refresh(nil), "release/0.0.1")
	if len(got.PullRequests) != 2 || got.PullRequests[0].Number != 150 || !slices.Equal(src.takeReads(), []int{1}) {
		t.Errorf("after a changed count = %+v", got)
	}

	src.milestones[0].State, src.milestones[0].ClosedAt = "open", nil
	failure := errors.New("connection reset")
	src.readErr[1] = failure
	out := h.refresh(failure)
	if v := versionOutcome(t, out, "release/0.0.1"); v.Milestone == nil || v.PullRequests != nil {
		t.Errorf("reopened milestone with a failed read = %+v, want no outdated list", v)
	}
	wantCoverage(t, "pull request", out.Coverage.PullRequests, store.CoveragePartial, store.CoverageReasonError)
	wantCoverage(t, "release", out.Coverage.Releases, store.CoverageComplete, "")

	delete(src.readErr, 1)
	if v := versionOutcome(t, h.refresh(nil), "release/0.0.1"); len(v.PullRequests) != 2 {
		t.Errorf("recovered read = %+v", v)
	}
}

func TestMilestoneCollectionKeepsDataWhenTheListingFails(t *testing.T) {
	src := newMilestoneSource(1)
	h := newMilestoneHarness(t, src, 0)
	first := h.refresh(nil)
	src.takeReads()
	src.listErr = github.ErrForbidden
	got := h.refresh(github.ErrForbidden)
	if !reflect.DeepEqual(got.Versions, first.Versions) || len(src.takeReads()) != 0 {
		t.Errorf("versions = %+v, want the last complete data", got.Versions)
	}
	wantCoverage(t, "milestone", got.Coverage.Milestones, store.CoverageUnavailable, store.CoverageReasonForbidden)
	wantCoverage(t, "pull request", got.Coverage.PullRequests, store.CoverageUnavailable, store.CoverageReasonForbidden)
	wantCoverage(t, "release", got.Coverage.Releases, store.CoverageComplete, "")
	src.listErr = nil
	if h.refresh(nil); len(src.takeReads()) != 0 {
		t.Error("an unchanged milestone was read again after a failed listing")
	}
}

func TestMilestoneCollectionSpreadsReadsWithoutStarvation(t *testing.T) {
	src := newMilestoneSource(5)
	src.readErr[5], src.readErr[4] = github.ErrIncomplete, github.ErrIncomplete
	h := newMilestoneHarness(t, src, 2)
	for i, want := range [][]int{{5, 4}, {3, 2}, {1, 5}, {4, 5}} {
		var wantErr error
		if slices.Contains(want, 5) || slices.Contains(want, 4) {
			wantErr = github.ErrIncomplete
		}
		got := h.refresh(wantErr)
		if reads := src.takeReads(); !slices.Equal(reads, want) {
			t.Errorf("refresh %d read %v, want %v", i+1, reads, want)
		}
		wantCoverage(t, "pull request", got.Coverage.PullRequests, store.CoveragePartial, store.CoverageReasonIncomplete)
	}
	src.readErr = nil
	got := h.refresh(nil)
	wantCoverage(t, "pull request", got.Coverage.PullRequests, store.CoverageComplete, "")
	for _, v := range got.Versions {
		if len(v.PullRequests) != 1 {
			t.Errorf("%s = %+v", v.Tag, v)
		}
	}
}

func TestMilestoneCollectionUsesTheDefaultBudget(t *testing.T) {
	src := newMilestoneSource(DefaultMilestoneBudget + 2)
	h := newMilestoneHarness(t, src, 0)
	got := h.refresh(nil)
	if reads := src.takeReads(); len(reads) != DefaultMilestoneBudget {
		t.Errorf("reads = %v", reads)
	}
	if v := versionOutcome(t, got, "release/0.0.1"); v.Milestone == nil || v.PullRequests != nil {
		t.Errorf("postponed milestone = %+v", v)
	}
	wantCoverage(t, "pull request", got.Coverage.PullRequests, store.CoveragePartial, store.CoverageReasonIncomplete)
}

func TestMilestoneCollectionBacksOffOnRateLimits(t *testing.T) {
	src := newMilestoneSource(3)
	src.listErr = github.ErrRateLimited
	h := newMilestoneHarness(t, src, 0)
	got := h.refresh(github.ErrRateLimited)
	if len(src.takeReads()) != 0 {
		t.Error("kept reading after a rate-limited listing")
	}
	wantCoverage(t, "milestone", got.Coverage.Milestones, store.CoverageUnavailable, store.CoverageReasonRateLimited)
	if want := h.clock.Now().Add(20 * time.Minute); !h.c.NextRefresh().Equal(want) {
		t.Errorf("next refresh = %s, want %s", h.c.NextRefresh(), want)
	}

	src.listErr = nil
	src.readErr[2] = github.ErrRateLimited
	got = h.refresh(github.ErrRateLimited)
	if reads := src.takeReads(); !slices.Equal(reads, []int{3, 2}) {
		t.Errorf("reads = %v, want none after the rate limit", reads)
	}
	if v := versionOutcome(t, got, "release/0.0.3"); len(v.PullRequests) != 1 {
		t.Errorf("list read before the rate limit = %+v", v)
	}
	wantCoverage(t, "milestone", got.Coverage.Milestones, store.CoverageComplete, "")
	wantCoverage(t, "pull request", got.Coverage.PullRequests, store.CoveragePartial, store.CoverageReasonRateLimited)
	if want := h.clock.Now().Add(40 * time.Minute); !h.c.NextRefresh().Equal(want) {
		t.Errorf("next refresh = %s, want %s", h.c.NextRefresh(), want)
	}
}

func TestMilestoneCollectionIsIndependentOfWorkflowRuns(t *testing.T) {
	src := newMilestoneSource(1)
	src.runsErr = github.ErrNotFound
	h := newMilestoneHarness(t, src, 0)
	got := h.refresh(github.ErrNotFound)
	if v := versionOutcome(t, got, "release/0.0.1"); v.Milestone == nil || len(v.PullRequests) != 1 {
		t.Errorf("version without workflow runs = %+v", v)
	}
	src.takeReads()
	src.milestones[0].ClosedIssues++
	src.releaseErr, src.runsErr = github.ErrForbidden, nil
	if h.refresh(github.ErrForbidden); !slices.Equal(src.takeReads(), []int{1}) {
		t.Error("a cached version was not used while releases are unreadable")
	}
	src.runsErr = github.ErrRateLimited
	listings := src.listings
	got = h.refresh(github.ErrRateLimited)
	if src.listings != listings {
		t.Error("milestones were listed after a rate limit")
	}
	wantCoverage(t, "milestone", got.Coverage.Milestones, store.CoverageUnavailable, store.CoverageReasonRateLimited)
}

func TestMilestoneCollectionDoesNotRetryOversizedLists(t *testing.T) {
	src := newMilestoneSource(1)
	src.merged[1] = nil
	for i := 0; i <= store.MaxMilestonePullRequests; i++ {
		src.merged[1] = append(src.merged[1], github.MergedPullRequest{Number: i + 1, MergedAt: pubT0})
	}
	h := newMilestoneHarness(t, src, 0)
	for range [2]struct{}{} {
		got := h.refresh(nil)
		if v := versionOutcome(t, got, "release/0.0.1"); v.Milestone == nil || v.PullRequests != nil {
			t.Errorf("oversized release = %d pull requests", len(v.PullRequests))
		}
		wantCoverage(t, "pull request", got.Coverage.PullRequests, store.CoveragePartial, store.CoverageReasonLimit)
	}
	src.milestones[0].ClosedIssues--
	src.merged[1] = src.merged[1][1:]
	got := h.refresh(nil)
	if reads := src.takeReads(); !slices.Equal(reads, []int{1, 1}) {
		t.Errorf("reads = %v, want one per milestone state", reads)
	}
	wantCoverage(t, "pull request", got.Coverage.PullRequests, store.CoverageComplete, "")
}

func TestMilestoneCollectionDiscardsACancelledRead(t *testing.T) {
	src := newMilestoneSource(4)
	h := newMilestoneHarness(t, src, 2)
	ctx, cancel := context.WithCancel(context.Background())
	src.onRead = func() {
		if len(src.reads) == 2 {
			cancel()
		}
	}
	if ran, err := h.c.Refresh(ctx); ran || !errors.Is(err, context.Canceled) {
		t.Fatalf("Refresh = %v, %v", ran, err)
	}
	if reads := src.takeReads(); !slices.Equal(reads, []int{4, 3}) {
		t.Errorf("reads before cancellation = %v", reads)
	}
	if _, ok := h.w.ReleaseObservation(); ok || !h.c.NextRefresh().IsZero() {
		t.Error("a cancelled refresh was recorded or throttled")
	}
	src.onRead = nil
	h.refresh(nil)
	if reads := src.takeReads(); !slices.Equal(reads, []int{4, 3}) {
		t.Errorf("reads = %v, want the order of the cancelled refresh", reads)
	}
}

func TestPublicationCollectionStopsBetweenStagesWhenCancelled(t *testing.T) {
	src := newMilestoneSource(1)
	h := newMilestoneHarness(t, src, 0)
	ctx, cancel := context.WithCancel(context.Background())
	src.onReleases = cancel
	if ran, err := h.c.Refresh(ctx); ran || !errors.Is(err, context.Canceled) {
		t.Fatalf("Refresh = %v, %v", ran, err)
	}
	if src.runs != 0 || src.listings != 0 || len(src.reads) != 0 {
		t.Errorf("requests after cancellation: %d run lists, %d milestone lists, reads %v", src.runs, src.listings, src.reads)
	}
}
