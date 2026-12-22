package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"dumb-factory/internal/git"
	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
)

const (
	// maxConflictRepairs bounds logical conflict repairs before publication
	// and across owners of the resulting PR in this process.
	maxConflictRepairs = 3
	// mergeCheckAttempts bounds consecutive failed merge checks (fetch or
	// merge-tree errors) before the gate gives up.
	mergeCheckAttempts = 3
	// mergeCheckRetryDelay is the first delay between failed merge checks; it
	// grows linearly with the attempt.
	mergeCheckRetryDelay = 5 * time.Second
)

// Public escalation reasons for conflict handling. Like the review reasons
// they are fixed strings; command output stays in local logs.
const (
	conflictCheckFailed      escalationReason = "mergeability against main could not be verified"
	conflictRepairsExhausted escalationReason = "merge conflicts with main remain after the automated repair limit"
	conflictRepairFailed     escalationReason = "the coder could not resolve merge conflicts with main"
	conflictAmbiguous        escalationReason = "the conflict resolution needs human judgment"
	conflictUnsafe           escalationReason = "the branch or pull request changed outside dumb-factory, so conflicts with main need a human"
	conflictDraftFailed      escalationReason = "returning the conflicting PR to Draft failed"
	conflictPushFailed       escalationReason = "pushing the conflict resolution failed"
	prWriteBlocked           escalationReason = "the published pull request is not eligible for automated writes"
	// conflictIneligible is never posted: it only labels a repair that stopped
	// before publication because the work was no longer eligible after a
	// provider quota pause.
	conflictIneligible escalationReason = "the work is no longer eligible after a provider quota pause"
)

// gateResult is the outcome of conflictRepairer.ensureClean.
type gateResult int

const (
	// gateClean means the current head merges cleanly with refreshed main
	// and nothing was changed.
	gateClean gateResult = iota
	// gateRepaired means one or more conflicts were resolved by the coder and
	// the resulting head merges cleanly. When prURL is set the new head was
	// pushed, which invalidates any earlier review approval.
	gateRepaired
	// gateCanceled means ctx was canceled.
	gateCanceled
	// gateFailed means the gate could not reach a clean head; failure holds
	// the public reason.
	gateFailed
	// gatePaused means a provider quota stopped the repair in a mode that does
	// not wait for recovery (--once or no pause gate). Nothing was reported
	// and the branch is left as it is.
	gatePaused
	// gateHeadUnconfirmed means GitHub kept reporting the previous head
	// after a push and the gate stopped without reporting an escalation.
	gateHeadUnconfirmed
	// gateEnded means the published PR was merged or closed; ended holds
	// which. Nothing was written after observing the terminal state.
	gateEnded
	// gateBlocked means the current PR facts do not authorize any writes.
	gateBlocked
)

// String returns a human-readable name for the result.
func (g gateResult) String() string {
	switch g {
	case gateClean:
		return "clean"
	case gateRepaired:
		return "repaired"
	case gateCanceled:
		return "canceled"
	case gateFailed:
		return "failed"
	case gatePaused:
		return "paused"
	case gateHeadUnconfirmed:
		return "head unconfirmed"
	case gateEnded:
		return "ended"
	case gateBlocked:
		return "blocked"
	}
	return fmt.Sprintf("gateResult(%d)", int(g))
}

// conflictRepairer verifies that the branch checked out in workDir merges
// cleanly with refreshed origin/main and routes confirmed conflicts back to
// the coder, which integrates main locally on the same branch. The host
// verifies the resolution and pushes it normally (never forced) when the
// branch is already published. The current PR owner lends its repair state
// to each repairer. A repairer is used by only one goroutine.
type conflictRepairer struct {
	newCICoder func(int) runner.Coder
	*prRepairState

	// repo is the configured GitHub repository ("owner/repo").
	repo string
	// workDir is the worktree with branch checked out.
	workDir string
	// branch is the verified feature branch.
	branch string
	// prURL is the published PR; empty before publication (no push then).
	prURL string
	// draft is the expected stage of the published PR.
	draft bool
	// recoveredLabels pins attribution for a recovered PR.
	recoveredLabels map[string]struct{}
	// subject describes the work in the coder prompt.
	subject string
	// workflowPrompt is the original workflow prompt prepended for context.
	workflowPrompt string
	// maxRepairs bounds coder runs; zero uses maxConflictRepairs.
	maxRepairs int
	// retryDelay is the base delay between failed checks; zero uses
	// mergeCheckRetryDelay.
	retryDelay time.Duration
	// logger receives structured logs. Uses slog.Default() when nil.
	logger *slog.Logger

	// head is the local head accepted by the most recent merge check.
	head string
	// verifiedRepairHead is the local resolution that must survive the next
	// merge check. A deferred push still expects the original head on the PR.
	verifiedRepairHead string
	// failure is the public reason of the last gateFailed result.
	failure escalationReason
	// ended is monitorMerged or monitorClosed after a gateEnded result.
	ended monitorOutcome
	// staleErr is the revalidate error behind a conflictIneligible failure, so
	// callers can tell why the work stopped.
	staleErr error
	// pendingPush reports that a resumed repair was resolved locally but not
	// pushed yet: the push waits for a merge check against refreshed main.
	pendingPush bool
	// published is the PR head that pendingPush will fast-forward.
	published string
	// deferPush makes the next repair of a published branch wait for that
	// recheck before pushing. It is set once a repair resumed after a pause.
	deferPush bool
	// onPush, when non-nil, brackets each push of a verified resolution; see
	// repairPushHook. Only a review gate sets it, for the length of that gate.
	onPush repairPushHook

	// refreshMain returns the verified origin/main commit.
	refreshMain func(ctx context.Context) (string, error)
	// check runs the merge check of headRef against the refreshed base.
	check func(ctx context.Context, workDir, base, headRef string) (git.MergeCheck, error)
	// verifyCheckout verifies the clean branch checkout (git.VerifyCheckout).
	verifyCheckout func(ctx context.Context, workDir, repo, branch string) (git.VerifiedCheckout, error)
	// verifyResolution checks the coder's resolution
	// (git.VerifyConflictResolution).
	verifyResolution func(ctx context.Context, workDir, oldHead, base, newHead string) error
	// push publishes the resolution without force (git.PushBranch).
	push func(ctx context.Context, repo, workDir, branch, expectedHead string, logger *slog.Logger) (string, error)
	// newCoder returns the coder for the given repair attempt.
	newCoder func(attempt int) runner.Coder

	// provider is the canonical coder provider waited on after a quota pause.
	provider string
	// waitProvider, when non-nil, enables resuming an interrupted repair after
	// a provider quota pause (continuous mode): it blocks until a call to
	// provider could be admitted again or ctx is done
	// (providerGate.waitAvailable). When nil, a quota failure stops the repair
	// with gatePaused instead.
	waitProvider func(ctx context.Context, provider string) error
	// verifyRepair verifies that the retained worktree still holds the repair:
	// the branch, origin and a tip that contains the head the repair started
	// from, with any merge in progress tolerated (git.VerifyRepairCheckout).
	// Nil skips the check.
	verifyRepair func(ctx context.Context, workDir, repo, branch, head string) error
	// snapshot reads the published PR just before writes and after pauses
	// (github.FetchPRSnapshot).
	snapshot func(ctx context.Context, repo, prURL string) (github.PRSnapshot, error)
	// revalidate rechecks after a pause that an unpublished repair may
	// continue (issue or milestone ownership and eligibility). An error
	// wrapping errImplementationStale stops the repair; other errors are
	// retried. It is only used while prURL is empty; a published repair
	// revalidates through snapshot. Nil skips the check.
	revalidate func(ctx context.Context) error
	// sleep waits d or until ctx is done; defaults to sleepCtx.
	sleep func(ctx context.Context, d time.Duration) error
}

func (r *conflictRepairer) log() *slog.Logger {
	if r.logger == nil {
		return slog.Default()
	}
	return r.logger
}

func (r *conflictRepairer) budget() int {
	if r.maxRepairs > 0 {
		return r.maxRepairs
	}
	return maxConflictRepairs
}

// trackPR binds the publication gate to its PR, carrying over the repairs
// spent before the PR existed. A supplied PR is tracked before its first gate.
func (r *conflictRepairer) trackPR(registry *prRegistry, prURL, head string) bool {
	state := registry.acquire(prURL)
	if state == nil {
		return false
	}
	state.repairs += r.repairs
	if state.expectedHead == "" {
		state.expectedHead = head
	}
	r.prURL, r.prRepairState = prURL, state
	return true
}

func (r *conflictRepairer) fail(reason escalationReason) gateResult {
	r.failure = reason
	return gateFailed
}

// ensureClean checks the current head against refreshed main and repairs
// confirmed conflicts until the head merges cleanly, the repair budget is
// exhausted, a step fails or ctx is canceled. A clean branch that is merely
// behind main needs no repair. beforeRepair, when non-nil, runs once before
// the first repair of this call (for example to return a Ready PR to Draft);
// its error stops the gate with the returned reason.
func (r *conflictRepairer) ensureClean(ctx context.Context, beforeRepair func(ctx context.Context) escalationReason) (result gateResult) {
	defer func() {
		if result == gateFailed && r.prURL != "" && ctx.Err() == nil {
			// A local or provider failure can occur after admission. Check
			// again before callers post a failure comment and stop label.
			if res := r.verifyPublishedHead(ctx, r.expectedHead); res != gateClean {
				result = res
			}
		}
	}()
	logger := r.log()
	for {
		mc, res := r.checkWithRetry(ctx)
		if res != gateClean {
			return res
		}
		if r.verifiedRepairHead != "" && !strings.EqualFold(mc.HeadSHA, r.verifiedRepairHead) {
			logger.Error("checkout changed after verifying the conflict resolution", "verified", r.verifiedRepairHead, "local_head", mc.HeadSHA)
			return r.fail(conflictUnsafe)
		}
		if r.expectedHead != "" && !strings.EqualFold(r.remoteHead(mc), r.expectedHead) {
			logger.Error("checkout no longer matches the factory head", "expected", r.expectedHead, "local_head", mc.HeadSHA)
			return r.fail(conflictUnsafe)
		}
		r.head = mc.HeadSHA
		if !mc.Conflict {
			if r.pendingPush {
				// A resumed repair is published only after this check against
				// refreshed main found its head clean.
				if res := r.publish(ctx, r.verifiedRepairHead); res != gateRepaired {
					return res
				}
			}
			if r.verifiedRepairHead != "" {
				r.verifiedRepairHead = ""
				logger.Info("conflict resolution merges cleanly with origin/main", "head", mc.HeadSHA, "base", mc.BaseSHA)
				return gateRepaired
			}
			logger.Debug("branch merges cleanly with origin/main", "head", mc.HeadSHA, "base", mc.BaseSHA)
			return gateClean
		}
		logger.Warn("confirmed merge conflict with origin/main", "branch", r.branch,
			"head", mc.HeadSHA, "base", mc.BaseSHA, "repairs", r.repairs, "max_repairs", r.budget())
		if r.repairs >= r.budget() {
			logger.Error("conflict repair budget exhausted", "repairs", r.repairs)
			return r.fail(conflictRepairsExhausted)
		}
		// Guard against concurrent edits before any write (including the
		// Draft conversion): only repair the head the factory published.
		if res := r.verifyPublishedHead(ctx, r.remoteHead(mc)); res != gateClean {
			return res
		}
		if beforeRepair != nil && r.verifiedRepairHead == "" {
			reason := beforeRepair(ctx)
			if ctx.Err() != nil {
				return gateCanceled
			}
			if reason != "" {
				return r.fail(reason)
			}
		}
		if res := r.repair(ctx, mc); res != gateRepaired {
			return res
		}
	}
}

// checkWithRetry verifies the local checkout, refreshes origin/main and runs
// the merge check for the exact local head, retrying failures with a
// bounded, growing delay. It returns gateClean with the check on success.
func (r *conflictRepairer) checkWithRetry(ctx context.Context) (git.MergeCheck, gateResult) {
	logger := r.log()
	delay := r.retryDelay
	if delay <= 0 {
		delay = mergeCheckRetryDelay
	}
	sleep := r.sleep
	if sleep == nil {
		sleep = sleepCtx
	}
	for attempt := 1; ; attempt++ {
		mc, err := r.checkOnce(ctx)
		if ctx.Err() != nil {
			return git.MergeCheck{}, gateCanceled
		}
		if err == nil {
			return mc, gateClean
		}
		if attempt >= mergeCheckAttempts {
			logger.Error("merge check failed; giving up", "attempts", attempt, "err", err)
			return git.MergeCheck{}, r.fail(conflictCheckFailed)
		}
		logger.Warn("merge check failed; retrying", "attempt", attempt, "err", err, "wait", (delay * time.Duration(attempt)).String())
		if sleep(ctx, delay*time.Duration(attempt)) != nil {
			return git.MergeCheck{}, gateCanceled
		}
	}
}

// checkOnce performs one verified merge check of the local branch head.
func (r *conflictRepairer) checkOnce(ctx context.Context) (git.MergeCheck, error) {
	co, err := r.verifyCheckout(ctx, r.workDir, r.repo, r.branch)
	if err != nil {
		return git.MergeCheck{}, fmt.Errorf("verify checkout: %w", err)
	}
	base, err := r.refreshMain(ctx)
	if err != nil {
		return git.MergeCheck{}, err
	}
	mc, err := r.check(ctx, r.workDir, base, co.HeadSHA)
	if err != nil {
		return git.MergeCheck{}, err
	}
	if mc.HeadSHA != co.HeadSHA {
		return git.MergeCheck{}, fmt.Errorf("checked head %s is not the local head %s", mc.HeadSHA, co.HeadSHA)
	}
	return mc, nil
}

// verifyPublishedHead checks that the published PR (if any) is still the
// factory PR at head. It returns gateClean when the branch may be changed.
func (r *conflictRepairer) verifyPublishedHead(ctx context.Context, head string) gateResult {
	if ctx.Err() != nil {
		return gateCanceled
	}
	if r.prURL == "" {
		return gateClean
	}
	pr := r.publication()
	sleep := r.sleep
	if sleep == nil {
		sleep = sleepCtx
	}
	_, err := verifyHeadWithRetry(ctx, r.log(), r.previousHead, head, previousHeadRetryDelays[:], sleep, func(ctx context.Context) (string, error) {
		snap, err := readPRBeforeWrite(ctx, r.log(), pr, r.snapshot, sleep)
		if err != nil {
			return "", fmt.Errorf("%w: %w", errPRWriteBlocked, err)
		}
		return head, pr.admit(snap, head)
	})
	return r.publishedCheckResult(ctx, head, err)
}

// readPRBeforeWrite rereads the PR for admission. A failed read is retried a
// bounded number of times so that a transient GitHub error does not strand a
// verified local commit. A successful read is never repeated, so an admission
// denial is final.
func readPRBeforeWrite(ctx context.Context, logger *slog.Logger, pr publishedPR,
	read func(context.Context, string, string) (github.PRSnapshot, error), sleep func(context.Context, time.Duration) error,
) (github.PRSnapshot, error) {
	for attempt := 0; ; attempt++ {
		snap, err := readPRSnapshot(ctx, pr, read)
		if err == nil || ctx.Err() != nil || attempt == len(previousHeadRetryDelays) {
			return snap, err
		}
		delay := previousHeadRetryDelays[attempt]
		logger.Warn("failed to read the PR before a write; retrying", "err", err, "delay", delay)
		if err := sleep(ctx, delay); err != nil {
			return snap, err
		}
	}
}

func (r *conflictRepairer) publication() publishedPR {
	return publishedPR{repo: r.repo, url: r.prURL, branch: r.branch, draft: r.draft, recoveredLabels: r.recoveredLabels}
}

func (r *conflictRepairer) publishedCheckResult(ctx context.Context, head string, err error) gateResult {
	if ctx.Err() != nil {
		return gateCanceled
	}
	if err != nil {
		if outcome, ok := endedPR(err); ok {
			r.ended = outcome
			return gateEnded
		}
		if errors.Is(err, errPreviousPRHead) {
			r.log().Warn("could not confirm the pushed PR head", "expected", head)
			return gateHeadUnconfirmed
		}
		r.log().Error("PR no longer matches the local head; not repairing", "head", head, "err", err)
		if errors.Is(err, errPRWriteBlocked) {
			r.failure = prWriteBlocked
			return gateBlocked
		}
		return r.fail(conflictUnsafe)
	}
	r.confirmHead(head)
	return gateClean
}

// repair runs the coder to integrate mc.BaseSHA into the branch, verifies the
// resolution and pushes it when the branch is published. The caller verifies
// the published head first (verifyPublishedHead).
func (r *conflictRepairer) repair(ctx context.Context, mc git.MergeCheck) gateResult {
	attempt := r.repairs + 1
	logger := r.log().With("repair_attempt", attempt, "max_repairs", r.budget())
	prompt := buildConflictPrompt(r.workflowPrompt, r.subject, r.branch, r.prURL, mc, attempt, r.budget())
	logger.Info("running coder to integrate origin/main", "branch", r.branch, "base", mc.BaseSHA)
	resp, res := r.runCoder(ctx, logger, mc, prompt, attempt)
	if res != gateRepaired {
		return res
	}
	logger.Info("conflict repair coder finished", "status", resp.Status, "branch", deref(resp.Branch),
		"cost_usd", resp.CostUSD, "log_file", resp.LogFile, "summary", resp.Summary)
	if resp.Status != "success" {
		return r.fail(conflictAmbiguous)
	}
	if b := strings.TrimSpace(deref(resp.Branch)); b != "" && b != r.branch {
		logger.Error("conflict repair reported an unexpected branch", "reported", b)
		return r.fail(wrongFixBranch)
	}
	if ctx.Err() != nil {
		return gateCanceled
	}
	co, err := r.verifyCheckout(ctx, r.workDir, r.repo, r.branch)
	if err != nil {
		if ctx.Err() != nil {
			return gateCanceled
		}
		logger.Error("checkout invalid after conflict repair", "err", err)
		return r.fail(conflictUnsafe)
	}
	if err := r.verifyResolution(ctx, r.workDir, mc.HeadSHA, mc.BaseSHA, co.HeadSHA); err != nil {
		if ctx.Err() != nil {
			return gateCanceled
		}
		logger.Error("refusing conflict resolution", "new_head", co.HeadSHA, "err", err)
		if errors.Is(err, git.ErrUnsafeResolution) {
			return r.fail(conflictAmbiguous)
		}
		return r.fail(conflictCheckFailed)
	}
	r.verifiedRepairHead = co.HeadSHA
	if r.prURL == "" {
		logger.Info("conflict resolved locally before publication", "new_head", co.HeadSHA)
		return gateRepaired
	}
	if r.deferPush {
		if !r.pendingPush {
			r.published = mc.HeadSHA
		}
		r.pendingPush = true
		logger.Info("conflict resolved locally after a quota pause; rechecking refreshed main before publishing",
			"new_head", co.HeadSHA, "published_head", r.published)
		return gateRepaired
	}
	return r.pushResolution(ctx, logger, mc.HeadSHA, co.HeadSHA)
}

// repairPushHook observes the push of a conflict resolution. It is called after
// the published head was admitted and right before the push, with the head the
// PR holds and the verified local head the push is pinned to, and returns the
// function that receives the result of that one push, or nil. It must not read
// or write anything but its own records and never changes the push.
type repairPushHook func(ctx context.Context, previous, head string) func(ctx context.Context, pushed string, err error)

// pushResolution pushes the verified local head without force.
func (r *conflictRepairer) pushResolution(ctx context.Context, logger *slog.Logger, previous, head string) gateResult {
	if res := r.verifyPublishedHead(ctx, previous); res != gateClean {
		return res
	}
	var done func(context.Context, string, error)
	if r.onPush != nil {
		done = r.onPush(ctx, previous, head)
	}
	pushed, err := r.push(ctx, r.repo, r.workDir, r.branch, head, logger)
	if done != nil {
		done(ctx, pushed, err)
	}
	if err != nil {
		if ctx.Err() != nil {
			return gateCanceled
		}
		logger.Error("failed to push conflict resolution", "err", err)
		return r.fail(conflictPushFailed)
	}
	r.recordPush(previous, pushed)
	logger.Info("pushed conflict resolution", "branch", r.branch, "new_head", pushed)
	return gateRepaired
}

// remoteHead returns the head the published PR is expected to have while the
// repair of mc runs: the last pushed head, or the published head that a
// resumed repair has not fast-forwarded yet.
func (r *conflictRepairer) remoteHead(mc git.MergeCheck) string {
	if r.pendingPush {
		return r.published
	}
	return mc.HeadSHA
}

// publish pushes a resolution that a resumed repair kept local. It re-verifies
// that the PR is still at the head the repair started from, so an external
// push or a terminal PR is never overwritten, and pushes exactly once.
func (r *conflictRepairer) publish(ctx context.Context, head string) gateResult {
	if res := r.pushResolution(ctx, r.log(), r.published, head); res != gateRepaired {
		return res
	}
	r.pendingPush, r.deferPush, r.published = false, false, ""
	return gateRepaired
}

// runCoder runs the repair coder. A provider quota pause keeps the worktree,
// any merge in progress and the repair attempt: in continuous mode it waits
// for the provider, revalidates the work and repeats only the interrupted
// call with a continuation instruction, so the budget is not spent twice.
// Without waitProvider (--once) it stops with gatePaused and writes nothing.
// It returns gateRepaired with the response when the coder finished.
func (r *conflictRepairer) runCoder(ctx context.Context, logger *slog.Logger, mc git.MergeCheck, prompt string, repairAttempt int) (*runner.CoderResult, gateResult) {
	attemptPrompt := prompt
	resumed := false
	for attempt := 1; ; attempt++ {
		if ctx.Err() != nil {
			return nil, gateCanceled
		}
		resp, err := r.newCoder(repairAttempt).Run(ctx, attemptPrompt, r.workDir)
		skipped := errors.Is(err, errProviderPaused)
		if !skipped {
			// A quota error from an admitted call spends this logical
			// attempt. A later retry keeps the same attempt number.
			r.repairs = repairAttempt
		}
		if err == nil {
			return resp, gateRepaired
		}
		if errors.Is(err, context.Canceled) {
			return nil, gateCanceled
		}
		if !isQuotaPause(err) {
			logger.Error("conflict repair coder run failed", "err", err)
			return nil, r.fail(conflictRepairFailed)
		}
		interrupted := !skipped
		if r.waitProvider == nil {
			logger.Warn("conflict repair stopped by provider quota; leaving the branch without escalation", "interrupted", interrupted)
			return nil, gatePaused
		}
		logger.Warn("conflict repair paused by provider quota; keeping worktree, partial merge and repair budget",
			"provider", r.provider, "attempt", attempt, "interrupted", interrupted, "worktree", r.workDir)
		if err := r.waitProvider(ctx, r.provider); err != nil || ctx.Err() != nil {
			return nil, gateCanceled
		}
		if res := r.revalidateAfterPause(ctx, logger, mc); res != gateClean {
			return nil, res
		}
		// A call skipped before it started changed nothing, but once any
		// attempt was interrupted every later one continues its work.
		resumed = resumed || interrupted
		r.deferPush = true
		attemptPrompt = prompt
		if resumed {
			attemptPrompt += conflictResumeNote(mc)
		}
		logger.Info("resuming conflict repair after quota pause", "provider", r.provider, "attempt", attempt+1)
	}
}

// revalidateAfterPause checks, before an interrupted repair of mc resumes,
// that the retained work is still ours to continue. A published repair needs
// its PR open at the expected head (merged or closed ends it without writes,
// an unexpected head is unsafe); an unpublished one needs its issue or
// milestone to be eligible. Both need the retained branch and origin. A failed
// read is retried after the retry delay so a transient error never discards
// the partial merge. It returns gateClean when the repair may continue.
func (r *conflictRepairer) revalidateAfterPause(ctx context.Context, logger *slog.Logger, mc git.MergeCheck) gateResult {
	delay := r.retryDelay
	if delay <= 0 {
		delay = mergeCheckRetryDelay
	}
	sleep := r.sleep
	if sleep == nil {
		sleep = sleepCtx
	}
	retry := func(err error) gateResult {
		logger.Warn("could not revalidate conflict repair after quota pause; retrying", "err", err, "wait", delay.String())
		if sleep(ctx, delay) != nil {
			return gateCanceled
		}
		return gateClean
	}
	for {
		if ctx.Err() != nil {
			return gateCanceled
		}
		if r.prURL != "" {
			pr := r.publication()
			snap, err := readPRSnapshot(ctx, pr, r.snapshot)
			switch {
			case ctx.Err() != nil:
				return gateCanceled
			case err != nil:
				if retry(err) == gateCanceled {
					return gateCanceled
				}
				continue
			}
			head := r.remoteHead(mc)
			if res := r.publishedCheckResult(ctx, head, pr.admit(snap, head)); res != gateClean {
				return res
			}
		}
		if r.verifyRepair != nil {
			if err := r.verifyRepair(ctx, r.workDir, r.repo, r.branch, mc.HeadSHA); err != nil {
				if ctx.Err() != nil {
					return gateCanceled
				}
				logger.Error("retained conflict repair no longer matches the expected local state", "err", err)
				return r.fail(conflictUnsafe)
			}
		}
		if r.prURL == "" && r.revalidate != nil {
			err := r.revalidate(ctx)
			switch {
			case err == nil:
			case ctx.Err() != nil:
				return gateCanceled
			case errors.Is(err, errImplementationStale):
				logger.Warn("work no longer eligible after provider quota pause; stopping conflict repair", "err", err)
				r.staleErr = err
				return r.fail(conflictIneligible)
			default:
				if retry(err) == gateCanceled {
					return gateCanceled
				}
				continue
			}
		}
		return gateClean
	}
}

// conflictResumeNote returns the continuation appended to the conflict prompt
// when a repair interrupted by a provider quota resumes in the same worktree.
func conflictResumeNote(mc git.MergeCheck) string {
	return "\n\n---\n\n## Resuming after a provider quota pause\n\n" +
		"A previous run of this conflict repair was interrupted because the coding harness reached its usage limit. " +
		"The worktree was kept as it was, including a merge in progress, partial conflict resolutions and uncommitted edits.\n\n" +
		"Before editing anything:\n" +
		"- Inspect `git status`, `git branch --show-current` and `git log --oneline " + mc.HeadSHA + "..HEAD`.\n" +
		"- If the merge of `" + mc.BaseSHA + "` is in progress, finish it; if it is already committed, only rerun the checks. " +
		"Never run `git merge --abort`, reset, stash, clean or discard existing work, and do NOT run `git fetch`.\n" +
		"- Rerun every required check, commit the merge with a clean working tree, then return the structured JSON response.\n"
}

const repairCheckInstruction = "- Re-run every check required by the target repository's `AGENTS.md` and workflow. Fix failures caused by your changes and re-run the checks. If a required check still cannot run or pass, return failed and identify the check.\n"

// buildConflictPrompt asks the coder to merge the checked base commit into the
// current branch, preserving both sides' independent edits.
func buildConflictPrompt(workflowPrompt, subject, branch, prURL string, mc git.MergeCheck, attempt, maxAttempts int) string {
	var sb strings.Builder
	if strings.TrimSpace(workflowPrompt) != "" {
		sb.WriteString(workflowPrompt)
		sb.WriteString("\n\n---\n\n")
	}
	fmt.Fprintf(&sb, "## Merge conflict repair (attempt %d/%d)\n\n", attempt, maxAttempts)
	if s := strings.TrimSpace(subject); s != "" {
		fmt.Fprintf(&sb, "**Work:** %s\n\n", s)
	}
	fmt.Fprintf(&sb, "Branch `%s` (head `%s`) conflicts with `origin/main` at `%s`.", branch, mc.HeadSHA, mc.BaseSHA)
	if prURL != "" {
		fmt.Fprintf(&sb, " It is published as pull request %s.", prURL)
	}
	sb.WriteString("\n\n**Instructions (override the branch-creation step of any workflow above):**\n\n")
	fmt.Fprintf(&sb, "- Stay on branch `%s`. Do NOT create, switch, reset, rebase or amend; do NOT rewrite history.\n", branch)
	fmt.Fprintf(&sb, "- Integrate main locally with a merge commit: `git merge --no-ff --no-edit %s`. Do NOT run `git fetch`.\n", mc.BaseSHA)
	sb.WriteString("- Resolve every conflict so that both sides' independent changes survive. For example, when both sides mark different OpenSpec tasks complete (`- [x]`), keep every completion.\n")
	sb.WriteString("- If a correct resolution needs human judgment, run `git merge --abort` and return `\"status\": \"failed\"` with the reason.\n")
	sb.WriteString(repairCheckInstruction)
	sb.WriteString("- Commit the merge on the same branch and leave a clean working tree. Do NOT push or open a PR; the host verifies and pushes.\n")
	fmt.Fprintf(&sb, "- Return the structured JSON response with `\"branch\": \"%s\"` and `\"prUrl\": null`.\n", branch)
	return sb.String()
}

// sleepCtx waits d or until ctx is done and returns ctx.Err() in that case.
func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// newHostRepairer wires a conflictRepairer to host git, gh and coder runs.
func newHostRepairer(wm *git.WorktreeManager, repo, workDir, branch, subject, workflowPrompt string, logger *slog.Logger, newCoder func(attempt int) runner.Coder) *conflictRepairer {
	return &conflictRepairer{
		prRepairState:  &prRepairState{},
		repo:           repo,
		workDir:        workDir,
		branch:         branch,
		subject:        subject,
		workflowPrompt: workflowPrompt,
		logger:         logger,
		refreshMain: func(ctx context.Context) (string, error) {
			return wm.RefreshMain(ctx, workDir, logger)
		},
		check:            git.NewChecker(nil).CheckMergeAgainst,
		verifyCheckout:   git.VerifyCheckout,
		verifyResolution: git.VerifyConflictResolution,
		push:             git.PushBranch,
		newCoder:         newCoder,
		verifyRepair:     git.VerifyRepairCheckout,
		snapshot:         github.FetchPRSnapshot,
	}
}

// resumeAfterPause lets a repair interrupted by a provider quota wait for g in
// continuous mode and continue in its retained worktree. revalidate, when
// non-nil, rechecks an unpublished repair's ownership and eligibility. Under
// --once or without a gate the repair never waits and stops with gatePaused.
func (r *conflictRepairer) resumeAfterPause(g *providerGate, revalidate func(ctx context.Context) error) *conflictRepairer {
	if g == nil || g.once {
		return r
	}
	r.provider = g.provider
	r.waitProvider = g.waitAvailable
	r.revalidate = revalidate
	return r
}

// prWrites are the GitHub operations behind an escalation; tests substitute
// fakes.
type prWrites struct {
	snapshot func(ctx context.Context, repo, prURL string) (github.PRSnapshot, error)
	comment  func(ctx context.Context, repo, prURL, body string) error
	// addLabel runs guard after the label exists and right before it is
	// attached (github.AddPRLabelIf).
	addLabel func(ctx context.Context, repo, prURL, label string, guard func(context.Context) error) error
}

func hostPRWrites() prWrites {
	return prWrites{snapshot: github.FetchPRSnapshot, comment: github.CommentPR, addLabel: github.AddPRLabelIf}
}

// escalate reports reason on prURL only while check admits the PR: before the
// comment and, separately, right before the label is attached. It returns
// whether the comment was attempted, even if a write failed. Retrying an
// uncertain write can duplicate it.
func (w prWrites) escalate(ctx context.Context, logger *slog.Logger, repo, prURL string, reason escalationReason,
	check func(context.Context) error,
) bool {
	if err := check(ctx); err != nil {
		if ctx.Err() == nil {
			logger.Warn("conflict escalation skipped", "pr_url", prURL, "err", err)
		}
		return false
	}
	attempted := false
	comment := func(ctx context.Context, repo, prURL, body string) error {
		attempted = true
		return w.comment(ctx, repo, prURL, body)
	}
	addLabel := func(ctx context.Context, repo, prURL, label string) error {
		return w.addLabel(ctx, repo, prURL, label, check)
	}
	escalateConflict(ctx, logger, repo, prURL, reason, comment, addLabel)
	return attempted
}

// admission rereads the PR on every call and requires admit to accept it.
func (w prWrites) admission(repo, prURL string, admit func(github.PRSnapshot) bool) func(context.Context) error {
	return func(ctx context.Context) error {
		snap, err := w.snapshot(ctx, repo, prURL)
		if err != nil {
			return err
		}
		if !admit(snap) {
			return errors.New("PR is no longer eligible for conflict escalation")
		}
		return ctx.Err()
	}
}

// reportConflictWithAdmission escalates a confirmed conflict that admit still
// accepts on a fresh snapshot before each write.
func (w prWrites) reportConflictWithAdmission(ctx context.Context, logger *slog.Logger, repo, prURL string, reason escalationReason,
	admit func(github.PRSnapshot) bool,
) bool {
	check := w.admission(repo, prURL, func(snap github.PRSnapshot) bool {
		return snap.Conflicting() && admit(snap)
	})
	return w.escalate(ctx, logger, repo, prURL, reason, check)
}

// conflictReporter reports whether an escalation was attempted. A skipped
// report can be reconsidered on a later idle pass.
type conflictReporter func(ctx context.Context, pr publishedPR, head string, reason escalationReason) bool

func newConflictReporter(logger *slog.Logger, w prWrites) conflictReporter {
	return func(ctx context.Context, pr publishedPR, head string, reason escalationReason) bool {
		if !git.IsFullCommitSHA(head) || reason == prWriteBlocked {
			return false
		}
		check := pr.escalationCheck(w.snapshot, head, reason == conflictUnsafe)
		return w.escalate(ctx, logger, pr.repo, pr.url, reason, check)
	}
}

// escalateConflict reports on prURL that automated conflict handling stopped
// and labels it automation-stopped. It reports whether both writes succeeded.
func escalateConflict(ctx context.Context, logger *slog.Logger, repo, prURL string, reason escalationReason,
	comment func(ctx context.Context, repo, prURL, body string) error,
	addLabel func(ctx context.Context, repo, prURL, label string) error,
) bool {
	if ctx.Err() != nil || reason == prWriteBlocked {
		return false
	}
	note := fmt.Sprintf("## Merge conflict — automation stopped\n\n"+
		"dumb-factory stopped automated conflict handling: %s.\n\n"+
		"No further automated writes will be attempted on this branch (`%s`).\n",
		reason, automationStoppedLabel)
	if reason == ciUnsafe || reason == ciBlocked || reason == ciExhausted {
		note = fmt.Sprintf("## CI recovery stopped\n\nManaging session intervention required. %s. Check the Actions run and the factory CI recovery record before resuming.", reason)
	}
	ok := true
	if err := comment(ctx, repo, prURL, note); err != nil {
		logger.Warn("failed to post conflict escalation comment", "err", err)
		ok = false
	}
	if ctx.Err() != nil {
		return false
	}
	if err := addLabel(ctx, repo, prURL, automationStoppedLabel); err != nil {
		logger.Warn("failed to add label", "label", automationStoppedLabel, "err", err)
		ok = false
	}
	logger.Warn("automated conflict handling stopped", "pr_url", prURL, "reason", reason)
	return ok
}
