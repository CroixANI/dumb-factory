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
	ownerPRsFinalTimeout = 5 * time.Second

	reasonNoResume         = "the automated review stopped and its record does not allow a resume"
	reasonRecordUnreadable = "the review record cannot be read"
)

type OwnerPRLedger interface {
	RecordOwnerPRs(at time.Time, prs []store.OwnerPR) bool
	RecordOwnerPRsFailure(at time.Time) bool
}

type OwnerPROptions struct {
	Repo      string
	List      func(ctx context.Context) (github.OpenPRList, error)
	Ledger    OwnerPRLedger
	Records   *store.ReviewRecords
	MaxRounds int
	Now       func() time.Time
	Logger    *slog.Logger
}

type OwnerPRCollector struct {
	opts   OwnerPROptions
	budget *RequestBudget

	mu       sync.Mutex
	lastRead time.Time
}

func NewOwnerPRCollector(opts OwnerPROptions) *OwnerPRCollector {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	return &OwnerPRCollector{opts: opts, budget: NewRequestBudget(0, 0), lastRead: opts.Now()}
}

func (c *OwnerPRCollector) Claims(ctx context.Context) ([]github.OpenPRClaim, error) {
	list, err := c.read(ctx)
	return list.Claims, err
}

func (c *OwnerPRCollector) Refresh(ctx context.Context) {
	now := c.opts.Now()
	c.mu.Lock()
	stale := now.Sub(c.lastRead) >= ownerPRsMaxAge
	c.mu.Unlock()
	if c.opts.Ledger == nil || !stale || ctx.Err() != nil || !c.budget.Take(now) {
		return
	}
	if _, err := c.read(ctx); err != nil && ctx.Err() == nil {
		c.opts.Logger.Debug("open PR refresh failed", "err", err)
	}
}

func (c *OwnerPRCollector) Final() {
	if c.opts.Ledger == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), ownerPRsFinalTimeout)
	defer cancel()
	if _, err := c.read(ctx); err != nil {
		c.opts.Logger.Debug("final open PR read failed", "err", err)
		if ctx.Err() != nil {
			c.opts.Ledger.RecordOwnerPRsFailure(c.opts.Now())
		}
	}
}

func (c *OwnerPRCollector) read(ctx context.Context) (github.OpenPRList, error) {
	at := c.opts.Now()
	list, err := c.opts.List(ctx)
	if ctx.Err() != nil {
		return list, err
	}
	c.mu.Lock()
	if at.After(c.lastRead) {
		c.lastRead = at
	}
	c.mu.Unlock()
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
	default:
		c.opts.Ledger.RecordOwnerPRs(at, c.ownerPRs(list.PRs))
	}
	return list, err
}

func (c *OwnerPRCollector) ownerPRs(prs []github.OpenPR) []store.OwnerPR {
	owned := []store.OwnerPR{}
	for _, pr := range prs {
		if entry, ok := c.ownerPR(pr); ok {
			owned = append(owned, entry)
		}
	}
	return owned
}

func (c *OwnerPRCollector) ownerPR(pr github.OpenPR) (store.OwnerPR, bool) {
	held := AutomationHeld(pr)
	if !pr.ViewerAuthored || pr.CrossRepository || !held && !pr.Draft || !matchesIdlePR(c.opts.Repo, pr.Number, pr.URL) {
		return store.OwnerPR{}, false
	}
	rec, err := c.record(pr)
	recorded := err == nil
	if errors.Is(err, store.ErrReviewRecordMissing) && !held || len(agentProviders(pr.Labels)) == 0 && !recorded {
		return store.OwnerPR{}, false
	}
	entry := store.OwnerPR{Number: pr.Number, URL: pr.URL, Title: pr.Title, IssueNumber: ownerPRIssue(pr, rec), Status: store.OwnerPRHumanReview}
	switch {
	case held:
		entry.HoldLabels = holdLabels(pr)
		entry.Resumable = recorded && heldReviewResumable(rec, pr, c.opts.MaxRounds)
		if recorded && pr.HasLabel(automationStoppedLabel) {
			entry.Reason = recordedStop(rec)
		}
	case !recorded:
		entry.Reason = reasonRecordUnreadable
	case releasedByPerson(rec):
		return store.OwnerPR{}, false
	case rec.Escalation != nil:
		entry.Reason = recordedStop(rec)
	case interruptedReviewResumable(rec, pr, c.opts.MaxRounds):
		entry.Status, entry.Reason, entry.Resumable = store.OwnerPRResume, interruptedStep(rec, pr.HeadSHA), true
	default:
		entry.Reason = reasonNoResume
	}
	return entry, true
}

func (c *OwnerPRCollector) record(pr github.OpenPR) (store.ReviewRecord, error) {
	if c.opts.Records == nil {
		return store.ReviewRecord{}, store.ErrReviewRecordMissing
	}
	rec, err := c.opts.Records.Load(pr.Number)
	if err == nil && rec.Branch != pr.HeadRef {
		return store.ReviewRecord{}, store.ErrReviewRecordMissing
	}
	return rec, err
}

func holdLabels(pr github.OpenPR) []string {
	return slices.DeleteFunc([]string{automationStoppedLabel, needsHumanReviewLabel}, func(label string) bool { return !pr.HasLabel(label) })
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

func recordedStop(rec store.ReviewRecord) string {
	switch {
	case rec.Escalation != nil:
		return stopReason(escalationReason(rec.Escalation.Reason), rec.Round, rec.MaxRounds)
	case rec.ResumeHandoff != nil && rec.ResumeHandoff.LandedFix != nil:
		return stopReason(escalationReason(rec.ResumeHandoff.LandedFix.EscalationReason), rec.Round, rec.MaxRounds)
	}
	return ""
}

func stopReason(reason escalationReason, round, maxRounds int) string {
	switch reason {
	case roundsExhausted:
		return fmt.Sprintf("review limit reached (%d/%d)", round, maxRounds)
	case reviewerFailed:
		return "reviewer failed"
	case ciBlocked:
		return "CI is blocked: " + string(ciBlocked)
	}
	return string(reason)
}

func (tr *runTrace) escalated(reason string) {
	if tr == nil {
		return
	}
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if !tr.finished {
		tr.sum.EscalationReason = truncateText(reason, store.MaxOwnerPRReasonBytes)
		tr.send(nil)
	}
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

func interruptedReviewResumable(rec store.ReviewRecord, pr github.OpenPR, maxRounds int) bool {
	return rec.Escalation == nil && rec.ResumeHandoff == nil && resumableIdentity(rec, pr) && hasResumeStep(rec, pr.HeadSHA, maxRounds)
}

func heldReviewResumable(rec store.ReviewRecord, pr github.OpenPR, maxRounds int) bool {
	if pr.HasLabel(needsHumanReviewLabel) || !resumableIdentity(rec, pr) || !strings.EqualFold(rec.HeadSHA, pr.HeadSHA) {
		return false
	}
	switch handoff := rec.ResumeHandoff; {
	case handoff == nil:
		return technicalStop(rec) && hasResumeStep(rec, pr.HeadSHA, maxRounds)
	case handoff.LegacyFix != nil:
		return false
	case handoff.LandedFix != nil:
		return rec.Escalation == nil && handoff.LandedFix.FixSHA == rec.HeadSHA && rec.Phase != store.ReviewPhaseVerdict &&
			hasResumeStep(rec, pr.HeadSHA, maxRounds)
	}
	return technicalHandoffFix(rec, rec.ResumeHandoff.EscalationCommentID) && hasResumeStep(rec, pr.HeadSHA, maxRounds)
}

func resumableIdentity(rec store.ReviewRecord, pr github.OpenPR) bool {
	return pr.Draft && pr.BaseRef == "main" && len(agentProviders(pr.Labels)) == 1 && slices.Equal(pr.Issues, []int{rec.Issue}) &&
		rec.ReconciliationCandidate() && rec.LegacyPromotion == nil && rec.UnheldReadyAt == nil && rec.SuggestionHandoff == nil
}

func technicalStop(rec store.ReviewRecord) bool {
	if rec.Escalation == nil || rec.Escalation.Kind != store.ReviewEscalationTechnical ||
		escalationKind(escalationReason(rec.Escalation.Reason)) != store.ReviewEscalationTechnical || unsentPreservedFix(rec) {
		return false
	}
	key, err := recordMarker(rec, ReviewMarkerEscalation).Key()
	if err != nil {
		return false
	}
	comment := ""
	for _, e := range rec.Effects {
		switch {
		case e.Key == key:
			comment = e.CommentID
		case e.State == store.ReviewEffectPending:
			return false
		}
	}
	return recordedEffectsProblem(&rec, key, comment) == ""
}

func recordMarker(rec store.ReviewRecord, kind ReviewMarkerKind) ReviewMarker {
	return ReviewMarker{Repo: rec.Repository, PR: rec.PR, HeadSHA: rec.HeadSHA, Round: rec.Round, Kind: kind}
}

func hasResumeStep(rec store.ReviewRecord, head string, maxRounds int) bool {
	key, err := recordMarker(rec, ReviewMarkerReview).Key()
	if err != nil || pendingProblem(rec, key) != nil {
		return false
	}
	moved, later, err := recordHops(rec, strings.ToLower(head))
	if err != nil || len(later) > 0 && !unsentPreservedFix(rec) {
		return false
	}
	verdict := ""
	if rec.Verdict != nil {
		verdict = rec.Verdict.Verdict
	}
	published := slices.ContainsFunc(rec.Effects, func(e store.ReviewEffect) bool {
		return e.Key == key && e.State != store.ReviewEffectAbsent
	})
	limit := min(rec.MaxRounds, maxRounds)
	switch rec.Phase {
	case store.ReviewPhaseReview:
		return rec.Verdict == nil && rec.Round <= limit
	case store.ReviewPhaseVerdict:
		if verdict == store.ReviewVerdictApprove {
			return len(moved) == 0 || rec.Round <= limit
		}
		return verdict == store.ReviewVerdictRequestChanges && len(moved) == 0 &&
			(suggestionOnlyRequest(reviewResult(rec.Verdict)) || rec.Round < limit)
	case store.ReviewPhaseFix:
		return verdict == store.ReviewVerdictRequestChanges && published && len(moved) == 0 && rec.Round < limit
	case store.ReviewPhasePush:
		return verdict == store.ReviewVerdictRequestChanges && published && (len(moved) > 0 || len(later) > 0) && rec.Round < limit
	case store.ReviewPhaseApproved:
		return verdict == store.ReviewVerdictApprove && published && !slices.ContainsFunc(rec.Effects, func(e store.ReviewEffect) bool {
			return e.Kind == store.ReviewEffectReady && e.State == store.ReviewEffectConfirmed
		})
	}
	return false
}
