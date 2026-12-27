package release

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"dumb-factory/internal/delivery"
	"dumb-factory/internal/github"
	"dumb-factory/internal/store"
)

const (
	DefaultPublicationRefresh = 10 * time.Minute
	MaxPublicationBackoff     = 2 * time.Hour
	DefaultAttemptFetchBudget = 20
	DefaultMilestoneBudget    = 5
)

type PublicationSource interface {
	ListReleases(ctx context.Context, owner, repo string) ([]github.Release, error)
	ListWorkflowRuns(ctx context.Context, owner, repo, workflow string) ([]github.WorkflowRunAttempt, error)
	GetWorkflowRunAttempt(ctx context.Context, owner, repo string, runID int64, attempt int) (github.WorkflowRunAttempt, error)
	ListReleaseMilestones(ctx context.Context, owner, repo string) ([]github.ReleaseMilestone, error)
	ListMergedMilestonePullRequests(ctx context.Context, owner, repo string, milestone, assignedItems int) ([]github.MergedPullRequest, error)
	ListOpenPRs(ctx context.Context, owner, repo string) ([]github.PullRequest, error)
}

type PublicationCache interface {
	ReleaseObservation() (store.ReleaseObservation, bool)
	RecordReleases(o store.ReleaseObservation) bool
}

type PublicationOptions struct {
	Owner, Repo     string
	Workflow        string
	Source          PublicationSource
	Cache           PublicationCache
	Now             func() time.Time
	Interval        time.Duration
	MaxBackoff      time.Duration
	AttemptBudget   int
	MilestoneBudget int
}

type PublicationCollector struct {
	opts PublicationOptions

	mu          sync.Mutex
	running     bool
	next        time.Time
	rateLimited int
	expired     map[store.AttemptKey]bool
	tried       map[int]time.Time
	oversized   map[int]store.MilestoneRecord
	reads       []milestoneRead
}

type milestoneRead struct {
	milestone store.MilestoneRecord
	oversized bool
}

func NewPublicationCollector(opts PublicationOptions) *PublicationCollector {
	if opts.Workflow == "" {
		opts.Workflow = github.ReleaseWorkflowFile
	}
	if opts.Source == nil {
		opts.Source = github.NewClient(nil)
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Interval <= 0 {
		opts.Interval = DefaultPublicationRefresh
	}
	if opts.MaxBackoff < opts.Interval {
		opts.MaxBackoff = max(MaxPublicationBackoff, opts.Interval)
	}
	if opts.AttemptBudget <= 0 {
		opts.AttemptBudget = DefaultAttemptFetchBudget
	}
	if opts.MilestoneBudget <= 0 {
		opts.MilestoneBudget = DefaultMilestoneBudget
	}
	return &PublicationCollector{
		opts: opts, expired: map[store.AttemptKey]bool{},
		tried: map[int]time.Time{}, oversized: map[int]store.MilestoneRecord{},
	}
}

func (c *PublicationCollector) NextRefresh() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.next
}

func (c *PublicationCollector) Refresh(ctx context.Context) (bool, error) {
	if c.opts.Cache == nil {
		return false, nil
	}
	now := c.opts.Now().UTC()
	if !c.begin(now) {
		return false, nil
	}
	obs, err := c.collect(ctx, now)
	if ctxErr := ctx.Err(); ctxErr != nil {
		c.abort()
		return false, ctxErr
	}
	c.opts.Cache.RecordReleases(obs)
	c.finish(now, errors.Is(err, github.ErrRateLimited))
	return true, err
}

func (c *PublicationCollector) begin(now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.running || now.Before(c.next) {
		return false
	}
	c.running = true
	return true
}

func (c *PublicationCollector) abort() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.running = false
	c.reads = nil
}

func (c *PublicationCollector) finish(now time.Time, limited bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.running = false
	c.settleReads(now)
	delay := c.opts.Interval
	if limited {
		c.rateLimited++
		for i := 0; i < c.rateLimited && delay < c.opts.MaxBackoff; i++ {
			delay *= 2
		}
		delay = min(delay, c.opts.MaxBackoff)
	} else {
		c.rateLimited = 0
	}
	c.next = now.Add(delay)
}

func (c *PublicationCollector) collect(ctx context.Context, now time.Time) (store.ReleaseObservation, error) {
	obs := store.ReleaseObservation{
		Repository: strings.ToLower(c.opts.Owner + "/" + c.opts.Repo),
		ObservedAt: now,
	}
	cached, _ := c.opts.Cache.ReleaseObservation()
	releasesErr := c.collectReleases(ctx, now, &obs)
	if ctx.Err() != nil {
		return obs, ctx.Err()
	}
	if errors.Is(releasesErr, github.ErrRateLimited) {
		obs.Coverage.Attempts = unavailable(releasesErr, now)
		skipMilestones(&obs, releasesErr, now)
		return obs, releasesErr
	}
	attemptsErr := c.collectAttempts(ctx, now, cached, &obs)
	if ctx.Err() != nil {
		return obs, ctx.Err()
	}
	if errors.Is(attemptsErr, github.ErrRateLimited) {
		skipMilestones(&obs, attemptsErr, now)
		return obs, errors.Join(releasesErr, attemptsErr)
	}
	return obs, errors.Join(releasesErr, attemptsErr, c.collectMilestones(ctx, now, cached, &obs))
}

func (c *PublicationCollector) collectReleases(ctx context.Context, now time.Time, obs *store.ReleaseObservation) error {
	releases, err := c.opts.Source.ListReleases(ctx, c.opts.Owner, c.opts.Repo)
	if err != nil {
		obs.Coverage.Releases = unavailable(err, now)
		return err
	}
	obs.Releases = releaseRecords(releases)
	obs.Coverage.Releases = complete(now)
	return nil
}

func (c *PublicationCollector) collectAttempts(ctx context.Context, now time.Time, cached store.ReleaseObservation, obs *store.ReleaseObservation) error {
	runs, err := c.opts.Source.ListWorkflowRuns(ctx, c.opts.Owner, c.opts.Repo, c.opts.Workflow)
	if err != nil {
		obs.Coverage.Attempts = unavailable(err, now)
		return err
	}
	attempts, expired, gap := c.attempts(ctx, runs, cached)
	obs.Attempts = attempts
	obs.Coverage.ExpiredAttempts = expired
	obs.Coverage.Attempts = complete(now)
	if gap != nil {
		obs.Coverage.Attempts = partial(gap, now)
	}
	if errors.Is(gap, errAttemptBudget) {
		return nil
	}
	return gap
}

func (c *PublicationCollector) collectMilestones(ctx context.Context, now time.Time, cached store.ReleaseObservation, obs *store.ReleaseObservation) error {
	milestones, err := c.opts.Source.ListReleaseMilestones(ctx, c.opts.Owner, c.opts.Repo)
	if err != nil {
		skipMilestones(obs, err, now)
		return err
	}
	obs.Milestones = milestoneRecords(milestones)
	obs.Coverage.Milestones = complete(now)
	holdsErr := c.collectHolds(ctx, now, obs)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(holdsErr, github.ErrRateLimited) {
		obs.Coverage.PullRequests = unavailable(holdsErr, now)
		return holdsErr
	}
	lists, postponed, err := c.pullRequests(ctx, cached.MilestonesToRead(*obs))
	for i, m := range obs.Milestones {
		obs.Milestones[i].PullRequests = lists[m.Number]
	}
	switch {
	case err != nil:
		obs.Coverage.PullRequests = partial(err, now)
	case postponed != nil:
		obs.Coverage.PullRequests = partial(postponed, now)
	default:
		obs.Coverage.PullRequests = complete(now)
	}
	return errors.Join(holdsErr, err)
}

func (c *PublicationCollector) collectHolds(ctx context.Context, now time.Time, obs *store.ReleaseObservation) error {
	open := map[int]store.MilestoneRecord{}
	for _, m := range obs.Milestones {
		if m.OpenRelease() {
			open[m.Number] = m
		}
	}
	holds, err := c.archiveHolds(ctx, now, open)
	if err != nil {
		obs.Coverage.Escalations = unavailable(err, now)
		return err
	}
	obs.Escalations = holds
	obs.Coverage.Escalations = complete(now)
	return nil
}

func (c *PublicationCollector) archiveHolds(ctx context.Context, now time.Time, open map[int]store.MilestoneRecord) ([]store.ReleaseEscalation, error) {
	if len(open) == 0 {
		return nil, nil
	}
	prs, err := c.opts.Source.ListOpenPRs(ctx, c.opts.Owner, c.opts.Repo)
	if err != nil {
		return nil, err
	}
	var holds []store.ReleaseEscalation
	for _, pr := range prs {
		if pr.HeadRef == "" {
			return nil, fmt.Errorf("open pull request #%d without head branch: %w", pr.Number, github.ErrIncomplete)
		}
		milestone, ok := open[github.ParseArchiveBranch(pr.HeadRef)]
		if !ok {
			continue
		}
		held, err := archiveHeld(pr, c.opts.Owner+"/"+c.opts.Repo)
		if err != nil {
			return nil, err
		}
		if held {
			holds = append(holds, store.ReleaseEscalation{
				MilestoneNumber: milestone.Number, MilestoneTitle: milestone.Title, Reason: store.EscalationArchiveHeld, At: now,
			})
		}
	}
	return holds, nil
}

func archiveHeld(pr github.PullRequest, repository string) (bool, error) {
	switch {
	case pr.HeadRepoKnown && !strings.EqualFold(pr.HeadRepo, repository), pr.BaseRef != "" && pr.BaseRef != "main":
		return false, nil
	case !pr.HeadRepoKnown, pr.BaseRef == "", !pr.LabelsKnown:
		return false, fmt.Errorf("archive pull request #%d without head repository, base branch or labels: %w", pr.Number, github.ErrIncomplete)
	}
	return delivery.AutomationHeld(pr), nil
}

func skipMilestones(obs *store.ReleaseObservation, err error, now time.Time) {
	obs.Coverage.Milestones = unavailable(err, now)
	obs.Coverage.PullRequests = unavailable(err, now)
	obs.Coverage.Escalations = unavailable(err, now)
}

var (
	errMilestoneBudget  = errors.New("release milestone budget exhausted")
	errPullRequestLimit = errors.New("release milestone holds too many pull requests")
)

func (c *PublicationCollector) pullRequests(ctx context.Context, wanted []store.MilestoneRecord) (lists map[int][]store.ReleasePullRequest, postponed, failed error) {
	lists = map[int][]store.ReleasePullRequest{}
	budget := c.opts.MilestoneBudget
	var failures []error
	for _, m := range c.leastRecentlyTried(wanted) {
		if c.isOversized(m) {
			postponed = errPullRequestLimit
			continue
		}
		if budget <= 0 {
			postponed = errMilestoneBudget
			break
		}
		budget--
		merged, err := c.opts.Source.ListMergedMilestonePullRequests(ctx, c.opts.Owner, c.opts.Repo, m.Number, m.OpenIssues+m.ClosedIssues)
		if ctx.Err() != nil {
			return lists, postponed, ctx.Err()
		}
		c.recordRead(m, len(merged) > store.MaxMilestonePullRequests)
		switch {
		case errors.Is(err, github.ErrRateLimited):
			return lists, postponed, errors.Join(append(failures, err)...)
		case err != nil:
			failures = append(failures, err)
		case len(merged) > store.MaxMilestonePullRequests:
			postponed = errPullRequestLimit
		default:
			lists[m.Number] = releasePullRequests(merged)
		}
	}
	return lists, postponed, errors.Join(failures...)
}

func (c *PublicationCollector) leastRecentlyTried(milestones []store.MilestoneRecord) []store.MilestoneRecord {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := slices.Clone(milestones)
	slices.SortFunc(out, func(a, b store.MilestoneRecord) int {
		if order := c.tried[a.Number].Compare(c.tried[b.Number]); order != 0 {
			return order
		}
		return cmp.Compare(b.Number, a.Number)
	})
	return out
}

func (c *PublicationCollector) isOversized(m store.MilestoneRecord) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	known, ok := c.oversized[m.Number]
	return ok && known.SameContent(m)
}

func (c *PublicationCollector) recordRead(m store.MilestoneRecord, oversized bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reads = append(c.reads, milestoneRead{milestone: m, oversized: oversized})
}

func (c *PublicationCollector) settleReads(now time.Time) {
	for _, r := range c.reads {
		c.tried[r.milestone.Number] = now
		delete(c.oversized, r.milestone.Number)
		if r.oversized {
			c.oversized[r.milestone.Number] = r.milestone
		}
	}
	c.reads = nil
}

var errAttemptBudget = errors.New("publication attempt budget exhausted")

func (c *PublicationCollector) attempts(ctx context.Context, runs []github.WorkflowRunAttempt, cached store.ReleaseObservation) ([]store.PublicationAttempt, int, error) {
	out := make([]store.PublicationAttempt, 0, len(runs))
	budget := c.opts.AttemptBudget
	expired := 0
	var gap error
	for _, r := range runs {
		out = append(out, publicationAttempt(r))
		for n := 1; n < r.Attempt; n++ {
			key := store.AttemptKey{RunID: r.RunID, Attempt: n}
			if a, ok := cached.Attempt(key); ok && a.Completed() {
				continue
			}
			if c.isExpired(key) {
				expired++
				continue
			}
			if gap != nil {
				continue
			}
			if budget <= 0 {
				gap = errAttemptBudget
				continue
			}
			budget--
			got, err := c.opts.Source.GetWorkflowRunAttempt(ctx, c.opts.Owner, c.opts.Repo, r.RunID, n)
			switch {
			case err == nil:
				out = append(out, publicationAttempt(got))
			case errors.Is(err, github.ErrNotFound):
				c.markExpired(key)
				expired++
			default:
				gap = err
			}
		}
	}
	return out, expired, gap
}

func (c *PublicationCollector) isExpired(k store.AttemptKey) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.expired[k]
}

func (c *PublicationCollector) markExpired(k store.AttemptKey) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.expired[k] = true
}

func complete(now time.Time) store.SourceCoverage {
	return store.SourceCoverage{State: store.CoverageComplete, CheckedAt: &now}
}

func unavailable(err error, now time.Time) store.SourceCoverage {
	return store.SourceCoverage{State: store.CoverageUnavailable, Reason: coverageReason(err), CheckedAt: &now}
}

func partial(err error, now time.Time) store.SourceCoverage {
	return store.SourceCoverage{State: store.CoveragePartial, Reason: coverageReason(err), CheckedAt: &now}
}

func coverageReason(err error) string {
	switch {
	case errors.Is(err, github.ErrRateLimited):
		return store.CoverageReasonRateLimited
	case errors.Is(err, github.ErrForbidden):
		return store.CoverageReasonForbidden
	case errors.Is(err, github.ErrNotFound):
		return store.CoverageReasonNotFound
	case errors.Is(err, github.ErrIncomplete), errors.Is(err, errAttemptBudget), errors.Is(err, errMilestoneBudget):
		return store.CoverageReasonIncomplete
	case errors.Is(err, errPullRequestLimit):
		return store.CoverageReasonLimit
	}
	return store.CoverageReasonError
}

func releaseRecords(in []github.Release) []store.ReleaseRecord {
	out := make([]store.ReleaseRecord, 0, len(in))
	for _, r := range in {
		out = append(out, store.ReleaseRecord{
			ID: r.ID, Tag: r.Tag, Draft: r.Draft, Prerelease: r.Prerelease,
			CreatedAt: r.CreatedAt, PublishedAt: r.PublishedAt, URL: r.URL,
		})
	}
	return out
}

func milestoneRecords(in []github.ReleaseMilestone) []store.MilestoneRecord {
	out := make([]store.MilestoneRecord, 0, len(in))
	for _, m := range in {
		out = append(out, store.MilestoneRecord{
			Number: m.Number, Title: m.Title, State: m.State, OpenIssues: m.OpenIssues, ClosedIssues: m.ClosedIssues,
			ClosedAt: m.ClosedAt, URL: m.URL,
		})
	}
	return out
}

func releasePullRequests(in []github.MergedPullRequest) []store.ReleasePullRequest {
	out := make([]store.ReleasePullRequest, 0, len(in))
	for _, p := range in {
		out = append(out, store.ReleasePullRequest{Number: p.Number, URL: p.URL, MergedAt: p.MergedAt})
	}
	return out
}

func publicationAttempt(r github.WorkflowRunAttempt) store.PublicationAttempt {
	return store.PublicationAttempt{
		RunID: r.RunID, Attempt: r.Attempt, WorkflowID: r.WorkflowID, WorkflowPath: r.WorkflowPath,
		DisplayTitle: r.DisplayTitle, Event: r.Event, HeadBranch: r.HeadBranch, HeadSHA: r.HeadSHA,
		Status: r.Status, Conclusion: r.Conclusion, CreatedAt: r.CreatedAt, StartedAt: r.StartedAt,
		UpdatedAt: r.UpdatedAt, URL: r.URL,
	}
}
