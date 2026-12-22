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
)

// resolvePublishedConflict handles a confirmed conflict on a published
// factory PR whose branch is checked out in r.workDir. When review is
// configured it first returns a Ready PR to Draft, then lets r repair and
// push, and finally repeats the configured review on the new head (which
// promotes the Draft again on approval). Without review the pushed repair
// is simply monitored further.
func resolvePublishedConflict(ctx context.Context, logger *slog.Logger, r *conflictRepairer,
	review bool, draft func(ctx context.Context, repo, prURL string) error, newLoop func() *reviewLoop,
) conflictAction {
	before := func(ctx context.Context) escalationReason {
		if !review || r.draft {
			return ""
		}
		if err := draft(ctx, r.repo, r.prURL); err != nil {
			if ctx.Err() == nil {
				logger.Error("failed to return conflicting PR to Draft", "err", err)
			}
			return conflictDraftFailed
		}
		r.draft = true
		logger.Info("returned conflicting PR to Draft for repair", "pr_url", r.prURL)
		return ""
	}
	switch r.ensureClean(ctx, before) {
	case gateClean:
		logger.Info("GitHub reports a conflict but the local merge check is clean; rechecking later")
		return conflictAction{}
	case gateCanceled:
		return conflictAction{stop: true, outcome: monitorCanceled}
	case gatePaused:
		// A provider quota stopped the repair without waiting (--once):
		// nothing was reported, so the PR is left as it is.
		return conflictAction{stop: true, outcome: monitorEscalated}
	case gateHeadUnconfirmed, gateBlocked:
		return conflictAction{stop: true, outcome: monitorEscalated}
	case gateEnded:
		return conflictAction{stop: true, outcome: r.ended}
	case gateFailed:
		return conflictAction{stop: true, outcome: monitorEscalated, escalate: r.failure}
	}
	return reviewRepair(ctx, logger, r, review, newLoop)
}

func reviewRepair(ctx context.Context, logger *slog.Logger, r *conflictRepairer, review bool, newLoop func() *reviewLoop) conflictAction {
	if !review {
		return conflictAction{head: r.head}
	}
	loop := newLoop()
	if loop == nil {
		return conflictAction{head: r.head}
	}
	loop.conflicts = r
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
		return conflictAction{stop: true, outcome: monitorCanceled}
	case reviewMerged:
		return conflictAction{stop: true, outcome: monitorMerged}
	case reviewClosed:
		return conflictAction{stop: true, outcome: monitorClosed}
	case reviewPaused:
		// A provider quota stopped the review without waiting (--once):
		// nothing was reported, so the open Draft is left as it is.
		return conflictAction{stop: true, outcome: monitorEscalated}
	default:
		// The review loop already reported and labeled the PR.
		if loop.handedOff() {
			return conflictAction{stop: true, outcome: monitorHandoff}
		}
		return conflictAction{stop: true, outcome: monitorEscalated}
	}
}

// issueBranchRe extracts the issue number from factory branch names such as
// feat/issue-72-conflicts or fix/issue-7.
var issueBranchRe = regexp.MustCompile(`(?:^|/)issue-(\d+)(?:-|$)`)

// issueFromBranch returns the issue number encoded in branch, or 0.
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

// isArchiveBranch reports whether branch is an OpenSpec archive branch.
func isArchiveBranch(branch string) bool {
	return github.ParseArchiveBranch(branch) > 0
}

// publishedRepair repairs a conflicting factory PR whose worker no longer
// holds a worktree (archive PRs during merge waiting and Ready PRs found by
// idle reconciliation). It checks the PR branch out in a fresh worktree
// without resetting local work, repairs, optionally reviews, and removes the
// worktree again.
type publishedRepair struct {
	ci            *github.CIFailure
	repo          string
	reviewEnabled bool
	logger        *slog.Logger
	attributed    bool
	// issueNumber is set by an explicitly resumed issue PR with a verified claim.
	issueNumber int
	snapshot    func(ctx context.Context, repo, prURL string) (github.PRSnapshot, error)
	report      conflictReporter

	// prepare checks branch out for PR number and returns the worktree, its
	// head and a release function.
	prepare func(ctx context.Context, prNumber int, branch string) (dir, head string, release func(), err error)
	// issue returns the issue implemented by an issue PR.
	issue func(ctx context.Context, number int) (*github.Issue, error)
	// workflowPrompt builds the original workflow prompt for issue.
	workflowPrompt func(issue *github.Issue) (string, error)
	// newRepairer builds the repairer for the checked-out branch.
	newRepairer func(dir, branch, prURL, subject, workflowPrompt string, logger *slog.Logger) *conflictRepairer
	// draft returns a Ready PR to Draft (github.DraftPR).
	draft func(ctx context.Context, repo, prURL string) error
	// newReviewLoop builds the review loop for the repaired PR.
	newReviewLoop func(issue *github.Issue, workflowPrompt, dir, branch, prURL string, logger *slog.Logger) *reviewLoop

	// tele records repairs that no worker or archive run already records;
	// nil disables telemetry.
	tele *Telemetry
}

// errRepairSkipped defers a repair to a later pass when its branch is busy
// or the current PR facts prevent admission.
var errRepairSkipped = errors.New("repair skipped")

// repair handles one confirmed GitHub conflict on snap. Archive PRs are
// repaired without review; issue PRs repeat the configured review.
func (p *publishedRepair) repair(ctx context.Context, snap github.PRSnapshot, state *prRepairState) (action conflictAction, err error) {
	logger := p.logger
	if logger == nil {
		logger = slog.Default()
	}
	logger = logger.With("pr_url", snap.URL, "branch", snap.HeadRefName)
	// A repair inside a recorded run (an archive waiting for its merge)
	// belongs to that run; any other starts its own, covering the whole
	// repair including a repeated review.
	if traceFrom(ctx) == nil {
		tr := p.tele.beginRepair(snap)
		defer func() { tr.finishRepair(ctx.Err() != nil, action, err) }()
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
			return conflictAction{stop: true, outcome: monitorEscalated, escalate: conflictUnsafe}, nil
		}
		iss, err := p.issue(ctx, n)
		if err != nil {
			if errors.Is(err, context.Canceled) {
				return conflictAction{stop: true, outcome: monitorCanceled}, nil
			}
			return conflictAction{}, fmt.Errorf("load issue #%d: %w", n, err)
		}
		issue = iss
		subject = fmt.Sprintf("issue #%d: %s", iss.Number, iss.Title)
		review = p.reviewEnabled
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
			return p.reportWorkspaceChange(ctx, logger, pr)
		}
		return conflictAction{}, fmt.Errorf("prepare branch worktree: %w", err)
	}
	defer release()
	if !strings.EqualFold(head, snap.HeadSHA) {
		logger.Error("PR head changed before repair; not repairing", "expected", snap.HeadSHA, "fetched", head)
		return p.reportWorkspaceChange(ctx, logger, pr)
	}
	if state.expectedHead == "" {
		state.expectedHead = head
	}

	wp := ""
	if issue != nil && p.workflowPrompt != nil {
		if wp, err = p.workflowPrompt(issue); err != nil {
			logger.Warn("could not build the workflow prompt; repairing without it", "err", err)
			wp = ""
		}
	}
	r := p.newRepairer(dir, snap.HeadRefName, snap.URL, subject, wp, logger)
	r.prURL = snap.URL
	r.prRepairState = state
	r.recoveredLabels = pr.recoveredLabels
	newLoop := func() *reviewLoop {
		return p.newReviewLoop(issue, wp, dir, snap.HeadRefName, snap.URL, logger)
	}
	if p.ci != nil {
		action, err = r.recoverCI(ctx, snap, p.ci, review, p.draft, newLoop)
	} else {
		action = resolvePublishedConflict(ctx, logger, r, review, p.draft, newLoop)
	}
	pr.draft = r.draft
	if p.attributed && r.failure == prWriteBlocked {
		return conflictAction{}, errRepairSkipped
	}
	return action, err
}

// reportWorkspaceChange permits a handoff only if the PR is still eligible
// after preparing its worktree. A different head is itself a handoff reason.
func (p *publishedRepair) reportWorkspaceChange(ctx context.Context, logger *slog.Logger, pr publishedPR) (conflictAction, error) {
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
	return conflictAction{stop: true, outcome: monitorEscalated, escalate: conflictUnsafe}, nil
}

// conflictReconciler resumes conflict monitoring during idle reconciliation
// for tracked factory PRs (agent:* label, same-repository head, main base)
// that are Ready while no worker watches them, for example after a human
// promoted a handed-off Draft or after a restart. Draft PRs and explicit
// operational stops and manual holds stay paused. UNKNOWN mergeability is
// re-read a bounded number of times. A head is not attempted again after a
// pushed repair or a terminal decision; stale GitHub conflicts are rechecked.
type conflictReconciler struct {
	onCI     ciHandler
	repo     string
	logger   *slog.Logger
	registry *prRegistry

	listOpen   func(ctx context.Context) ([]github.PullRequest, error)
	snapshot   func(ctx context.Context, repo, prURL string) (github.PRSnapshot, error)
	branchHead func(ctx context.Context, repo, branch string) (string, error)
	repair     func(ctx context.Context, snap github.PRSnapshot, state *prRepairState) (conflictAction, error)
	report     func(ctx context.Context, snap github.PRSnapshot, reason escalationReason, external bool) bool
	// sleep waits d or until ctx is done; defaults to sleepCtx.
	sleep func(ctx context.Context, d time.Duration) error
	// unknownRetry is the first delay between re-reads of a candidate whose
	// mergeability is still UNKNOWN; zero uses reconcileUnknownRetry.
	unknownRetry time.Duration

	// attempted maps a PR key to the head already handled (a pushed repair
	// or a terminal decision). Stale GitHub conflicts are not recorded.
	attempted map[string]string
}

const (
	// reconcileUnknownReads bounds the snapshot reads of one candidate PR
	// whose mergeability GitHub has not computed yet.
	reconcileUnknownReads = 4
	// reconcileUnknownRetry is the first delay between those reads; it
	// doubles after each read.
	reconcileUnknownRetry = 5 * time.Second
)

// settledSnapshot refreshes pr and, while it is a candidate with UNKNOWN
// mergeability, re-reads it a bounded number of times with backoff (GitHub
// computes mergeability lazily after main advances).
func (c *conflictReconciler) settledSnapshot(ctx context.Context, logger *slog.Logger, pr github.PullRequest, state *prRepairState) (github.PRSnapshot, error) {
	sleep := c.sleep
	if sleep == nil {
		sleep = sleepCtx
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
		state.confirmHead(snap.HeadSHA)
		if !eligibleForIdleRepair(pr, snap) ||
			state.externalHead != "" || compareIdleHeads(pr.HeadSHA, snap.HeadSHA, state.expectedHead) != idleHeadMatches {
			return snap, nil
		}
		if state.expectedHead == "" {
			state.expectedHead = snap.HeadSHA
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

// onIdle runs one pass. It reports changed when a repair was pushed and
// failed on failed queries, repairs or escalations.
func (c *conflictReconciler) onIdle(ctx context.Context) IdleResult {
	if ctx.Err() != nil {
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
		if ctx.Err() != nil {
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
			// Transient: retry this head later.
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

// reconcilePR holds the PR while reading its head and making any repair
// decision, so only its current owner can clear a pending head confirmation.
func (c *conflictReconciler) reconcilePR(ctx context.Context, logger *slog.Logger, pr github.PullRequest) (conflictAction, error) {
	state := c.registry.acquire(pr.URL)
	if state == nil {
		return conflictAction{}, nil
	}
	defer c.registry.release(pr.URL)
	snap, err := c.settledSnapshot(ctx, logger, pr, state)
	if err != nil {
		return conflictAction{}, err
	}
	if ctx.Err() != nil {
		return conflictAction{}, ctx.Err()
	}
	// An ineligible snapshot can bypass the post-push retry in readSnapshot.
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
		// Record head changes even while mergeability settles. Report on
		// GitHub only once a conflict is confirmed on the current head.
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
	if !snap.Conflicting() {
		if c.onCI != nil {
			return c.onCI(ctx, snap, state)
		}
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
		// A clean local check can occur before a subsequent real conflict.
		c.attempted[key] = snap.HeadSHA
	}
	if action.stop && action.escalate != "" && c.report != nil && ctx.Err() == nil {
		c.report(ctx, snap, action.escalate, false)
	}
	return action, nil
}

// reconcilerReport adapts escalations of idle reconciliation. An external
// change is reported at the head the reconciler observed. The attribution seen
// with the conflict stays pinned for each write.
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

// newPublishedRepair wires publishedRepair to the worktree manager, gh and
// the configured coder and reviewer.
func newPublishedRepair(cfg *config.Config, owner, repo, repoRoot, logDir string, slots int, wm *git.WorktreeManager, logger *slog.Logger, gate *providerGate) *publishedRepair {
	w := &issueWorker{cfg: cfg, repoRoot: repoRoot, logDir: logDir, slots: slots, wm: wm, logger: logger, gate: gate}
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
		workflowPrompt: func(issue *github.Issue) (string, error) {
			return buildPrompt(cfg, repoRoot, issue)
		},
		newRepairer: func(dir, branch, prURL, subject, workflowPrompt string, logger *slog.Logger) *conflictRepairer {
			r := newHostRepairer(wm, cfg.Repo, dir, branch, subject, workflowPrompt, logger, func(attempt int) runner.Coder {
				return gate.gateCoder(w.newCoder(fmt.Sprintf("conflict-%s-%d", strings.ReplaceAll(branch, "/", "-"), attempt), logger), roleConflict)
			})
			r.newCICoder = w.ciCoder(logger)
			r.prURL = prURL
			// A repair of a published PR revalidates through its snapshot.
			return r.resumeAfterPause(gate, nil)
		},
		draft: github.DraftPR,
		newReviewLoop: func(issue *github.Issue, workflowPrompt, dir, branch, prURL string, logger *slog.Logger) *reviewLoop {
			return w.newReviewLoop(issue, workflowPrompt, dir, branch, prURL, logger)
		},
	}
}
