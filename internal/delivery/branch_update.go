package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"dumb-factory/internal/git"
	"dumb-factory/internal/github"
	"dumb-factory/internal/shutdown"
	"dumb-factory/internal/store"
)

const (
	branchRuleRefresh    = 10 * time.Minute
	branchRuleRetry      = time.Minute
	branchUpdateAttempts = 3
	branchUpdateSettle   = time.Minute
	branchUpdateCooldown = 10 * time.Minute
)

type branchUpdate struct {
	head, main  string
	attempts    int
	last        time.Time
	account     int64
	issue       int
	from, until time.Time
	unverified  int
}

func (b branchUpdate) pending(head string) bool {
	return !b.from.IsZero() && b.head != "" && strings.EqualFold(b.head, head)
}

func (b branchUpdate) awaitsOtherAccount(account int64, now time.Time) bool {
	return b.account != account && !b.from.IsZero() && !now.After(b.until)
}

func (b *branchUpdate) requested(account int64, started, finished time.Time) {
	if started.After(b.until) {
		b.account, b.from = account, started
	}
	b.until = finished.Add(branchUpdateSettle)
}

type branchUpdater struct {
	client  *github.Client
	repo    string
	repoDir string
	logger  *slog.Logger
	verify  func(ctx context.Context, branch, previous, updated string) error
	now     func() time.Time

	mu       sync.Mutex
	strict   bool
	next     time.Time
	reported map[string]bool
}

func newBranchUpdater(repo string, wm *git.WorktreeManager, logger *slog.Logger) *branchUpdater {
	u := &branchUpdater{client: github.NewClient(nil), repo: repo, logger: logger, now: time.Now, verify: wm.VerifyBranchUpdate}
	if wm != nil {
		u.repoDir = wm.RepositoryDir()
	}
	return u
}

func (u *branchUpdater) required(ctx context.Context) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	now := u.now()
	if now.Before(u.next) {
		return u.strict
	}
	strict, err := u.client.RequiresUpToDateMain(ctx, u.repo)
	if ctx.Err() != nil {
		return false
	}
	u.strict, u.next = strict, now.Add(branchRuleRefresh)
	if err == nil {
		return strict
	}
	if !errors.Is(err, github.ErrForbidden) && !errors.Is(err, github.ErrNotFound) {
		u.next = now.Add(branchRuleRetry)
	}
	if reason := err.Error(); !u.reported[reason] {
		if u.reported == nil {
			u.reported = map[string]bool{}
		}
		u.reported[reason] = true
		u.logger.Warn("cannot read whether main requires up-to-date branches; leaving PR branches unchanged", "err", err)
	}
	return false
}

func (m *mergeObserver) updateSettling() bool {
	return m.updates != nil && m.state.update.pending(m.state.expectedHead) &&
		m.updates.now().Before(m.state.update.until)
}

func (m *mergeObserver) updateBehind(ctx context.Context, snap github.PRSnapshot) bool {
	u, head := m.updates, m.state.expectedHead
	if u == nil || shutdown.SchedulingStopped(ctx) || !m.admitsUpdate(snap) || !u.required(ctx) {
		return false
	}
	logger := u.logger.With("pr_url", m.prURL, "head", head)
	behind, main, err := u.client.CommitsBehindMain(ctx, m.repo, head)
	if err != nil {
		if ctx.Err() == nil {
			logger.Warn("could not compare the PR branch with main; retrying later", "err", err)
		}
		return false
	}
	if behind == 0 || !m.state.update.begin(head, main, u.now()) {
		return false
	}
	fresh, err := m.snapshot(ctx, m.repo, m.prURL)
	if err != nil || fresh.Conflicting() || !m.admitsUpdate(fresh) {
		return false
	}
	if m.claimed != nil {
		if err := m.claimed(ctx, fresh); err != nil {
			if ctx.Err() == nil {
				logger.Warn("issue claim is not verified; leaving the PR branch unchanged", "err", err)
			}
			return false
		}
	}
	account, err := u.client.AccountID(ctx)
	if err != nil {
		if ctx.Err() == nil {
			logger.Warn("could not read the gh account; leaving the PR branch unchanged", "err", err)
		}
		return false
	}
	update := &m.state.update
	if shutdown.SchedulingStopped(ctx) || update.awaitsOtherAccount(account, u.now()) {
		return false
	}
	update.attempts++
	update.last = u.now()
	err = u.client.UpdatePRBranch(ctx, m.repo, fresh.Number, head)
	if errors.Is(err, github.ErrUpdateRejected) {
		update.attempts = branchUpdateAttempts
		logger.Warn("GitHub did not update the PR branch", "behind", behind, "main", main, "err", err)
		return false
	}
	if errors.Is(err, github.ErrUpdateNotStarted) {
		logger.Warn("could not request the PR branch update; retrying later", "attempt", update.attempts, "err", err)
		return true
	}
	update.requested(account, update.last, u.now())
	if err != nil {
		logger.Warn("result of the PR branch update is unknown; reading the PR before another attempt", "attempt", update.attempts, "err", err)
		return true
	}
	logger.Info("requested an update of the PR branch from main", "behind", behind, "main", main, "attempt", update.attempts)
	return true
}

func (b *branchUpdate) begin(head, main string, now time.Time) bool {
	switch {
	case !strings.EqualFold(b.head, head):
		*b = branchUpdate{head: head, main: main}
	case b.main != main:
		b.main, b.attempts = main, 0
	case b.attempts >= branchUpdateAttempts:
		if now.Sub(b.last) < branchUpdateCooldown {
			return false
		}
		b.attempts = 0
	}
	return true
}

func (m *mergeObserver) admitsUpdate(snap github.PRSnapshot) bool {
	pr := publishedPR{repo: m.repo, url: m.prURL, branch: m.branch}
	return m.state.externalHead == "" && pr.admit(snap, m.state.expectedHead) == nil && (m.updatable == nil || m.updatable(snap))
}

func (m *mergeObserver) settleUpdate(ctx context.Context, snap github.PRSnapshot) error {
	u, previous := m.updates, m.state.expectedHead
	if u == nil || !m.state.update.pending(previous) || m.state.externalHead != "" || m.state.isExpectedHead(snap.HeadSHA) ||
		!snap.URLVerified || !m.matchesBranch(snap) || !git.IsFullCommitSHA(snap.HeadSHA) {
		return nil
	}
	logger := u.logger.With("pr_url", m.prURL, "previous_head", previous, "head", snap.HeadSHA)
	err := u.verify(ctx, m.branch, strings.ToLower(previous), snap.HeadSHA)
	if err == nil {
		err = u.client.ConfirmBranchUpdate(ctx, m.repo, snap.HeadSHA, m.state.update.account, m.state.update.from, m.state.update.until)
	}
	if errors.Is(err, git.ErrNotBranchUpdate) || errors.Is(err, github.ErrUpdateNotRequested) {
		m.state.update = branchUpdate{}
		logger.Warn("the new PR head is not the requested update", "err", err)
		return nil
	}
	if err != nil {
		m.state.update.unverified++
		if (snap.IsMerged() || snap.IsClosed()) && !errors.Is(ctx.Err(), context.Canceled) && m.state.update.unverified >= branchUpdateAttempts {
			logger.Warn("could not verify the final PR head", "err", err)
			return nil
		}
		return fmt.Errorf("verify the updated PR head: %w", err)
	}
	tr := traceFrom(ctx)
	if tr == nil {
		tr = m.tele.beginUpdate(snap, m.state.update.issue)
		defer tr.finish(store.StatusSucceeded, store.StageCompleted, store.SummaryReady)
	}
	m.state.recordPush(previous, snap.HeadSHA)
	m.state.update = branchUpdate{}
	tr.recordChangeSize(ctx, u.repoDir, snap.HeadSHA)
	tr.milestone(store.MilestoneHeadChanged, m.prURL, snap.HeadSHA)
	switch {
	case !snap.DraftKnown:
	case snap.IsDraft:
		tr.phase(store.DraftObserved, snap.HeadSHA)
	default:
		tr.phaseMilestone(store.MilestoneReady, m.prURL, snap.HeadSHA, store.ReadyConfirmed)
	}
	logger.Info("updated the PR branch from main")
	return nil
}
