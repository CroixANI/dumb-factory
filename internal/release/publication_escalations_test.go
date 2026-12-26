package release

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/delivery"
	"dumb-factory/internal/github"
	"dumb-factory/internal/store"
)

const (
	heldTag    = "release/0.0.5"
	heldReason = "automation stopped on the archive pull request"

	validArchivePR = `{"number":70,"html_url":"https://github.com/example-org/widget-app/pull/70",` +
		`"head":{"ref":"spec/archive-milestone-5","repo":{"full_name":"example-org/widget-app"}},` +
		`"base":{"ref":"main"},"labels":[{"name":"agent:claude"},{"name":"Automation-Stopped"}]}`
)

func listedPRs(t *testing.T, items ...string) []github.PullRequest {
	t.Helper()
	client := github.NewClient(func(context.Context, ...string) (string, error) {
		return "[" + strings.Join(items, ",") + "]", nil
	})
	prs, err := client.ListOpenPRs(context.Background(), "Example-Org", "Widget-App")
	if err != nil {
		t.Fatal(err)
	}
	return prs
}

func newHoldSource(t *testing.T, items ...string) *milestoneSource {
	t.Helper()
	src := newMilestoneSource(1)
	src.milestones = append(src.milestones,
		github.ReleaseMilestone{Number: 4, Title: "release/0.0.4", State: "closed", ClosedIssues: 1, ClosedAt: &pubT0},
		github.ReleaseMilestone{Number: 5, Title: heldTag + " Factory Panel", State: "open", ClosedIssues: 3},
	)
	src.openPRs = listedPRs(t, items...)
	return src
}

func escalatedTags(o store.ReleaseOutcomes) []string {
	var tags []string
	for _, v := range o.Versions {
		if v.State == store.ReleaseStateEscalated {
			tags = append(tags, v.Tag)
		}
	}
	return tags
}

func TestHoldCollectionCountsOnlyHeldArchivePullRequests(t *testing.T) {
	task := strings.Replace(validArchivePR, "spec/archive-milestone-5", "feat/issue-5", 1)
	cases := map[string]struct {
		pr   string
		held bool
	}{
		"automation stopped":   {validArchivePR, true},
		"needs human review":   {strings.Replace(validArchivePR, "Automation-Stopped", "needs-human-review", 1), true},
		"no hold label":        {strings.Replace(validArchivePR, "Automation-Stopped", "archive", 1), false},
		"no labels":            {strings.Replace(validArchivePR, `{"name":"agent:claude"},{"name":"Automation-Stopped"}`, "", 1), false},
		"task pull request":    {task, false},
		"task of a milestone":  {strings.TrimSuffix(task, "}") + `,"milestone":{"number":5}}`, false},
		"fork":                 {strings.Replace(validArchivePR, `"full_name":"example-org/`, `"full_name":"someone/`, 1), false},
		"deleted fork":         {strings.Replace(validArchivePR, `{"full_name":"example-org/widget-app"}`, "null", 1), false},
		"other base":           {strings.Replace(validArchivePR, `"ref":"main"`, `"ref":"develop"`, 1), false},
		"closed milestone":     {strings.Replace(validArchivePR, "milestone-5", "milestone-4", 1), false},
		"unknown milestone":    {strings.Replace(validArchivePR, "milestone-5", "milestone-9", 1), false},
		"similar branch name":  {strings.Replace(validArchivePR, "milestone-5", "milestone-05", 1), false},
		"malformed, not ours":  {`{"number":71,"head":{"ref":"feat/issue-3"}}`, false},
		"malformed, no labels": {strings.Replace(strings.Replace(validArchivePR, `"ref":"main"`, `"ref":"develop"`, 1), `"labels"`, `"names"`, 1), false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			src := newHoldSource(t, tc.pr)
			h := newMilestoneHarness(t, src, 0)
			got := h.refresh(nil)
			var want []string
			if tc.held {
				want = []string{heldTag}
			}
			if tags := escalatedTags(got); !slices.Equal(tags, want) {
				t.Errorf("escalated = %v, want %v", tags, want)
			}
			if got.Counts.Escalated == nil || *got.Counts.Escalated != len(want) || src.prListings != 1 {
				t.Errorf("counts = %+v after %d listings", got.Counts, src.prListings)
			}
			wantCoverage(t, "escalation", got.Coverage.Escalations, store.CoverageComplete, "")
			wantReads := []int{1}
			if tc.held {
				wantReads = []int{5, 1}
				if v := versionOutcome(t, got, heldTag); v.EscalationReason != heldReason || v.Milestone == nil || v.PullRequests == nil {
					t.Errorf("version = %+v", v)
				}
			}
			if reads := src.takeReads(); !slices.Equal(reads, wantReads) {
				t.Errorf("milestone reads = %v, want %v", reads, wantReads)
			}
		})
	}
}

func TestHoldCollectionFollowsTheLabel(t *testing.T) {
	src := newHoldSource(t, validArchivePR)
	h := newMilestoneHarness(t, src, 0)
	first := versionOutcome(t, h.refresh(nil), heldTag)
	seen := h.clock.Now()
	if again := versionOutcome(t, h.refresh(nil), heldTag); !first.LatestAt.Equal(seen) || !again.LatestAt.Equal(seen) {
		t.Errorf("hold seen at %v, then at %v, want %v", first.LatestAt, again.LatestAt, seen)
	}
	src.openPRs = nil
	if got := h.refresh(nil); len(escalatedTags(got)) != 0 || *got.Counts.Escalated != 0 {
		t.Errorf("outcomes after the archive pull request closed = %+v", got)
	}
}

func TestHoldCollectionSkipsTheListingWithoutOpenReleaseMilestones(t *testing.T) {
	src := newMilestoneSource(2)
	src.milestones = append(src.milestones, github.ReleaseMilestone{Number: 9, Title: "release/next", State: "open", OpenIssues: 1})
	src.openPRsErr = errors.New("unexpected request")
	got := newMilestoneHarness(t, src, 0).refresh(nil)
	if src.prListings != 0 || got.Counts.Escalated == nil || *got.Counts.Escalated != 0 {
		t.Errorf("%d listings, counts %+v", src.prListings, got.Counts)
	}
	wantCoverage(t, "escalation", got.Coverage.Escalations, store.CoverageComplete, "")
}

func TestHoldCollectionKeepsHoldsWhenTheReadFails(t *testing.T) {
	without := func(old, replacement string) string { return strings.Replace(validArchivePR, old, replacement, 1) }
	failure := errors.New("connection reset")
	cases := map[string]struct {
		pr     string
		err    error
		want   error
		reason string
	}{
		"request failed":       {err: failure, want: failure, reason: store.CoverageReasonError},
		"forbidden":            {err: github.ErrForbidden, want: github.ErrForbidden, reason: store.CoverageReasonForbidden},
		"no head branch":       {pr: `{"number":71}`, want: github.ErrIncomplete, reason: store.CoverageReasonIncomplete},
		"no head repository":   {pr: without(`"repo"`, `"repository"`), want: github.ErrIncomplete, reason: store.CoverageReasonIncomplete},
		"nameless repository":  {pr: without(`{"full_name":"example-org/widget-app"}`, "{}"), want: github.ErrIncomplete, reason: store.CoverageReasonIncomplete},
		"repository of a type": {pr: without(`{"full_name":"example-org/widget-app"}`, "7"), want: github.ErrIncomplete, reason: store.CoverageReasonIncomplete},
		"no base branch":       {pr: without(`"base":{"ref":"main"}`, `"base":{}`), want: github.ErrIncomplete, reason: store.CoverageReasonIncomplete},
		"no labels":            {pr: without(`"labels"`, `"names"`), want: github.ErrIncomplete, reason: store.CoverageReasonIncomplete},
		"nameless label":       {pr: without(`{"name":"Automation-Stopped"}`, "{}"), want: github.ErrIncomplete, reason: store.CoverageReasonIncomplete},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			src := newHoldSource(t, validArchivePR)
			never := newMilestoneHarness(t, newHoldSource(t), 0)
			h := newMilestoneHarness(t, src, 0)
			h.refresh(nil)
			src.takeReads()
			src.openPRsErr = tc.err
			if tc.pr != "" {
				src.openPRs = listedPRs(t, tc.pr)
			}
			src.milestones[0].ClosedIssues++
			got := h.refresh(tc.want)
			if tags := escalatedTags(got); !slices.Equal(tags, []string{heldTag}) || *got.Counts.Escalated != 1 {
				t.Errorf("escalated = %v, counts %+v", tags, got.Counts)
			}
			wantCoverage(t, "escalation", got.Coverage.Escalations, store.CoverageUnavailable, tc.reason)
			wantCoverage(t, "pull request", got.Coverage.PullRequests, store.CoverageComplete, "")
			if reads := src.takeReads(); !slices.Equal(reads, []int{1}) {
				t.Errorf("milestone reads = %v, want them to continue", reads)
			}
			if want := h.clock.Now().Add(10 * time.Minute); !h.c.NextRefresh().Equal(want) {
				t.Errorf("next refresh = %s, want %s", h.c.NextRefresh(), want)
			}

			never.src.openPRs, never.src.openPRsErr = src.openPRs, src.openPRsErr
			if first := never.refresh(tc.want); first.Counts.Escalated != nil {
				t.Errorf("a failed first read reported %d escalations", *first.Counts.Escalated)
			}
		})
	}
}

func TestHoldCollectionBacksOffOnRateLimits(t *testing.T) {
	src := newHoldSource(t)
	src.openPRsErr = github.ErrRateLimited
	h := newMilestoneHarness(t, src, 0)
	got := h.refresh(github.ErrRateLimited)
	if reads := src.takeReads(); len(reads) != 0 {
		t.Errorf("milestone reads after a rate limit = %v", reads)
	}
	wantCoverage(t, "milestone", got.Coverage.Milestones, store.CoverageComplete, "")
	wantCoverage(t, "escalation", got.Coverage.Escalations, store.CoverageUnavailable, store.CoverageReasonRateLimited)
	wantCoverage(t, "pull request", got.Coverage.PullRequests, store.CoverageUnavailable, store.CoverageReasonRateLimited)
	if want := h.clock.Now().Add(20 * time.Minute); !h.c.NextRefresh().Equal(want) {
		t.Errorf("next refresh = %s, want %s", h.c.NextRefresh(), want)
	}
}

func TestHoldCollectionIsUnavailableWhenAnEarlierStageStopsIt(t *testing.T) {
	cases := map[string]struct {
		fail   func(*milestoneSource)
		want   error
		reason string
	}{
		"rate-limited releases": {func(s *milestoneSource) { s.releaseErr = github.ErrRateLimited }, github.ErrRateLimited, store.CoverageReasonRateLimited},
		"rate-limited runs":     {func(s *milestoneSource) { s.runsErr = github.ErrRateLimited }, github.ErrRateLimited, store.CoverageReasonRateLimited},
		"failed milestones":     {func(s *milestoneSource) { s.listErr = github.ErrForbidden }, github.ErrForbidden, store.CoverageReasonForbidden},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			src := newHoldSource(t, validArchivePR)
			h := newMilestoneHarness(t, src, 0)
			h.refresh(nil)
			tc.fail(src)
			got := h.refresh(tc.want)
			if tags := escalatedTags(got); !slices.Equal(tags, []string{heldTag}) || src.prListings != 1 {
				t.Errorf("escalated = %v after %d listings", tags, src.prListings)
			}
			wantCoverage(t, "escalation", got.Coverage.Escalations, store.CoverageUnavailable, tc.reason)
		})
	}
}

func TestHoldCollectionStopsWhenCancelled(t *testing.T) {
	src := newHoldSource(t, validArchivePR)
	h := newMilestoneHarness(t, src, 0)
	ctx, cancel := context.WithCancel(context.Background())
	src.onOpenPRs = cancel
	if ran, err := h.c.Refresh(ctx); ran || !errors.Is(err, context.Canceled) {
		t.Fatalf("Refresh = %v, %v", ran, err)
	}
	if _, ok := h.w.ReleaseObservation(); ok || len(src.takeReads()) != 0 || !h.c.NextRefresh().IsZero() {
		t.Error("a cancelled refresh went on, was recorded or was throttled")
	}
}

type stallHarness struct {
	t      *testing.T
	st     *store.Store
	w      *store.Writer
	m      *Reconciler
	f      *fakeLifecycle
	clock  *retryClock
	closed bool
}

func newStallHarness(t *testing.T) *stallHarness {
	t.Helper()
	st, err := store.Open(t.TempDir(), "Example-Org", "Widget-App")
	if err != nil {
		t.Fatal(err)
	}
	w, err := store.NewWriter(st, store.Recovery{}, store.WriterOptions{Repository: "Example-Org/Widget-App"})
	if err != nil {
		t.Fatal(err)
	}
	f, m, clock := failingArchive(t, time.Minute)
	m.tele = delivery.NewTelemetry(w, discardLogger(), nil)
	h := &stallHarness{t: t, st: st, w: w, m: m, f: f, clock: clock}
	t.Cleanup(h.close)
	return h
}

func (h *stallHarness) close() {
	if h.closed {
		return
	}
	h.closed = true
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := h.w.Close(ctx); err != nil {
		h.t.Errorf("close writer: %v", err)
	}
}

func (h *stallHarness) fail(times int) (last time.Time) {
	for i := 0; i < times; i++ {
		last = h.clock.now
		h.m.Reconcile(context.Background())
		h.clock.expire(h.m, 2)
	}
	return last
}

func (h *stallHarness) recorded() []store.ReleaseEscalation {
	h.t.Helper()
	h.close()
	o, err := h.st.ReadReleases()
	if err != nil {
		h.t.Fatal(err)
	}
	if o == nil {
		return nil
	}
	return o.Escalations
}

func TestStallIsReportedFromTheFifthFailure(t *testing.T) {
	for failures, want := range map[int]bool{4: false, 5: true, 6: true, 9: true} {
		h := newStallHarness(t)
		last := h.fail(failures)
		got := h.recorded()
		if (len(got) == 1) != want {
			t.Errorf("after %d failures: %+v", failures, got)
			continue
		}
		if want && got[0] != (store.ReleaseEscalation{
			MilestoneNumber: 2, MilestoneTitle: completeMilestone().Title, Reason: store.EscalationMilestoneStalled, At: last.UTC(),
		}) {
			t.Errorf("after %d failures: %+v, want the failure at %v", failures, got[0], last)
		}
	}
}

func TestClosureEndsTheStallAndItsCount(t *testing.T) {
	succeed := func(h *stallHarness) {
		h.f.archiveErr, h.f.archiveURL, h.f.outcome = nil, "https://github.com/o/r/pull/50", delivery.PRMerged
	}
	for name, closeMilestone := range map[string]func(*stallHarness){
		"closed": succeed,
		"closed with a lost answer": func(h *stallHarness) {
			succeed(h)
			installLostClose(h.f, h.m, func(context.Context, int) (github.MilestoneInfo, error) {
				return closedMilestoneInfo(), nil
			})
		},
	} {
		t.Run(name, func(t *testing.T) {
			for _, failuresAfter := range []int{0, 4, 5} {
				h := newStallHarness(t)
				h.fail(5)
				closeMilestone(h)
				if got := h.m.Reconcile(context.Background()); !got.Changed {
					t.Fatalf("Reconcile = %+v, want closure", got)
				}
				h.f.existing = map[string]bool{"lifecycle-auto": true}
				h.m.ops.getMilestone = func(context.Context, int) (github.MilestoneInfo, error) { return completeMilestone(), nil }
				h.f.archiveErr = errors.New("archive not authorized")
				h.fail(failuresAfter)
				if got := h.recorded(); (len(got) == 1) != (failuresAfter == 5) {
					t.Errorf("%d failures after closure: %+v", failuresAfter, got)
				}
			}
		})
	}
}

func TestManualClosureEndsTheStallOfAReopenedMilestone(t *testing.T) {
	h := newStallHarness(t)
	h.fail(5)
	reopened := h.f.milestones
	h.f.milestones = nil
	h.m.Reconcile(context.Background())
	h.f.milestones = reopened
	h.fail(1)
	if got := h.recorded(); len(got) != 0 || h.m.failures[2] != 1 {
		t.Errorf("escalations = %+v after %d failures", got, h.m.failures[2])
	}
}

func TestStallIsNotReportedForUncountedFailures(t *testing.T) {
	for name, attempt := range map[string]func(*stallHarness){
		"cancellation": func(h *stallHarness) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			h.f.onArchive = func(ctx context.Context, _ delivery.ArchiveResumeFunc) (github.ArchivePR, error) {
				cancel()
				return github.ArchivePR{}, ctx.Err()
			}
			h.m.Reconcile(ctx)
		},
		"failed listing": func(h *stallHarness) {
			h.m.ops.listMilestones = func(context.Context) ([]github.MilestoneInfo, error) { return nil, errors.New("bad gateway") }
			h.m.Reconcile(context.Background())
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newStallHarness(t)
			h.fail(4)
			for range [3]struct{}{} {
				attempt(h)
			}
			if got := h.recorded(); len(got) != 0 || h.m.failures[2] != 4 {
				t.Errorf("escalations = %+v after %d failures", got, h.m.failures[2])
			}
		})
	}
}

func TestReconcilerWithoutTelemetryKeepsRetrying(t *testing.T) {
	f, m, clock := failingArchive(t, time.Minute)
	for range [6]struct{}{} {
		m.Reconcile(context.Background())
		clock.expire(m, 2)
	}
	if f.archiveRuns != 6 || m.failures[2] != 6 {
		t.Errorf("archive runs = %d, failures = %d", f.archiveRuns, m.failures[2])
	}
}
