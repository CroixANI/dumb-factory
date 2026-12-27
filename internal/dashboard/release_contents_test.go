package dashboard

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"dumb-factory/internal/store"
)

const (
	contentsRepository = "Example-Org/Widget-App"
	contentsTag        = "release/0.0.1"
)

type contentsReports struct {
	t          *testing.T
	repository string
	st         *store.Store
	path       string
	static     *Static
	live       *Server

	mu       sync.Mutex
	clock    time.Time
	warnings []error
}

func newContentsReports(t *testing.T, repository string) *contentsReports {
	t.Helper()
	dir := t.TempDir()
	owner, repo, _ := strings.Cut(repository, "/")
	st, err := store.Open(dir, owner, repo)
	if err != nil {
		t.Fatal(err)
	}
	c := &contentsReports{
		t: t, repository: repository, st: st, path: filepath.Join(dir, FileName),
		live:  NewServer(ServerOptions{Repository: repository, Slots: 1}),
		clock: t0,
	}
	c.static = NewStatic(c.path, StaticOptions{Repository: repository, Slots: 1, Warn: c.warn})
	t.Cleanup(func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if len(c.warnings) > 0 {
			t.Errorf("warnings: %v", c.warnings)
		}
	})
	return c
}

func (c *contentsReports) warn(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.warnings = append(c.warnings, err)
}

func (c *contentsReports) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.clock = c.clock.Add(time.Second)
	return c.clock
}

func (c *contentsReports) session(observations ...store.ReleaseObservation) {
	c.t.Helper()
	c.write(func(w *store.Writer) {
		for _, o := range observations {
			if !w.RecordReleases(o) {
				c.t.Error("release observation was not accepted")
			}
		}
	})
}

func (c *contentsReports) write(record func(*store.Writer)) {
	c.t.Helper()
	rec, err := c.st.Recover(c.now())
	if err != nil {
		c.t.Fatal(err)
	}
	w, err := store.NewWriter(c.st, rec, store.WriterOptions{
		Repository: strings.ToLower(c.repository), Slots: 1, RecentLimit: 5, Now: c.now, Warn: c.warn,
		OnSnapshot: func(s *store.Snapshot) {
			c.static.Publish(s)
			c.live.Publish(s)
		},
	})
	if err != nil {
		c.t.Fatal(err)
	}
	record(w)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := w.Close(ctx); err != nil {
		c.t.Fatal(err)
	}
}

func (c *contentsReports) pages() map[string]string {
	c.t.Helper()
	offline, err := os.ReadFile(c.path)
	if err != nil {
		c.t.Fatal(err)
	}
	return map[string]string{"offline": string(offline), "live": liveResponse(c.t, c.live, "/")}
}

func (c *contentsReports) link(path string) string {
	return "https://github.com/" + c.repository + "/" + path
}

func (c *contentsReports) milestone(number int, title string, merged ...int) store.MilestoneRecord {
	prs := []store.ReleasePullRequest{}
	for i, at := range merged {
		n := 8 + i
		prs = append(prs, store.ReleasePullRequest{Number: n, URL: c.link("pull/" + strconv.Itoa(n)), MergedAt: *minutes(at)})
	}
	return store.MilestoneRecord{
		Number: number, Title: title, State: "closed", ClosedIssues: 2, ClosedAt: minutes(19),
		URL: c.link("milestone/" + strconv.Itoa(number)), PullRequests: prs,
	}
}

func unreadMilestone(m store.MilestoneRecord) store.MilestoneRecord {
	m.PullRequests = nil
	return m
}

func (c *contentsReports) observation(at int, milestones ...store.MilestoneRecord) store.ReleaseObservation {
	release := publishedRelease(1, contentsTag, 20)
	release.URL = c.link("releases/tag/" + contentsTag)
	return store.ReleaseObservation{
		Repository: strings.ToLower(c.repository),
		ObservedAt: *minutes(at),
		Releases:   []store.ReleaseRecord{release},
		Milestones: milestones,
		Coverage: store.ReleaseCoverage{
			Releases: completeCoverage(at), Attempts: completeCoverage(at),
			Milestones: completeCoverage(at), PullRequests: completeCoverage(at),
		},
	}
}

func failedCoverage(state, reason string, at int) store.SourceCoverage {
	return store.SourceCoverage{State: state, Reason: reason, CheckedAt: minutes(at)}
}

func versionRow(t *testing.T, page, tag string) string {
	t.Helper()
	return between(t, section(t, page, "releases"), `data-tag="`+tag+`"`, "</details>")
}

func (c *contentsReports) requireCollected(stage string) {
	c.t.Helper()
	for mode, page := range c.pages() {
		where := stage + " " + mode
		row := versionRow(c.t, page, contentsTag)
		requireAll(c.t, where, row,
			`<span class="release-fact" data-fact="pull-requests">2 PRs merged: <a href="`+c.link("pull/8")+`">#8</a>, <a href="`+c.link("pull/9")+`">#9</a></span>`,
			`<span class="release-fact" data-fact="milestone"><a href="`+c.link("milestone/5")+`" title="release/0.0.1 Factory Panel">milestone 5</a></span>`,
			`<span class="release-fact" data-fact="first-merge">38m from first merge</span>`)
		if strings.Contains(row, "no data yet") || strings.Contains(row, `data-fact="uncollected"`) {
			c.t.Errorf("%s: collected facts are labelled: %s", where, row)
		}
	}
}

func (c *contentsReports) requireUnreadPullRequests(stage string) {
	c.t.Helper()
	for mode, page := range c.pages() {
		where := stage + " " + mode
		row := versionRow(c.t, page, contentsTag)
		requireAll(c.t, where, row,
			`<span class="release-fact" data-fact="milestone"><a href="`+c.link("milestone/5")+`" title="release/0.0.1 Factory Panel">milestone 5</a></span>`,
			`<span class="release-fact" data-fact="uncollected">0 PRs merged · 0m from first merge `+uncollectedLabel+`</span>`)
		for _, bad := range []string{`data-fact="pull-requests"`, `data-fact="first-merge"`, "/pull/"} {
			if strings.Contains(row, bad) {
				c.t.Errorf("%s: unread pull requests show %q: %s", where, bad, row)
			}
		}
	}
}

func (c *contentsReports) requireNothingCollected(stage string) {
	c.t.Helper()
	for mode, page := range c.pages() {
		where := stage + " " + mode
		row := versionRow(c.t, page, contentsTag)
		requireAll(c.t, where, row,
			`<span class="release-facts"><span class="release-fact" data-fact="uncollected">0 PRs merged · milestone 0 · 0m from first merge `+uncollectedLabel+`</span></span>`)
		for _, bad := range []string{`data-fact="pull-requests"`, `data-fact="milestone"`, "/milestone/", "/pull/"} {
			if strings.Contains(row, bad) {
				c.t.Errorf("%s: uncollected version shows %q: %s", where, bad, row)
			}
		}
	}
}

func TestReleaseContentsShowCollectedMilestoneAndPullRequests(t *testing.T) {
	for _, repository := range []string{"owner/repo", contentsRepository} {
		t.Run(repository, func(t *testing.T) {
			c := newContentsReports(t, repository)
			c.session(c.observation(30, c.milestone(5, "release/0.0.1 Factory Panel", -18, 4)))
			c.requireCollected("first run")
			c.session()
			c.requireCollected("restart")
		})
	}
}

func TestReleaseContentsShowMeasuredZeroPullRequests(t *testing.T) {
	c := newContentsReports(t, contentsRepository)
	c.session(c.observation(30, c.milestone(5, contentsTag)))
	for mode, page := range c.pages() {
		row := versionRow(t, page, contentsTag)
		requireAll(t, mode, row,
			`<span class="release-fact" data-fact="pull-requests">0 PRs merged</span>`,
			`<span class="release-fact" data-fact="milestone"><a href="`+c.link("milestone/5")+`" title="release/0.0.1">milestone 5</a></span>`,
			`<span class="release-fact" data-fact="first-merge">time from first merge <span class="unknown">unknown</span></span>`)
		if strings.Contains(row, "no data yet") || strings.Contains(row, `data-fact="uncollected"`) {
			t.Errorf("%s: a measured zero is labelled: %s", mode, row)
		}
	}
}

func TestReleaseContentsNeverShowUnreadPullRequestsAsZero(t *testing.T) {
	for name, pullRequests := range map[string]store.SourceCoverage{
		"failed":     failedCoverage(store.CoveragePartial, store.CoverageReasonError, 30),
		"forbidden":  failedCoverage(store.CoverageUnavailable, store.CoverageReasonForbidden, 30),
		"over limit": failedCoverage(store.CoveragePartial, store.CoverageReasonLimit, 30),
		"postponed":  failedCoverage(store.CoveragePartial, store.CoverageReasonIncomplete, 30),
	} {
		t.Run(name, func(t *testing.T) {
			c := newContentsReports(t, contentsRepository)
			o := c.observation(30, unreadMilestone(c.milestone(5, "release/0.0.1 Factory Panel")))
			o.Coverage.PullRequests = pullRequests
			c.session(o)
			c.requireUnreadPullRequests(name)
		})
	}
	t.Run("changed since the last complete read", func(t *testing.T) {
		c := newContentsReports(t, contentsRepository)
		read := c.milestone(5, "release/0.0.1 Factory Panel", -18, 4)
		c.session(c.observation(30, read))
		c.requireCollected("complete read")
		changed := unreadMilestone(read)
		changed.ClosedIssues++
		o := c.observation(40, changed)
		o.Coverage.PullRequests = failedCoverage(store.CoveragePartial, store.CoverageReasonError, 40)
		c.session(o)
		c.requireUnreadPullRequests("changed")
		c.session()
		c.requireUnreadPullRequests("restart")
	})
}

func TestReleaseContentsStayUncollectedWithoutOneMatchingMilestone(t *testing.T) {
	c := newContentsReports(t, contentsRepository)
	for name, milestones := range map[string][]store.MilestoneRecord{
		"no milestone": nil,
		"other tag":    {c.milestone(5, "release/0.0.2", 4)},
		"two milestones": {
			c.milestone(5, "release/0.0.1 Factory Panel", -18, 4),
			c.milestone(6, "release/0.0.1 again", 4),
		},
	} {
		t.Run(name, func(t *testing.T) {
			c := newContentsReports(t, contentsRepository)
			c.session(c.observation(30, milestones...))
			c.requireNothingCollected(name)
		})
	}
	t.Run("second milestone appears", func(t *testing.T) {
		c := newContentsReports(t, contentsRepository)
		first := c.milestone(5, "release/0.0.1 Factory Panel", -18, 4)
		c.session(c.observation(30, first))
		c.requireCollected("one milestone")
		c.session(c.observation(40, first, c.milestone(6, "release/0.0.1 again")))
		c.requireNothingCollected("two milestones")
	})
}

func TestReleaseContentsSurviveFailedMilestoneListing(t *testing.T) {
	c := newContentsReports(t, contentsRepository)
	c.session(c.observation(30, c.milestone(5, "release/0.0.1 Factory Panel", -18, 4)))
	failed := c.observation(40)
	failed.Coverage.Milestones = failedCoverage(store.CoverageUnavailable, store.CoverageReasonForbidden, 40)
	failed.Coverage.PullRequests = failed.Coverage.Milestones
	c.session(failed)
	for i, stage := range []string{"failed listing", "restart"} {
		if i > 0 {
			c.session()
		}
		c.requireCollected(stage)
		for mode, page := range c.pages() {
			releases := section(t, page, "releases")
			requireAll(t, stage+" "+mode, releases, `data-state="current"`)
			if strings.Contains(releases, `release-notice`) || strings.Contains(releaseDistributionCard(t, page), "Stale data") {
				t.Errorf("%s %s: release data is not current: %s", stage, mode, releases)
			}
		}
	}
}

func TestReleaseContentsStartFromReleasesFileWithoutMilestones(t *testing.T) {
	c := newContentsReports(t, contentsRepository)
	old, err := os.ReadFile(filepath.Join("testdata", "releases-without-milestones.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(c.st.ReleasesPath(), old, 0o600); err != nil {
		t.Fatal(err)
	}
	c.session()
	c.requireNothingCollected("old file")
	for mode, page := range c.pages() {
		requireAll(t, mode, section(t, page, "releases"), `data-state="current"`,
			`<time datetime="2026-12-18T10:50:00Z">`)
	}
	c.session(c.observation(60, c.milestone(5, "release/0.0.1 Factory Panel", -18, 4)))
	c.requireCollected("after complete observation")
}
