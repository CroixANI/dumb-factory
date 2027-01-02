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
	"dumb-factory/internal/prompts"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/shutdown"
	"dumb-factory/internal/store"
)

const (
	maxConflictRepairs   = 3
	mergeCheckAttempts   = 3
	mergeCheckRetryDelay = 5 * time.Second
)

const (
	conflictCheckFailed      escalationReason = "mergeability against main could not be verified"
	conflictRepairsExhausted escalationReason = "merge conflicts with main remain after the automated repair limit"
	conflictMergeFailed      escalationReason = "dumb-factory could not prepare or commit the local merge with main"
	conflictRepairFailed     escalationReason = "the coder could not resolve merge conflicts with main"
	conflictAmbiguous        escalationReason = "the conflict resolution needs human judgment"
	conflictUnsafe           escalationReason = "the branch or pull request changed outside dumb-factory, so conflicts with main need a human"
	conflictUnsupported      escalationReason = "the merge conflict with main involves paths or file types that dumb-factory does not repair automatically"
	conflictEditsRejected    escalationReason = "the conflict repair changed files outside the merge or in a way dumb-factory does not accept, so the resolution was not committed"
	conflictCheckoutNotReady escalationReason = "the local checkout changed or contained unexpected files before the conflict repair started"
	conflictStateChanged     escalationReason = "the local merge state changed during the conflict repair, so the resolution was not committed"
	conflictVerifyRejected   escalationReason = "the conflict resolution failed verification, so it was not pushed"
	conflictChecksFailed     escalationReason = "the conflict resolution did not pass the declared repository checks, so it was not pushed"
	conflictLocalDiverged    escalationReason = "the local branch and the pull request branch have diverged, so conflicts with main need a human"
	conflictIssueUnknown     escalationReason = "the issue of the conflicting pull request could not be determined"
	conflictDraftFailed      escalationReason = "returning the conflicting PR to Draft failed"
	conflictPushFailed       escalationReason = "pushing the conflict resolution failed"
	prWriteBlocked           escalationReason = "the published pull request is not eligible for automated writes"
	conflictIneligible       escalationReason = "the work is no longer eligible after a provider quota pause"
	featureArchiveNoRepair   escalationReason = "Feature archives are not repaired automatically"
	repairQuotaExhausted     escalationReason = "a provider usage limit stopped the repair or its review, and this run does not wait for the limit to reset"
	repairReviewUnsaved      escalationReason = "a shutdown stopped the work after the repair was pushed, and dumb-factory resume has no saved state to continue from"
	repairUnconfirmed        escalationReason = "dumb-factory returned the pull request to Draft for a repair and then could not confirm that it may continue"
)

type gateResult int

const (
	gateClean gateResult = iota
	gateRepaired
	gateCanceled
	gateFailed
	gatePaused
	gateHeadUnconfirmed
	gateEnded
	gateBlocked
	gateChecksFailed
)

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
	case gateChecksFailed:
		return "checks failed"
	}
	return fmt.Sprintf("gateResult(%d)", int(g))
}

type conflictMerge interface {
	AbortUntouched() error
	Validate(context.Context) error
	Commit(context.Context) (string, error)
}

type conflictRepairer struct {
	newCICoder  func(int) runner.Coder
	newCIChecks func(attempt int) *issueChecks
	approve     func(ctx context.Context) error
	*prRepairState

	repo            string
	repoDir         string
	workDir         string
	branch          string
	prURL           string
	draft           bool
	recoveredLabels map[string]struct{}
	subject         string
	task            taskPrompts
	maxRepairs      int
	retryDelay      time.Duration
	logger          *slog.Logger

	head               string
	checkedBase        string
	verifiedRepairHead string
	failure            escalationReason
	ended              monitorOutcome
	staleErr           error
	pendingPush        bool
	published          string
	deferPush          bool
	onPush             repairPushHook
	checks             *hostChecks
	checkErr           error
	readback           *readRetries
	readbackHead       string
	returnedToDraft    bool
	handoffRefused     bool

	beginMerge       func(context.Context, string, git.MergeCheck) (conflictMerge, error)
	replaceMerge     func(ctx context.Context, provider string, mc git.MergeCheck, rejected string) (conflictMerge, error)
	refreshMain      func(ctx context.Context) (string, error)
	check            func(ctx context.Context, workDir, base, headRef string) (git.MergeCheck, error)
	verifyCheckout   func(ctx context.Context, workDir, repo, branch string) (git.VerifiedCheckout, error)
	verifyResolution func(ctx context.Context, workDir, oldHead, base, newHead string) error
	push             func(ctx context.Context, repo, workDir, branch, expectedHead string, logger *slog.Logger) (string, error)
	newCoder         func(attempt int) runner.Coder

	provider     string
	coderTurn    func(ctx context.Context) *agentTurn
	waitProvider func(ctx context.Context, provider string) error
	verifyRepair func(ctx context.Context, workDir, repo, branch, head string) error
	snapshot     func(ctx context.Context, repo, prURL string) (github.PRSnapshot, error)
	reportRead   func(ctx context.Context, repo, prURL string) (github.PRSnapshot, error)
	revalidate   func(ctx context.Context) error
	handoff      handoffGuard
	verifyClaim  claimCheck

	authorizeRepair func(ctx context.Context) error
	sleep           func(ctx context.Context, d time.Duration) error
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

func (r *conflictRepairer) ensureClean(ctx context.Context, beforeRepair func(ctx context.Context) escalationReason) (result gateResult) {
	defer func() {
		if result == gateFailed && r.prURL != "" && ctx.Err() == nil {
			if res := r.verifyPublishedHead(ctx, r.expectedHead); res != gateClean {
				result = res
			}
		}
	}()
	logger := r.log()
	if r.checks != nil && r.prURL != "" && !r.pendingPush {
		r.checks.repairs = 0
	}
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
		r.head, r.checkedBase = mc.HeadSHA, mc.BaseSHA
		if !mc.Conflict {
			if r.pendingPush {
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
		if res := r.verifyPublishedHead(ctx, r.remoteHead(mc)); res != gateClean {
			return res
		}
		if err := shutdown.Admit(ctx); err != nil {
			logger.Info("conflict repair not started: stopped by shutdown", "repairs", r.repairs)
			return gateCanceled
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

func (r *conflictRepairer) mainUnchanged(ctx context.Context) error {
	base, err := r.refreshMain(ctx)
	switch {
	case err != nil:
		return fmt.Errorf("%w: refresh origin/main: %w", errPRUnread, err)
	case base != r.checkedBase:
		return fmt.Errorf("%w: main advanced after the conflict check", errPRWriteBlocked)
	}
	return nil
}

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
		if scheduledSleep(ctx, sleep, delay*time.Duration(attempt)) != nil {
			return git.MergeCheck{}, gateCanceled
		}
	}
}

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
	if r.previousHead != "" {
		sleep = scheduledWait(sleep)
	}
	retries := r.readbackRetries()
	_, err := verifyHeadWithRetry(ctx, r.log(), r.previousHead, head, retries, sleep, func(ctx context.Context) (string, error) {
		snap, err := readPRBeforeWrite(ctx, r.log(), pr, r.snapshot, retries, sleep)
		if err != nil {
			return "", fmt.Errorf("%w: %w", errPRWriteBlocked, err)
		}
		return head, pr.admit(snap, head)
	})
	return r.publishedCheckResult(ctx, head, err)
}

type readRetries struct {
	used     int
	deadline time.Time
}

func (b *readRetries) next() (time.Duration, bool) {
	if b.used == len(previousHeadRetryDelays) {
		return 0, false
	}
	if b.used == 0 {
		b.deadline = time.Now().Add(previousHeadRetryLimit)
	}
	left := time.Until(b.deadline)
	if left <= 0 {
		return 0, false
	}
	delay := min(previousHeadRetryDelays[b.used], left)
	b.used++
	return delay, true
}

func (r *conflictRepairer) readbackRetries() *readRetries {
	if r.previousHead == "" {
		return &readRetries{}
	}
	if r.readback == nil || !strings.EqualFold(r.readbackHead, r.expectedHead) {
		r.readback, r.readbackHead = &readRetries{}, r.expectedHead
	}
	return r.readback
}

func readPRBeforeWrite(ctx context.Context, logger *slog.Logger, pr publishedPR,
	read func(context.Context, string, string) (github.PRSnapshot, error), retries *readRetries, sleep func(context.Context, time.Duration) error,
) (github.PRSnapshot, error) {
	for {
		snap, err := readPRSnapshot(ctx, pr, read)
		var mismatch *github.HeadMismatchError
		if err == nil || ctx.Err() != nil || errors.As(err, &mismatch) || errors.Is(err, errPRWriteBlocked) {
			return snap, err
		}
		delay, ok := retries.next()
		if !ok {
			return snap, err
		}
		logger.Warn("failed to read the PR before a write; retrying", "err", err, "delay", delay)
		if err := sleep(ctx, delay); err != nil {
			return snap, err
		}
	}
}

func (r *conflictRepairer) publication() publishedPR {
	return publishedPR{repo: r.repo, url: r.prURL, branch: r.branch, draft: r.draft, recoveredLabels: r.recoveredLabels, previousHead: r.previousHead}
}

func (r *conflictRepairer) handoffSnapshot(read func(context.Context, string, string) (github.PRSnapshot, error)) func(context.Context, string, string) (github.PRSnapshot, error) {
	if r.reportRead != nil {
		read = r.reportRead
	}
	return retryHandoffReads(r.log(), read, r.sleep)
}

func retryHandoffReads(logger *slog.Logger, read func(context.Context, string, string) (github.PRSnapshot, error),
	wait func(context.Context, time.Duration) error,
) func(context.Context, string, string) (github.PRSnapshot, error) {
	if wait == nil {
		wait = sleepCtx
	}
	sleep := func(ctx context.Context, d time.Duration) error {
		if err := scheduledSleep(ctx, wait, d); err != nil && !drained(ctx) {
			return err
		}
		return nil
	}
	return func(ctx context.Context, repo, prURL string) (github.PRSnapshot, error) {
		return readPRBeforeWrite(ctx, logger, publishedPR{repo: repo, url: prURL}, read, &readRetries{}, sleep)
	}
}

func (r *conflictRepairer) publishedCheckResult(ctx context.Context, head string, err error) gateResult {
	if ctx.Err() != nil || shutdown.IsStopped(err) {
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

func (r *conflictRepairer) mergeFailure(ctx context.Context, started bool, err error) gateResult {
	if ctx.Err() != nil {
		return gateCanceled
	}
	r.log().Error("refusing local conflict merge", "err", err)
	switch {
	case errors.Is(err, git.ErrUnsupportedConflict):
		return r.fail(conflictUnsupported)
	case !errors.Is(err, git.ErrUnsafeResolution):
		return r.fail(conflictMergeFailed)
	case !started:
		return r.fail(conflictCheckoutNotReady)
	case errors.Is(err, git.ErrRejectedEdits):
		return r.fail(conflictEditsRejected)
	}
	return r.fail(conflictStateChanged)
}

type repairPushHook func(ctx context.Context, previous, head string) func(ctx context.Context, pushed string, err error)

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
	traceFrom(ctx).recordChangeSize(ctx, r.repoDir, pushed)
	traceFrom(ctx).milestone(store.MilestoneHeadChanged, r.prURL, pushed)
	logger.Info("pushed conflict resolution", "branch", r.branch, "new_head", pushed)
	return gateRepaired
}

func (r *conflictRepairer) remoteHead(mc git.MergeCheck) string {
	if r.pendingPush {
		return r.published
	}
	return mc.HeadSHA
}

func (r *conflictRepairer) publish(ctx context.Context, head string) gateResult {
	if res := r.pushConflict(ctx, r.log(), r.published, head); res != gateRepaired {
		return res
	}
	r.pendingPush, r.deferPush, r.published = false, false, ""
	return gateRepaired
}

func (r *conflictRepairer) abortUntouched(logger *slog.Logger, merge conflictMerge) {
	if err := merge.AbortUntouched(); err != nil {
		logger.Warn("could not safely abort conflict merge", "worktree", r.workDir, "err", err)
	}
}

func (r *conflictRepairer) runCoder(ctx context.Context, logger *slog.Logger, mc git.MergeCheck, prompt string, repairAttempt int,
	begin func(context.Context) (conflictMerge, error),
) (*runner.CoderResult, conflictMerge, gateResult) {
	var merge conflictMerge
	handedOff := false
	defer func() {
		if merge != nil && !handedOff {
			r.abortUntouched(logger, merge)
		}
	}()
	initialRepairs := r.repairs
	r.handoffRefused = false
	attemptPrompt := prompt
	resumed := false
	hint := ""
	var turn *agentTurn
	if r.coderTurn != nil {
		turn = r.coderTurn(ctx)
	}
	refuse := func(cause error) gateResult {
		handedOff, r.handoffRefused, r.repairs = true, true, initialRepairs
		_ = refuseGuarded(r.handoff, logger, r.workDir, cause)
		if ctx.Err() != nil {
			return gateCanceled
		}
		return r.fail(coderHandoffRefused)
	}
	rejectMerge := func(cause error) gateResult {
		if turn == nil || ctx.Err() != nil {
			return r.mergeFailure(ctx, true, cause)
		}
		return refuse(cause)
	}
	verifyLocal := func(ctx context.Context) gateResult {
		if r.verifyRepair == nil {
			return gateClean
		}
		err := r.verifyRepair(ctx, r.workDir, r.repo, r.branch, mc.HeadSHA)
		switch {
		case err == nil:
			return gateClean
		case ctx.Err() != nil:
			return gateCanceled
		case merge != nil && turn != nil:
			return refuse(err)
		}
		logger.Error("retained conflict repair no longer matches the expected local state", "err", err)
		return r.fail(conflictStateChanged)
	}
	for attempt := 1; ; attempt++ {
		if ctx.Err() != nil {
			return nil, nil, gateCanceled
		}
		if err := shutdown.Admit(ctx); err != nil {
			logger.Info("conflict repair not started: stopped by shutdown", "attempt", attempt)
			return nil, nil, gateCanceled
		}
		if turn.refresh() {
			logCoderChange(logger, turn.agent, r.workDir)
		}
		r.provider = turn.provider(r.provider)
		retained := merge != nil
		if retained {
			if err := merge.Validate(ctx); err != nil {
				return nil, nil, rejectMerge(err)
			}
		}
		var prepareErr error
		prepare := func(ctx context.Context) (string, error) {
			preparedPrompt := attemptPrompt
			if merge == nil {
				merge, prepareErr = begin(ctx)
				if prepareErr == nil {
					hint, prepareErr = conflictCheckboxHint(ctx, merge)
				}
			} else if prepareErr = useMergeProvider(merge, turn); prepareErr == nil {
				prepareErr = merge.Validate(ctx)
			}
			if !resumed {
				preparedPrompt += hint
			}
			if prepareErr == nil {
				r.repairs = repairAttempt
			}
			return preparedPrompt, prepareErr
		}
		resp, err := runPreparedConflictCoder(turn.enter(ctx), r.newCoder(repairAttempt), r.workDir, prepare)
		if prepareErr != nil {
			if retained {
				return nil, nil, rejectMerge(prepareErr)
			}
			return nil, nil, r.mergeFailure(ctx, merge != nil, prepareErr)
		}
		if writersMayRun(err) {
			return nil, nil, refuse(errWritersMayRun)
		}
		skipped := errors.Is(err, errProviderPaused)
		refused := shutdown.IsStopped(err) && ctx.Err() == nil
		changed := errors.Is(err, errCoderChanged)
		if (skipped || refused || changed) && !resumed {
			r.repairs = initialRepairs
		}
		if refused {
			logger.Info("conflict repair not started: stopped by shutdown", "attempt", attempt)
			return nil, nil, gateCanceled
		}
		if err == nil {
			handedOff = true
			return resp, merge, gateRepaired
		}
		if errors.Is(err, context.Canceled) {
			return nil, nil, gateCanceled
		}
		if changed {
			logger.Info("coder settings changed before launch; rechecking the conflict repair", "attempt", attempt)
			if res := r.revalidateAfterPause(ctx, logger, mc, verifyLocal); res != gateClean {
				return nil, nil, res
			}
			r.deferPush = true
			continue
		}
		if !isQuotaPause(err) {
			logger.Error("conflict repair coder run failed", "err", err)
			return nil, nil, r.fail(conflictRepairFailed)
		}
		interrupted := !skipped
		if r.waitProvider == nil {
			message := "conflict repair stopped by provider quota; leaving the branch without escalation"
			if r.returnedToDraft {
				message = "conflict repair stopped by provider quota"
			}
			logger.Warn(message, "interrupted", interrupted)
			return nil, nil, gatePaused
		}
		logger.Warn("conflict repair paused by provider quota; keeping worktree, partial merge and repair budget",
			"provider", r.provider, "attempt", attempt, "interrupted", interrupted, "worktree", r.workDir)
		if err := r.waitProvider(turn.enter(ctx), r.provider); err != nil || ctx.Err() != nil {
			return nil, nil, gateCanceled
		}
		if res := r.revalidateAfterPause(ctx, logger, mc, verifyLocal); res != gateClean {
			return nil, nil, res
		}
		resumed = resumed || interrupted
		r.deferPush = true
		attemptPrompt = prompt
		if resumed {
			attemptPrompt += conflictResumeNote(mc)
		}
		logger.Info("resuming conflict repair after quota pause", "provider", r.provider, "attempt", attempt+1)
	}
}

func useMergeProvider(merge conflictMerge, turn *agentTurn) error {
	host, ok := merge.(interface{ UseProvider(string) error })
	if !ok || turn == nil {
		return nil
	}
	return host.UseProvider(turn.provider(""))
}

func (r *conflictRepairer) revalidateAfterPause(ctx context.Context, logger *slog.Logger, mc git.MergeCheck, verifyLocal func(context.Context) gateResult) gateResult {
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
		if scheduledSleep(ctx, sleep, delay) != nil {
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
			head := r.remoteHead(mc)
			snap, err := readPRSnapshot(ctx, pr, r.snapshot)
			if err == nil {
				if res := r.publishedCheckResult(ctx, head, pr.admit(snap, head)); res != gateClean {
					return res
				}
				if r.verifyClaim != nil {
					err = r.verifyClaim(ctx, snap)
				}
			}
			refusal := refusedStep(err)
			switch {
			case ctx.Err() != nil:
				return gateCanceled
			case errors.Is(refusal, errPublishedStale):
				return r.publishedCheckResult(ctx, head, refusal)
			case err != nil:
				if retry(err) == gateCanceled {
					return gateCanceled
				}
				continue
			}
		}
		if res := verifyLocal(ctx); res != gateClean {
			return res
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

func conflictResumeNote(mc git.MergeCheck) string {
	return prompts.ResumeConflict(mc.HeadSHA, mc.BaseSHA)
}

func buildConflictPrompt(workflowPrompt, subject, branch, prURL string, mc git.MergeCheck, attempt, maxAttempts int) string {
	if strings.TrimSpace(workflowPrompt) == "" {
		workflowPrompt = ""
	}
	return prompts.Conflict{Workflow: workflowPrompt, Subject: strings.TrimSpace(subject), Branch: branch, PR: prURL,
		Head: mc.HeadSHA, Base: mc.BaseSHA, Attempt: attempt, MaxAttempts: maxAttempts}.Render()
}

func scheduledSleep(ctx context.Context, sleep func(context.Context, time.Duration) error, d time.Duration) error {
	wait, stop := shutdown.WaitContext(ctx)
	defer stop()
	err := sleep(wait, d)
	if waitErr := shutdown.WaitErr(ctx); waitErr != nil {
		return waitErr
	}
	return err
}

func scheduledWait(sleep func(context.Context, time.Duration) error) func(context.Context, time.Duration) error {
	return func(ctx context.Context, d time.Duration) error { return scheduledSleep(ctx, sleep, d) }
}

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

func newHostRepairer(wm *git.WorktreeManager, repo, workDir, branch, subject string, task taskPrompts, logger *slog.Logger, newCoder func(attempt int) runner.Coder) *conflictRepairer {
	var repoDir string
	if wm != nil {
		repoDir = wm.RepositoryDir()
	}
	return &conflictRepairer{
		prRepairState: &prRepairState{},
		repo:          repo,
		repoDir:       repoDir,
		workDir:       workDir,
		branch:        branch,
		subject:       subject,
		task:          task,
		logger:        logger,
		beginMerge: func(ctx context.Context, provider string, mc git.MergeCheck) (conflictMerge, error) {
			merge, err := wm.BeginConflict(ctx, workDir, repo, branch, provider, mc)
			if err != nil {
				return nil, err
			}
			return merge, nil
		},
		replaceMerge: func(ctx context.Context, provider string, mc git.MergeCheck, rejected string) (conflictMerge, error) {
			merge, err := wm.ReplaceConflict(ctx, workDir, repo, branch, provider, mc, rejected)
			if err != nil {
				return nil, err
			}
			return merge, nil
		},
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

func (r *conflictRepairer) resumeAfterPause(g *providerGate, revalidate func(ctx context.Context) error) *conflictRepairer {
	if g == nil || g.once {
		return r
	}
	r.provider = g.provider
	r.coderTurn = g.headlessCoderTurn
	r.waitProvider = g.waitAvailable
	r.revalidate = revalidate
	r.authorizeRepair = func(ctx context.Context) error { return g.authorizeLaunch(ctx, roleFix) }
	return r
}

type prWrites struct {
	snapshot func(ctx context.Context, repo, prURL string) (github.PRSnapshot, error)
	comment  func(ctx context.Context, repo, prURL, body string) error
	addLabel func(ctx context.Context, repo, prURL, label string, guard func(context.Context) error) error
	sleep    func(ctx context.Context, d time.Duration) error
}

func hostPRWrites() prWrites {
	return prWrites{snapshot: github.FetchPRSnapshot, comment: github.CommentPR, addLabel: github.AddPRLabelIf}
}

func (r *conflictRepairer) reportWrites() prWrites {
	writes := hostPRWrites()
	writes.snapshot, writes.sleep = r.snapshot, r.sleep
	if r.reportRead != nil {
		writes.snapshot = r.reportRead
	}
	return writes
}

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

func (w prWrites) reportConflictWithAdmission(ctx context.Context, logger *slog.Logger, repo, prURL string, reason escalationReason,
	admit func(github.PRSnapshot) bool,
) bool {
	check := w.admission(repo, prURL, func(snap github.PRSnapshot) bool {
		return snap.Conflicting() && admit(snap)
	})
	return w.escalate(ctx, logger, repo, prURL, reason, check)
}

func (reason escalationReason) toleratesMovedHead() bool {
	switch reason {
	case conflictUnsafe, repairUnconfirmed, repairQuotaExhausted, repairReviewUnsaved:
		return true
	}
	return false
}

type conflictReporter func(ctx context.Context, pr publishedPR, head string, reason escalationReason) bool

func newConflictReporter(logger *slog.Logger, w prWrites) conflictReporter {
	read := retryHandoffReads(logger, w.snapshot, w.sleep)
	return func(ctx context.Context, pr publishedPR, head string, reason escalationReason) bool {
		if !git.IsFullCommitSHA(head) || reason == prWriteBlocked {
			return false
		}
		check := pr.escalationCheck(read, head, reason.toleratesMovedHead())
		return w.escalate(ctx, logger, pr.repo, pr.url, reason, check)
	}
}

func escalateConflict(ctx context.Context, logger *slog.Logger, repo, prURL string, reason escalationReason,
	comment func(ctx context.Context, repo, prURL, body string) error,
	addLabel func(ctx context.Context, repo, prURL, label string) error,
) bool {
	if ctx.Err() != nil || reason == prWriteBlocked {
		return false
	}
	note := conflictNote(reason)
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
