package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strconv"
	"strings"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/git"
	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
)

func resolvePublishedConflict(ctx context.Context, logger *slog.Logger, r *conflictRepairer,
	review bool, draft func(ctx context.Context, repo, prURL string) error, newLoop func() *reviewLoop,
) conflictAction {
	before := func(ctx context.Context) escalationReason {
		traceFrom(ctx).phase(store.RepairConflict, r.currentHead())
		if !review || r.draft {
			r.returnedToDraft = r.draft
			return ""
		}
		if err := draft(ctx, r.repo, r.prURL); err != nil {
			if ctx.Err() == nil {
				logger.Error("failed to return conflicting PR to Draft", "err", err)
			}
			return conflictDraftFailed
		}
		r.draft, r.returnedToDraft = true, true
		traceFrom(ctx).phase(store.RepairDraft, r.currentHead())
		logger.Info("returned conflicting PR to Draft for repair", "pr_url", r.prURL)
		return ""
	}
	published := r.currentHead()
	canceled := func() conflictAction {
		if review && r.draft && !strings.EqualFold(r.currentHead(), published) && drained(ctx) {
			return reviewRepair(ctx, logger, r, review, newLoop)
		}
		return conflictAction{stop: true, outcome: monitorCanceled}
	}
	switch r.ensureClean(ctx, before) {
	case gateClean:
		logger.Info("GitHub reports a conflict but the local merge check is clean; rechecking later")
		return conflictAction{}
	case gateCanceled:
		return canceled()
	case gatePaused:
		return r.draftStop(conflictAction{stop: true, outcome: monitorEscalated}, repairQuotaExhausted)
	case gateHeadUnconfirmed, gateBlocked:
		return r.draftStop(conflictAction{stop: true, outcome: monitorEscalated}, repairUnconfirmed)
	case gateEnded:
		return conflictAction{stop: true, outcome: r.ended}
	case gateFailed:
		return conflictAction{stop: true, outcome: monitorEscalated, escalate: r.failure}
	case gateChecksFailed:
		action := r.withheldChecksAction(logger)
		if action.outcome == monitorCanceled {
			return canceled()
		}
		return r.draftStop(action, repairUnconfirmed)
	}
	return reviewRepair(ctx, logger, r, review, newLoop)
}

func (r *conflictRepairer) draftStop(action conflictAction, reason escalationReason) conflictAction {
	if r.draft && action.escalate == "" {
		action.escalate = reason
	}
	return action
}

func reviewRepair(ctx context.Context, logger *slog.Logger, r *conflictRepairer, review bool, newLoop func() *reviewLoop) conflictAction {
	if !review {
		return conflictAction{head: r.head}
	}
	loop := newLoop()
	if loop == nil {
		return conflictAction{head: r.head}
	}
	if drained(ctx) {
		return loop.leaveRepairForResume(logger, r.currentHead())
	}
	loop.conflicts, loop.repaired = r, true
	switch outcome := loop.run(ctx); outcome {
	case reviewApproved:
		co, err := r.verifyCheckout(ctx, r.workDir, r.repo, r.branch)
		if err != nil {
			if ctx.Err() != nil {
				return conflictAction{stop: true, outcome: monitorCanceled}
			}
			logger.Error("cannot read the approved head after conflict repair", "err", err)
			return conflictAction{stop: true, outcome: monitorEscalated, escalate: conflictUnsafe}
		}
		if !strings.EqualFold(co.HeadSHA, r.expectedHead) {
			logger.Error("checkout changed after approval", "expected", r.expectedHead, "local_head", co.HeadSHA)
			return conflictAction{stop: true, outcome: monitorEscalated, escalate: conflictUnsafe}
		}
		return conflictAction{head: co.HeadSHA}
	case reviewCanceled:
		if drained(ctx) {
			return loop.leaveRepairForResume(logger, r.currentHead())
		}
		return conflictAction{stop: true, outcome: monitorCanceled}
	case reviewMerged:
		return conflictAction{stop: true, outcome: monitorMerged}
	case reviewClosed:
		return conflictAction{stop: true, outcome: monitorClosed}
	case reviewPaused:
		return conflictAction{stop: true, outcome: monitorEscalated, escalate: repairQuotaExhausted}
	default:
		if loop.handedOff() {
			return conflictAction{stop: true, outcome: monitorHandoff}
		}
		return conflictAction{stop: true, outcome: monitorEscalated}
	}
}

var issueBranchRe = regexp.MustCompile(`(?:^|/)issue-(\d+)(?:-|$)`)

func issueFromBranch(branch string) int {
	m := issueBranchRe.FindStringSubmatch(branch)
	if m == nil {
		return 0
	}
	n, err := strconv.Atoi(m[1])
	if err != nil {
		return 0
	}
	return n
}

func isArchiveBranch(branch string) bool {
	return github.ParseArchiveBranch(branch) > 0
}

type publishedRepair struct {
	ci            *github.CIFailure
	repo          string
	reviewEnabled bool
	logger        *slog.Logger
	attributed    bool
	issueNumber   int
	snapshot      func(ctx context.Context, repo, prURL string) (github.PRSnapshot, error)
	report        conflictReporter

	prepare       func(ctx context.Context, prNumber int, branch string) (dir, head string, release func(), err error)
	issue         func(ctx context.Context, number int) (*github.Issue, error)
	buildTask     func(issue *github.Issue) (taskPrompts, error)
	archiveTask   func() (taskPrompts, error)
	newRepairer   func(dir, branch, prURL, subject string, task taskPrompts, logger *slog.Logger) *conflictRepairer
	draft         func(ctx context.Context, repo, prURL string) error
	newReviewLoop func(issue *github.Issue, task taskPrompts, dir, branch, prURL string, logger *slog.Logger) *reviewLoop
	setUp         func(ctx context.Context, logger *slog.Logger, dir, branch, head string, approve func(context.Context) error) error
	approve       func(ctx context.Context, issue github.Issue) error
	newCIChecks   func(logger *slog.Logger, issue *github.Issue, workflow, dir, branch string, attempt int) *issueChecks
	claimCheck    func(issue *github.Issue) claimCheck
	repository    *config.RepositoryConfig
	verifyBranch  func(ctx context.Context, path, repo, branch, head string) error
	updates       *branchUpdater

	tele *Telemetry
}

var errRepairSkipped = errors.New("repair skipped")

func (p *publishedRepair) repair(ctx context.Context, snap github.PRSnapshot, state *prRepairState) (action conflictAction, err error) {
	logger := p.logger
	if logger == nil {
		logger = slog.Default()
	}
	logger = logger.With("pr_url", snap.URL, "branch", snap.HeadRefName)
	if traceFrom(ctx) == nil {
		tr := p.tele.beginRepair(snap)
		defer func() {
			if err == nil && !action.stop && ctx.Err() == nil {
				tr.waitAfterRepair(state.currentHead())
			}
			tr.finishRepair(ctx.Err() != nil, action, err)
		}()
		ctx = withTrace(ctx, tr)
	}
	if ctx.Err() != nil {
		return conflictAction{stop: true, outcome: monitorCanceled}, nil
	}
	pr := publishedPR{repo: p.repo, url: snap.URL, branch: snap.HeadRefName}
	if p.attributed {
		labels, attributed := idleRepairLabels(snap.Labels)
		if !attributed {
			return conflictAction{}, errRepairSkipped
		}
		pr.recoveredLabels = labels
	}
	if err := pr.admit(snap, snap.HeadSHA); err != nil {
		logger.Warn("PR is not eligible for conflict repair", "err", err)
		if outcome, ok := endedPR(err); ok {
			traceFrom(ctx).observeMerge(snap)
			return conflictAction{stop: true, outcome: outcome}, nil
		}
		if p.attributed {
			return conflictAction{}, errRepairSkipped
		}
		return conflictAction{stop: true, outcome: monitorEscalated}, nil
	}
	if p.report != nil {
		defer func() {
			if action.escalate == "" || err != nil || ctx.Err() != nil {
				return
			}
			head := state.expectedHead
			if head == "" {
				head = snap.HeadSHA
			}
			p.report(ctx, pr, head, action.escalate)
			action.escalate = ""
		}()
	}
	if state.expectedHead != "" && !strings.EqualFold(state.expectedHead, snap.HeadSHA) {
		logger.Error("conflicting PR head changed outside dumb-factory", "expected", state.expectedHead, "head", snap.HeadSHA)
		return conflictAction{stop: true, outcome: monitorEscalated, escalate: conflictUnsafe}, nil
	}

	var issue *github.Issue
	subject := "OpenSpec archive pull request " + snap.URL
	review := false
	if p.issueNumber != 0 || !isArchiveBranch(snap.HeadRefName) {
		n := p.issueNumber
		if n == 0 {
			n = issueFromBranch(snap.HeadRefName)
		}
		if n == 0 {
			logger.Error("cannot determine the issue of a conflicting factory PR")
			return conflictAction{stop: true, outcome: monitorEscalated, escalate: conflictIssueUnknown}, nil
		}
		iss, err := p.issue(ctx, n)
		if err != nil {
			if errors.Is(err, context.Canceled) {
				return conflictAction{stop: true, outcome: monitorCanceled}, nil
			}
			return conflictAction{}, fmt.Errorf("load issue #%d: %w", n, err)
		}
		issue = iss
		ctx = context.WithValue(ctx, launchIssueKey{}, *iss)
		subject = fmt.Sprintf("issue #%d: %s", iss.Number, iss.Title)
		review = p.reviewEnabled
	} else {
		ctx = context.WithValue(ctx, launchIssueKey{}, github.Issue{})
	}
	task, err := p.task(issue)
	if err != nil {
		return conflictAction{}, fmt.Errorf("resolve repair procedure: %w", err)
	}

	dir, head, release, err := p.prepare(ctx, snap.Number, snap.HeadRefName)
	if err != nil {
		switch {
		case errors.Is(err, context.Canceled):
			return conflictAction{stop: true, outcome: monitorCanceled}, nil
		case errors.Is(err, git.ErrBranchBusy):
			logger.Info("branch is checked out by another worker; not repairing now")
			return conflictAction{}, errRepairSkipped
		case errors.Is(err, git.ErrBranchDiverged):
			logger.Error("local branch has unpublished commits; not repairing", "err", err)
			return p.reportWorkspaceChange(ctx, logger, pr, conflictLocalDiverged)
		}
		return conflictAction{}, fmt.Errorf("prepare branch worktree: %w", err)
	}
	defer release()
	if !strings.EqualFold(head, snap.HeadSHA) {
		logger.Error("PR head changed before repair; not repairing", "expected", snap.HeadSHA, "fetched", head)
		return p.reportWorkspaceChange(ctx, logger, pr, conflictUnsafe)
	}
	if state.expectedHead == "" {
		state.expectedHead = head
	}
	if issue != nil && p.setUp != nil {
		if action, ok, err := p.setUpIdleRepair(ctx, logger, pr, *issue, dir, head); !ok {
			return action, err
		}
	}

	r := p.newRepairer(dir, snap.HeadRefName, snap.URL, subject, task, logger)
	r.prURL = snap.URL
	r.prRepairState = state
	r.recoveredLabels = pr.recoveredLabels
	p.checkCIFixes(r, logger, issue, task, p.approve)
	if issue != nil {
		r.checks = p.recoveredChecks(logger, dir, snap.HeadRefName, *issue, p.approve)
	}
	newLoop := func() *reviewLoop {
		return p.newReviewLoop(issue, task, dir, snap.HeadRefName, snap.URL, logger)
	}
	if p.ci != nil {
		action, err = r.recoverCI(ctx, snap, p.ci, review, p.draft, newLoop)
	} else {
		action = resolvePublishedConflict(ctx, logger, r, review, p.draft, newLoop)
	}
	pr.draft, pr.previousHead = r.draft, r.previousHead
	if action.stop && (action.outcome == monitorMerged || action.outcome == monitorClosed) {
		return action, err
	}
	if p.attributed && r.failure == prWriteBlocked && !r.draft {
		return conflictAction{}, errRepairSkipped
	}
	return action, err
}

func (p *publishedRepair) setUpIdleRepair(ctx context.Context, logger *slog.Logger, pr publishedPR, issue github.Issue, dir, head string) (conflictAction, bool, error) {
	var approve func(context.Context) error
	if p.approve != nil {
		approve = func(ctx context.Context) error { return p.approve(ctx, issue) }
	}
	err := p.setUp(ctx, logger, dir, pr.branch, head, approve)
	switch {
	case err == nil:
		return conflictAction{}, true, nil
	case setupInterrupted(ctx, err):
		return conflictAction{stop: true, outcome: monitorCanceled}, false, nil
	case errors.Is(err, errSetupCheckout):
		logger.Error("repair worktree changed before setup; not repairing", "err", err)
		action, err := p.reportWorkspaceChange(ctx, logger, pr, conflictUnsafe)
		return action, false, err
	case errors.Is(err, errSetupApproval):
		return conflictAction{}, false, err
	}
	logger.Error("setup failed in the repair worktree; not repairing", "err", err)
	return conflictAction{stop: true, outcome: monitorEscalated}, false, nil
}

func (p *publishedRepair) checkCIFixes(r *conflictRepairer, logger *slog.Logger, issue *github.Issue, task taskPrompts,
	approve func(context.Context, github.Issue) error,
) {
	if issue == nil || p.newCIChecks == nil {
		return
	}
	if p.claimCheck != nil {
		r.verifyClaim = p.claimCheck(issue)
	}
	dir, branch := r.workDir, r.branch
	r.newCIChecks = func(attempt int) *issueChecks {
		return p.newCIChecks(logger, issue, task.implement, dir, branch, attempt)
	}
	if approve != nil {
		r.approve = func(ctx context.Context) error { return approve(ctx, *issue) }
	}
}

func (p *publishedRepair) recoveredChecks(logger *slog.Logger, dir, branch string, issue github.Issue,
	approve func(context.Context, github.Issue) error,
) *hostChecks {
	if len(p.repository.DeclaredChecks()) == 0 || p.verifyBranch == nil {
		return nil
	}
	checks := &hostChecks{
		repository: p.repository, logger: logger, dir: dir, recovered: true,
		verifyCheckout: func(ctx context.Context, head string) error {
			return p.verifyBranch(ctx, dir, p.repo, branch, head)
		},
	}
	if approve != nil {
		checks.approve = func(ctx context.Context) error { return approve(ctx, issue) }
	}
	return checks
}

func (p *publishedRepair) task(issue *github.Issue) (taskPrompts, error) {
	switch {
	case issue != nil && p.buildTask != nil:
		return p.buildTask(issue)
	case issue == nil && p.archiveTask != nil:
		return p.archiveTask()
	}
	return taskPrompts{}, nil
}

func (p *publishedRepair) reportWorkspaceChange(ctx context.Context, logger *slog.Logger, pr publishedPR, reason escalationReason) (conflictAction, error) {
	err := pr.escalationCheck(p.snapshot, "", true)(ctx)
	if ctx.Err() != nil {
		return conflictAction{stop: true, outcome: monitorCanceled}, nil
	}
	if outcome, ok := endedPR(err); ok {
		return conflictAction{stop: true, outcome: outcome}, nil
	}
	if err != nil {
		logger.Warn("PR cannot be verified for conflict escalation", "err", err)
		if p.attributed {
			return conflictAction{}, errRepairSkipped
		}
		return conflictAction{stop: true, outcome: monitorEscalated}, nil
	}
	return conflictAction{stop: true, outcome: monitorEscalated, escalate: reason}, nil
}

type conflictReconciler struct {
	onCI     ciHandler
	repo     string
	logger   *slog.Logger
	registry *prRegistry

	listOpen     func(ctx context.Context) ([]github.PullRequest, error)
	snapshot     func(ctx context.Context, repo, prURL string) (github.PRSnapshot, error)
	branchHead   func(ctx context.Context, repo, branch string) (string, error)
	repair       func(ctx context.Context, snap github.PRSnapshot, state *prRepairState) (conflictAction, error)
	report       func(ctx context.Context, snap github.PRSnapshot, reason escalationReason, external bool) bool
	sleep        func(ctx context.Context, d time.Duration) error
	unknownRetry time.Duration
	updates      *branchUpdater
	claim        claimReader
	tele         *Telemetry

	attempted map[string]string
}

const (
	reconcileUnknownReads = 4
	reconcileUnknownRetry = 5 * time.Second
)

func (c *conflictReconciler) observer(pr github.PullRequest, state *prRepairState) *mergeObserver {
	return &mergeObserver{
		repo: c.repo, prURL: pr.URL, branch: pr.HeadRef, state: state, snapshot: c.snapshot, updates: c.updates, tele: c.tele,
		updatable: func(snap github.PRSnapshot) bool { return eligibleForIdleRepair(pr, snap) },
		claimed: func(ctx context.Context, snap github.PRSnapshot) error {
			if isArchiveBranch(snap.HeadRefName) {
				return nil
			}
			issue, err := claimedIssue(ctx, c.claim, c.repo, snap)
			if err != nil {
				return err
			}
			if hint := issueFromBranch(snap.HeadRefName); hint != 0 && hint != issue {
				return github.ErrUnverifiedClaim
			}
			state.update.issue = issue
			return nil
		},
	}
}

func (c *conflictReconciler) settledSnapshot(ctx context.Context, logger *slog.Logger, pr github.PullRequest, observer *mergeObserver) (github.PRSnapshot, error) {
	state := observer.state
	baseSleep := c.sleep
	if baseSleep == nil {
		baseSleep = sleepCtx
	}
	sleep := func(ctx context.Context, d time.Duration) error {
		return scheduledSleep(ctx, baseSleep, d)
	}
	delay := c.unknownRetry
	if delay <= 0 {
		delay = reconcileUnknownRetry
	}
	matchesSource := func(snap github.PRSnapshot) bool {
		return matchesLivePRSource(c.repo, pr.Number, pr.HeadRef, snap)
	}
	for read := 1; ; read++ {
		snap, err := state.readSnapshot(ctx, logger, sleep, func(snap github.PRSnapshot) bool {
			return matchesSource(snap) && eligibleForIdleRepair(pr, snap)
		}, func(ctx context.Context) (github.PRSnapshot, error) {
			return c.snapshot(ctx, c.repo, pr.URL)
		})
		if err != nil || ctx.Err() != nil || !matchesSource(snap) {
			return snap, err
		}
		if err := observer.settleUpdate(ctx, snap); err != nil {
			return snap, err
		}
		state.confirmHead(snap.HeadSHA)
		if !eligibleForIdleRepair(pr, snap) ||
			state.externalHead != "" || compareIdleHeads(pr.HeadSHA, snap.HeadSHA, state.expectedHead) != idleHeadMatches {
			return snap, nil
		}
		if snap.MergeableKnown() || read >= reconcileUnknownReads {
			return snap, nil
		}
		if err := sleep(ctx, delay); err != nil {
			return snap, err
		}
		delay *= 2
	}
}

func (c *conflictReconciler) updateArchives(ctx context.Context) {
	logger := c.logger
	if logger == nil {
		logger = slog.Default()
	}
	prs, err := c.listOpen(ctx)
	if err != nil {
		if !idleStopped(ctx) {
			logger.Warn("listing open archive PRs failed; retrying later", "err", err)
		}
		return
	}
	for _, pr := range prs {
		if idleStopped(ctx) {
			return
		}
		if isArchiveBranch(pr.HeadRef) && c.tracked(pr) {
			c.updateArchive(ctx, logger.With("pr_url", pr.URL), pr)
		}
	}
}

func (c *conflictReconciler) updateArchive(ctx context.Context, logger *slog.Logger, pr github.PullRequest) {
	state := c.registry.acquire(pr.URL)
	if state == nil {
		return
	}
	defer c.registry.release(pr.URL)
	if state.expectedHead == "" && state.externalHead == "" {
		state.expectedHead = pr.HeadSHA
	}
	observer := c.observer(pr, state)
	o := observer.read(ctx)
	if o.err != nil && ctx.Err() == nil {
		logger.Warn("archive PR observation incomplete", "err", o.err)
	}
	if o.kind == observedClean && !observer.updateSettling() {
		observer.updateBehind(ctx, o.snapshot)
	}
}

func (c *conflictReconciler) onIdle(ctx context.Context) IdleResult {
	if idleStopped(ctx) {
		return IdleResult{}
	}
	logger := c.logger
	if logger == nil {
		logger = slog.Default()
	}
	if c.attempted == nil {
		c.attempted = map[string]string{}
	}
	prs, err := c.listOpen(ctx)
	if errors.Is(err, context.Canceled) {
		return IdleResult{}
	}
	if err != nil {
		logger.Warn("conflict monitor: listing open PRs failed; deferring", "err", err)
		return IdleResult{Failed: true}
	}
	var res IdleResult
	for _, pr := range prs {
		if idleStopped(ctx) {
			return res
		}
		if !c.tracked(pr) || c.registry.watched(pr.URL) {
			continue
		}
		plog := logger.With("pr_url", pr.URL)
		action, err := c.reconcilePR(ctx, plog, pr)
		if errors.Is(err, context.Canceled) || (action.stop && action.outcome == monitorCanceled) {
			return res
		}
		if errors.Is(err, errRepairSkipped) {
			continue
		}
		if errors.Is(err, errPreviousPRHead) {
			plog.Info("conflict monitor: pushed PR head is still unconfirmed; deferring")
			continue
		}
		if err != nil {
			plog.Warn("conflict monitor: repair deferred", "err", err)
			res.Failed = true
			continue
		}
		if action.stop && action.outcome == monitorEscalated {
			res.Failed = true
		}
		if action.head != "" {
			res.Changed = true
		}
	}
	return res
}

func (c *conflictReconciler) reconcilePR(ctx context.Context, logger *slog.Logger, pr github.PullRequest) (conflictAction, error) {
	state := c.registry.acquire(pr.URL)
	if state == nil {
		return conflictAction{}, nil
	}
	defer c.registry.release(pr.URL)
	if state.expectedHead == "" && state.externalHead == "" {
		state.expectedHead = pr.HeadSHA
	}
	observer := c.observer(pr, state)
	snap, err := c.settledSnapshot(ctx, logger, pr, observer)
	if err != nil {
		return conflictAction{}, err
	}
	if ctx.Err() != nil {
		return conflictAction{}, ctx.Err()
	}
	if !matchesLivePRSource(c.repo, pr.Number, pr.HeadRef, snap) || state.isPreviousHead(snap.HeadSHA) {
		return conflictAction{}, nil
	}
	switch compareIdleHeads(pr.HeadSHA, snap.HeadSHA, state.expectedHead) {
	case idleHeadListingDiffers:
		logger.Info("conflict monitor: listed head differs from confirmed factory head; deferring",
			"listed", pr.HeadSHA, "confirmed", snap.HeadSHA)
		return conflictAction{}, nil
	case idleHeadChangedExternally:
		if state.externalHead == "" {
			state.externalHead = snap.HeadSHA
			state.externalHeadBranch = snap.HeadRefName
			logger.Warn("conflict monitor: PR head changed outside dumb-factory; repair blocked",
				"listed", pr.HeadSHA, "expected", state.expectedHead, "observed", snap.HeadSHA)
		}
	}
	if !eligibleForIdleRepair(pr, snap) {
		return conflictAction{}, nil
	}
	if state.externalHead != "" {
		if !snap.Conflicting() || state.externalHeadReported ||
			(state.isExpectedHead(snap.HeadSHA) && !confirmsBranchHead(ctx, c.branchHead, c.repo, snap)) {
			return conflictAction{}, nil
		}
		if ctx.Err() != nil {
			return conflictAction{}, ctx.Err()
		}
		if c.report != nil {
			state.externalHeadReported = c.report(ctx, snap, conflictUnsafe, true)
		}
		return conflictAction{stop: true, outcome: monitorEscalated, escalate: conflictUnsafe}, nil
	}
	if !snap.MergeableKnown() {
		logger.Info("conflict monitor: PR mergeability still unknown; deferring", "mergeable", snap.Mergeable)
		return conflictAction{}, nil
	}
	settling := observer.updateSettling()
	if !snap.Conflicting() {
		var action conflictAction
		if c.onCI != nil && !settling {
			action, err = c.onCI(ctx, snap, state)
		}
		if !action.stop && action.head == "" {
			observer.updateBehind(ctx, snap)
		}
		return action, err
	}
	if settling {
		logger.Info("conflict monitor: waiting for the requested branch update", "head", snap.HeadSHA)
		return conflictAction{}, nil
	}
	key := registryKey(pr.URL)
	if c.attempted[key] == snap.HeadSHA {
		logger.Debug("conflict monitor: head already handled", "head", snap.HeadSHA)
		return conflictAction{}, nil
	}
	logger.Info("conflict monitor: Ready factory PR conflicts with main; repairing", "head", snap.HeadSHA)
	action, err := c.repair(ctx, snap, state)
	if err != nil || (action.stop && action.outcome == monitorCanceled) {
		return action, err
	}
	if action.head != "" || action.stop {
		c.attempted[key] = snap.HeadSHA
	}
	if action.stop && action.escalate != "" && c.report != nil && ctx.Err() == nil {
		c.report(ctx, snap, action.escalate, false)
	}
	return action, nil
}

func reconcilerReport(logger *slog.Logger, repo string, recovered conflictReporter, writes prWrites) func(context.Context, github.PRSnapshot, escalationReason, bool) bool {
	return func(ctx context.Context, snap github.PRSnapshot, reason escalationReason, external bool) bool {
		labels, _ := idleRepairLabels(snap.Labels)
		if external {
			return writes.reportExternalConflict(ctx, logger, repo, snap.URL, snap.Number, snap.HeadRefName, snap.HeadSHA, labels)
		}
		pr := publishedPR{repo: repo, url: snap.URL, branch: snap.HeadRefName, recoveredLabels: labels}
		return recovered(ctx, pr, snap.HeadSHA, reason)
	}
}

func newPublishedRepair(cfg *config.Config, owner, repo, repoRoot, logDir string, slots int, wm *git.WorktreeManager, logger *slog.Logger,
	gate *providerGate, records *store.ReviewRecords,
) *publishedRepair {
	w := &issueWorker{cfg: cfg, repoRoot: repoRoot, logDir: logDir, slots: slots, wm: wm, logger: logger, gate: gate, records: records, claim: github.NewClient(nil).VerifyPRIssueClaim}
	return &publishedRepair{
		repo:          cfg.Repo,
		reviewEnabled: reviewEnabled(cfg),
		logger:        logger,
		snapshot:      github.FetchPRSnapshot,
		prepare: func(ctx context.Context, prNumber int, branch string) (string, string, func(), error) {
			name := "repair-pr-" + strconv.Itoa(prNumber)
			dir, head, err := wm.PrepareBranch(ctx, name, branch)
			release := func() {
				if cerr := wm.CleanupNamed(name); cerr != nil {
					logger.Warn("failed to clean up repair worktree", "worktree_name", name, "err", cerr)
				}
			}
			if err != nil {
				release()
				return "", "", nil, err
			}
			return dir, head, release, nil
		},
		issue: func(ctx context.Context, n int) (*github.Issue, error) {
			iss, err := github.GetIssue(ctx, owner, repo, n)
			if err != nil {
				return nil, err
			}
			return &iss, nil
		},
		buildTask: func(issue *github.Issue) (taskPrompts, error) {
			return buildTaskPrompts(logger, cfg, repoRoot, issue)
		},
		archiveTask: func() (taskPrompts, error) {
			skill, err := resolveProcedure(logger, cfg, repoRoot, config.RoleArchive)
			if err != nil {
				return taskPrompts{}, err
			}
			return archiveTaskPrompts(skill), nil
		},
		newRepairer: func(dir, branch, prURL, subject string, task taskPrompts, logger *slog.Logger) *conflictRepairer {
			r := newHostRepairer(wm, cfg.Repo, dir, branch, subject, task, logger, func(attempt int) runner.Coder {
				return gate.gateCoder(w.newCoder(fmt.Sprintf("conflict-%s-%d", strings.ReplaceAll(branch, "/", "-"), attempt), logger), roleConflict)
			})
			r.provider = cfg.Coder.ResolvedCoder().Provider
			r.newCICoder = w.ciCoder(logger, task)
			r.prURL, r.handoff = prURL, w
			return r.resumeAfterPause(gate, nil)
		},
		draft: github.DraftPR,
		newReviewLoop: func(issue *github.Issue, task taskPrompts, dir, branch, prURL string, logger *slog.Logger) *reviewLoop {
			return w.newReviewLoop(issue, task, dir, branch, prURL, logger)
		},
		setUp:        branchSetup(cfg, wm),
		approve:      issueApproval(gate),
		newCIChecks:  w.newCIChecks,
		claimCheck:   w.claimCheck,
		repository:   cfg.Repository,
		verifyBranch: wm.VerifyBranchWorktree,
	}
}
