package delivery

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"dumb-factory/internal/github"
	"dumb-factory/internal/store"
)

const (
	reviewRefresh = time.Minute
	reviewBatch   = 10
	botLoginMark  = "[bot]"
	actorBot      = "Bot"
	actorUser     = "User"
)

type ReviewLedger interface {
	ReviewTargets() []store.ReviewTarget
	ReviewObservation() (store.ReviewObservation, bool)
	RecordReviews(o store.ReviewObservation) bool
}

type PRReviewsFunc func(ctx context.Context, repo string, number int) (github.PRReviews, error)

type ReviewCollector struct {
	repo    string
	logins  []string
	allow   map[string]bool
	ledger  ReviewLedger
	fetch   PRReviewsFunc
	budget  *RequestBudget
	now     func() time.Time
	logger  *slog.Logger
	refresh time.Duration
	batch   int

	mu      sync.Mutex
	checked map[string]time.Time
}

type ReviewReport struct {
	Checked  int
	Recorded int
	Failed   int
	Limited  bool
}

func NewReviewCollector(repo string, logins []string, ledger ReviewLedger, fetch PRReviewsFunc, budget *RequestBudget, now func() time.Time, logger *slog.Logger) *ReviewCollector {
	if now == nil {
		now = time.Now
	}
	if logger == nil {
		logger = slog.Default()
	}
	normalized := store.NormalizeLogins(logins)
	allow := make(map[string]bool, len(normalized))
	for _, l := range normalized {
		allow[l] = true
	}
	return &ReviewCollector{
		repo: strings.ToLower(strings.TrimSpace(repo)), logins: normalized, allow: allow,
		ledger: ledger, fetch: fetch, budget: budget, now: now, logger: logger,
		refresh: reviewRefresh, batch: reviewBatch, checked: map[string]time.Time{},
	}
}

func (c *ReviewCollector) Collect(ctx context.Context) ReviewReport {
	var rep ReviewReport
	if c == nil || c.ledger == nil || c.fetch == nil || len(c.allow) == 0 {
		return rep
	}
	if !c.mu.TryLock() {
		return rep
	}
	defer c.mu.Unlock()
	now := c.now().UTC()
	cached, _ := c.ledger.ReviewObservation()
	if !slices.Equal(cached.HumanLogins, c.logins) {
		cached = store.ReviewObservation{}
	}
	var observed []store.PRReviewObservation
	for _, t := range c.due(now, cached) {
		if ctx.Err() != nil || rep.Checked >= c.batch {
			break
		}
		if !c.budget.Take(now) {
			rep.Limited = true
			break
		}
		rep.Checked++
		c.checked[t.PRURL] = now
		got, err := c.fetch(ctx, c.repo, t.PR)
		if ctx.Err() != nil {
			break
		}
		if err == nil && !store.SamePR(got.URL, t.PRURL) {
			err = github.ErrInconsistent
		}
		if err != nil {
			rep.Failed++
			observed = append(observed, store.PRReviewObservation{PRURL: t.PRURL, PR: t.PR, Coverage: failedCoverage(err, now)})
			if errors.Is(err, github.ErrRateLimited) {
				rep.Limited = true
				retry := c.budget.RateLimited(now)
				c.logger.Warn("review time collection paused: GitHub rate limit", "pr_url", t.PRURL,
					"retry_after", retry.UTC().Format(time.RFC3339), "err", err)
				break
			}
			c.logger.Warn("review time collection kept the last complete observation", "pr_url", t.PRURL, "err", err)
			continue
		}
		if got.RateLimit != nil {
			c.budget.Observe(got.RateLimit.Remaining, got.RateLimit.ResetAt)
		} else {
			c.budget.Succeeded()
		}
		observed = append(observed, classifyReviews(t, got, c.allow, now))
	}
	c.forget(now)
	if len(observed) == 0 {
		return rep
	}
	if c.ledger.RecordReviews(store.ReviewObservation{
		Repository: c.repo, HumanLogins: c.logins, ObservedAt: now, PRs: observed,
	}) {
		rep.Recorded = len(observed)
	} else {
		c.logger.Warn("telemetry: dropped review observations", "count", len(observed))
	}
	return rep
}

func (c *ReviewCollector) due(now time.Time, cached store.ReviewObservation) []store.ReviewTarget {
	var out []store.ReviewTarget
	last := map[string]time.Time{}
	for _, t := range c.ledger.ReviewTargets() {
		repo, number, err := github.ParsePRURL(t.PRURL)
		if err != nil || number != t.PR || !strings.EqualFold(repo, c.repo) {
			continue
		}
		seen := c.checked[t.PRURL]
		prev, ok := cached.PR(t.PRURL)
		if ok && prev.Coverage.CheckedAt != nil && prev.Coverage.CheckedAt.After(seen) {
			seen = *prev.Coverage.CheckedAt
		}
		if ok && finalized(prev, t) || !seen.IsZero() && now.Sub(seen) < c.refresh {
			continue
		}
		last[t.PRURL] = seen
		out = append(out, t)
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := last[out[i].PRURL], last[out[j].PRURL]
		if !a.Equal(b) {
			return a.Before(b)
		}
		return out[i].PRURL < out[j].PRURL
	})
	return out
}

func (c *ReviewCollector) forget(now time.Time) {
	for pr, at := range c.checked {
		if now.Sub(at) >= c.refresh {
			delete(c.checked, pr)
		}
	}
}

func finalized(p store.PRReviewObservation, t store.ReviewTarget) bool {
	return t.ClosedAt != nil && p.Coverage.State == store.CoverageComplete &&
		p.Coverage.CompleteAt != nil && p.Coverage.CompleteAt.After(*t.ClosedAt)
}

func classifyReviews(t store.ReviewTarget, got github.PRReviews, allow map[string]bool, now time.Time) store.PRReviewObservation {
	obs := store.PRReviewObservation{
		PRURL: t.PRURL, PR: t.PR, HeadSHA: got.HeadSHA,
		Coverage: store.SourceCoverage{State: store.CoverageComplete, CheckedAt: &now, CompleteAt: &now},
	}
	for _, r := range got.Reviews {
		if !r.Submitted() {
			continue
		}
		switch {
		case automatedReviewer(r.Author, got.Viewer):
			obs.Automated++
		case !verifiedHuman(r, allow):
			obs.Unverified++
		default:
			obs.HumanReviews = append(obs.HumanReviews, store.HumanReview{CommitID: r.CommitID, SubmittedAt: r.SubmittedAt})
		}
	}
	return obs
}

func automatedReviewer(a github.PRActor, viewer string) bool {
	login := strings.ToLower(strings.TrimSpace(a.Login))
	return login != "" && (a.Type == actorBot || strings.HasSuffix(login, botLoginMark) ||
		strings.EqualFold(login, strings.TrimSpace(viewer)))
}

func verifiedHuman(r github.ReviewSubmission, allow map[string]bool) bool {
	return r.Author.Type == actorUser && r.CommitID != "" &&
		allow[strings.ToLower(strings.TrimSpace(r.Author.Login))]
}

func failedCoverage(err error, now time.Time) store.SourceCoverage {
	switch {
	case errors.Is(err, github.ErrRateLimited):
		return store.SourceCoverage{State: store.CoverageUnavailable, Reason: store.CoverageReasonRateLimited, CheckedAt: &now}
	case errors.Is(err, github.ErrForbidden):
		return store.SourceCoverage{State: store.CoverageUnavailable, Reason: store.CoverageReasonForbidden, CheckedAt: &now}
	case errors.Is(err, github.ErrNotFound):
		return store.SourceCoverage{State: store.CoverageUnavailable, Reason: store.CoverageReasonNotFound, CheckedAt: &now}
	case errors.Is(err, github.ErrIncomplete), errors.Is(err, github.ErrInconsistent):
		return store.SourceCoverage{State: store.CoveragePartial, Reason: store.CoverageReasonIncomplete, CheckedAt: &now}
	}
	return store.SourceCoverage{State: store.CoverageUnavailable, Reason: store.CoverageReasonError, CheckedAt: &now}
}
