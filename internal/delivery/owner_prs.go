package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"dumb-factory/internal/github"
	"dumb-factory/internal/store"
)

const (
	ownerPRsMaxAge       = time.Minute
	ownerPRsTick         = 15 * time.Second
	ownerPRsFinalTimeout = 15 * time.Second

	reasonNoResume         = "the automated review stopped, and a resume does not apply"
	reasonRecordUnreadable = "the review record cannot be read"
)

var errReviewRecordsUnavailable = errors.New("the review records are unavailable")

type OwnerPRLedger interface {
	RecordOwnerPRs(at time.Time, prs []store.OwnerPR) bool
	RecordOwnerPRsFailure(at time.Time) bool
}

type OwnerPROptions struct {
	Repo      string
	List      func(ctx context.Context) (github.OpenPRList, error)
	History   func(ctx context.Context, repo string, number int, head string) (github.PRHistory, error)
	Resume    func(ctx context.Context, target ResumeTarget) error
	Working   func(prURL string) bool
	Ledger    OwnerPRLedger
	Records   *store.ReviewRecords
	Previous  *store.OwnerPRs
	MaxRounds int
	Now       func() time.Time
	Logger    *slog.Logger
}

type OwnerPRCollector struct {
	opts   OwnerPROptions
	budget *RequestBudget
	wake   chan struct{}

	mu       sync.Mutex
	lastRead time.Time
	outdated bool
	listed   github.OpenPRList
	listedAt time.Time
	answers  map[int]ownerPRAnswer
}

func NewOwnerPRCollector(opts OwnerPROptions) *OwnerPRCollector {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	return &OwnerPRCollector{
		opts: opts, budget: NewRequestBudget(0, 0), wake: make(chan struct{}, 1),
		lastRead: opts.Now(), answers: previousOwnerPRAnswers(opts.Previous),
	}
}

func (c *OwnerPRCollector) Start(ctx context.Context) (stop func()) {
	if c.opts.Ledger == nil {
		return func() {}
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(ownerPRsTick)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			case <-c.wake:
			}
			c.Refresh(ctx)
		}
	}()
	return func() {
		cancel()
		<-done
	}
}

func (c *OwnerPRCollector) Invalidate() {
	c.mu.Lock()
	c.outdated = true
	c.mu.Unlock()
	c.signal()
}

func (c *OwnerPRCollector) signal() {
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

func (c *OwnerPRCollector) Claims(ctx context.Context) ([]github.OpenPRClaim, error) {
	list, err := c.read(ctx)
	if err == nil {
		c.signal()
	}
	held := map[int]bool{}
	for _, pr := range list.PRs {
		held[pr.Number] = pr.Draft || AutomationHeld(pr)
	}
	claims := slices.Clone(list.Claims)
	for i := range claims {
		claims[i].Held = held[claims[i].Number]
	}
	return claims, err
}

func (c *OwnerPRCollector) Refresh(ctx context.Context) {
	if c.opts.Ledger == nil || ctx.Err() != nil {
		return
	}
	now := c.opts.Now()
	c.mu.Lock()
	stale := c.outdated || now.Sub(c.lastRead) >= ownerPRsMaxAge
	c.mu.Unlock()
	if stale && c.budget.Take(now) {
		if _, err := c.read(ctx); err != nil && ctx.Err() == nil {
			c.opts.Logger.Debug("open PR refresh failed", "err", err)
		}
	}
	c.checkPRs(ctx, c.opts.Working)
}

func (c *OwnerPRCollector) Final(ctx context.Context) {
	if c.opts.Ledger == nil || ctx.Err() != nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, ownerPRsFinalTimeout)
	defer cancel()
	if _, err := c.read(ctx); err != nil {
		c.opts.Logger.Debug("final open PR read failed", "err", err)
		if ctx.Err() != nil {
			c.opts.Ledger.RecordOwnerPRsFailure(c.opts.Now())
		}
		return
	}
	c.checkPRs(ctx, nil)
}

func (c *OwnerPRCollector) read(ctx context.Context) (github.OpenPRList, error) {
	c.mu.Lock()
	outdated := c.outdated
	c.outdated = false
	c.mu.Unlock()
	at := c.opts.Now()
	list, err := c.opts.List(ctx)
	c.mu.Lock()
	defer c.mu.Unlock()
	if ctx.Err() != nil {
		c.outdated = c.outdated || outdated
		return list, err
	}
	if at.After(c.lastRead) {
		c.lastRead = at
	}
	switch {
	case errors.Is(err, github.ErrRateLimited):
		c.budget.RateLimited(at)
	case err == nil:
		c.budget.Succeeded()
	}
	switch {
	case c.opts.Ledger == nil:
	case err != nil || !list.Detailed():
		c.opts.Ledger.RecordOwnerPRsFailure(at)
	case !at.Before(c.listedAt):
		c.listed, c.listedAt = list, at
		c.publish()
	}
	return list, err
}

func (c *OwnerPRCollector) publish() {
	owned := []store.OwnerPR{}
	for _, pr := range c.listed.PRs {
		rec, err := c.record(pr)
		if entry, ok := c.ownerPR(pr, rec, err); ok {
			owned = append(owned, entry)
		}
	}
	c.opts.Ledger.RecordOwnerPRs(c.listedAt, owned)
}

func (c *OwnerPRCollector) ownerPR(pr github.OpenPR, rec store.ReviewRecord, err error) (store.OwnerPR, bool) {
	held := AutomationHeld(pr)
	if !pr.ViewerAuthored || pr.CrossRepository || !held && !pr.Draft || !matchesIdlePR(c.opts.Repo, pr.Number, pr.URL) {
		return store.OwnerPR{}, false
	}
	recorded := err == nil
	if errors.Is(err, store.ErrReviewRecordMissing) && !held || len(agentProviders(pr.Labels)) == 0 && !recorded {
		return store.OwnerPR{}, false
	}
	entry := store.OwnerPR{Number: pr.Number, URL: pr.URL, Title: pr.Title, IssueNumber: ownerPRIssue(pr, rec), Status: store.OwnerPRHumanReview}
	answer := c.answers[pr.Number]
	if answer.key != c.answerKey(pr, rec, err) {
		answer = ownerPRAnswer{}
	}
	entry.Resumable = answer.resumable
	entry.Approved = recorded && !held && approvalStands(pr, rec)
	if !answer.checkedAt.IsZero() {
		entry.CheckedAt = &answer.checkedAt
	}
	if answer.retryAt.IsZero() {
		entry.Evidence = answer.key
	}
	switch {
	case held:
		entry.HoldLabels, entry.Reason = holdLabels(pr), answer.reason
	case !recorded:
		entry.Reason = reasonRecordUnreadable
	case releasedByPerson(rec):
		return store.OwnerPR{}, false
	case rec.Escalation != nil:
		entry.Reason = stopReason(escalationReason(rec.Escalation.Reason), rec.Round, rec.MaxRounds)
	case !entry.Approved && (c.resumeExcluded(pr) || entry.CheckedAt != nil && !entry.Resumable):
		entry.Reason = reasonNoResume
	default:
		entry.Reason = interruptedStep(rec, pr.HeadSHA)
	}
	if entry.Resumable && !held {
		entry.Status = store.OwnerPRResume
	}
	return entry, true
}

func (c *OwnerPRCollector) record(pr github.OpenPR) (store.ReviewRecord, error) {
	if c.opts.Records == nil {
		return store.ReviewRecord{}, errReviewRecordsUnavailable
	}
	rec, err := c.opts.Records.Load(pr.Number)
	if err == nil && rec.Branch != pr.HeadRef {
		return store.ReviewRecord{}, store.ErrReviewRecordMissing
	}
	return rec, err
}

func ownerPRIssue(pr github.OpenPR, rec store.ReviewRecord) int {
	switch {
	case rec.Issue > 0:
		return rec.Issue
	case isArchiveBranch(pr.HeadRef):
		return 0
	case len(pr.Issues) == 1:
		return pr.Issues[0]
	}
	return issueFromBranch(pr.HeadRef)
}

func releasedByPerson(rec store.ReviewRecord) bool {
	if rec.Escalation == nil {
		return rec.ResumeHandoff != nil && rec.LegacyPromotion == nil
	}
	return slices.ContainsFunc(rec.Effects, func(e store.ReviewEffect) bool {
		return e.Kind == store.ReviewEffectLabel && e.State == store.ReviewEffectConfirmed
	})
}

func approvalStands(pr github.OpenPR, rec store.ReviewRecord) bool {
	v := rec.Verdict
	if rec.Phase != store.ReviewPhaseVerdict || v == nil || v.Verdict != store.ReviewVerdictApprove || rec.Escalation != nil || rec.ResumeHandoff != nil ||
		!strings.EqualFold(pr.HeadSHA, rec.HeadSHA) || pr.BaseRef != "main" || v.BaseSHA == "" || v.BaseSHA != pr.BaseSHA || pr.Mergeable == github.MergeableConflicting {
		return false
	}
	return slices.ContainsFunc(rec.Effects, func(e store.ReviewEffect) bool {
		return confirmedComment(e) && e.Round == rec.Round && e.HeadSHA == rec.HeadSHA
	})
}

func stopReason(reason escalationReason, round, maxRounds int) string {
	switch reason {
	case roundsExhausted:
		return fmt.Sprintf("review limit reached (%d/%d)", round, maxRounds)
	case reviewerFailed:
		return "reviewer failed"
	case reviewerRejected:
		return "reviewer answer rejected"
	case ciBlocked:
		return "CI is blocked: " + string(ciBlocked)
	}
	return string(reason)
}

func interruptedStep(rec store.ReviewRecord, head string) string {
	switch {
	case rec.UnstartedReview:
		return "the review has not started"
	case rec.Phase == store.ReviewPhaseReview:
		return fmt.Sprintf("review round %d did not finish", rec.Round)
	case rec.Verdict.Verdict == store.ReviewVerdictApprove && !strings.EqualFold(head, rec.HeadSHA):
		return fmt.Sprintf("review round %d has not started again after a conflict repair", rec.Round)
	case rec.Verdict.Verdict == store.ReviewVerdictApprove:
		return "the review approved the PR, but it is still a Draft"
	case suggestionOnlyRequest(reviewResult(rec.Verdict)):
		return string(suggestionOnlyVerdict)
	case rec.Phase == store.ReviewPhaseVerdict:
		return fmt.Sprintf("the fix after review round %d has not started", rec.Round)
	case rec.Phase == store.ReviewPhasePush && !strings.EqualFold(head, rec.HeadSHA):
		return fmt.Sprintf("review round %d has not started", rec.Round+1)
	}
	return fmt.Sprintf("the fix after review round %d did not finish", rec.Round)
}
