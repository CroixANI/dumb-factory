package release

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"dumb-factory/internal/github"
	"dumb-factory/internal/store"
)

const (
	DefaultPublicationRefresh = 10 * time.Minute
	MaxPublicationBackoff     = 2 * time.Hour
	DefaultAttemptFetchBudget = 20
)

type PublicationSource interface {
	ListReleases(ctx context.Context, owner, repo string) ([]github.Release, error)
	ListWorkflowRuns(ctx context.Context, owner, repo, workflow string) ([]github.WorkflowRunAttempt, error)
	GetWorkflowRunAttempt(ctx context.Context, owner, repo string, runID int64, attempt int) (github.WorkflowRunAttempt, error)
}

type PublicationCache interface {
	ReleaseObservation() (store.ReleaseObservation, bool)
	RecordReleases(o store.ReleaseObservation) bool
}

type PublicationOptions struct {
	Owner, Repo   string
	Workflow      string
	Source        PublicationSource
	Cache         PublicationCache
	Now           func() time.Time
	Interval      time.Duration
	MaxBackoff    time.Duration
	AttemptBudget int
}

type PublicationCollector struct {
	opts PublicationOptions

	mu          sync.Mutex
	running     bool
	next        time.Time
	rateLimited int
	expired     map[store.AttemptKey]bool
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
	return &PublicationCollector{opts: opts, expired: map[store.AttemptKey]bool{}}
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
	obs, limited, err := c.collect(ctx, now)
	if ctxErr := ctx.Err(); ctxErr != nil {
		c.abort()
		return false, ctxErr
	}
	c.opts.Cache.RecordReleases(obs)
	c.finish(now, limited)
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
}

func (c *PublicationCollector) finish(now time.Time, limited bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.running = false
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

func (c *PublicationCollector) collect(ctx context.Context, now time.Time) (store.ReleaseObservation, bool, error) {
	owner, repo := c.opts.Owner, c.opts.Repo
	obs := store.ReleaseObservation{
		Repository: strings.ToLower(owner + "/" + repo),
		ObservedAt: now,
	}
	var errs []error
	releases, err := c.opts.Source.ListReleases(ctx, owner, repo)
	if err != nil {
		errs = append(errs, err)
		obs.Coverage.Releases = unavailable(err, now)
	} else {
		obs.Releases = releaseRecords(releases)
		obs.Coverage.Releases = complete(now)
	}
	if errors.Is(err, github.ErrRateLimited) {
		obs.Coverage.Attempts = unavailable(err, now)
		return obs, true, errors.Join(errs...)
	}
	runs, err := c.opts.Source.ListWorkflowRuns(ctx, owner, repo, c.opts.Workflow)
	if err != nil {
		errs = append(errs, err)
		obs.Coverage.Attempts = unavailable(err, now)
		return obs, errors.Is(err, github.ErrRateLimited), errors.Join(errs...)
	}
	cached, _ := c.opts.Cache.ReleaseObservation()
	attempts, expired, gapErr := c.attempts(ctx, runs, cached)
	obs.Attempts = attempts
	obs.Coverage.ExpiredAttempts = expired
	obs.Coverage.Attempts = complete(now)
	if gapErr != nil {
		if !errors.Is(gapErr, errAttemptBudget) {
			errs = append(errs, gapErr)
		}
		obs.Coverage.Attempts = store.SourceCoverage{State: store.CoveragePartial, Reason: coverageReason(gapErr), CheckedAt: &now}
	}
	return obs, errors.Is(gapErr, github.ErrRateLimited), errors.Join(errs...)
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

func coverageReason(err error) string {
	switch {
	case errors.Is(err, github.ErrRateLimited):
		return store.CoverageReasonRateLimited
	case errors.Is(err, github.ErrForbidden):
		return store.CoverageReasonForbidden
	case errors.Is(err, github.ErrNotFound):
		return store.CoverageReasonNotFound
	case errors.Is(err, github.ErrIncomplete), errors.Is(err, errAttemptBudget):
		return store.CoverageReasonIncomplete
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

func publicationAttempt(r github.WorkflowRunAttempt) store.PublicationAttempt {
	return store.PublicationAttempt{
		RunID: r.RunID, Attempt: r.Attempt, WorkflowID: r.WorkflowID, WorkflowPath: r.WorkflowPath,
		DisplayTitle: r.DisplayTitle, Event: r.Event, HeadBranch: r.HeadBranch, HeadSHA: r.HeadSHA,
		Status: r.Status, Conclusion: r.Conclusion, CreatedAt: r.CreatedAt, StartedAt: r.StartedAt,
		UpdatedAt: r.UpdatedAt, URL: r.URL,
	}
}
