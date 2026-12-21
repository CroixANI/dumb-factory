package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
)

// A manual risk hold and an operational stop both prevent automatic repair.
// Only the latter is written by the factory. Change Risk is not scored yet.
const (
	needsHumanReviewLabel  = "needs-human-review"
	automationStoppedLabel = "automation-stopped"
)

func automationHeld(pr interface{ HasLabel(string) bool }) bool {
	return pr.HasLabel(needsHumanReviewLabel) || pr.HasLabel(automationStoppedLabel)
}

// reviewOutcome is the terminal state of a Draft PR review/fix loop.
type reviewOutcome int

const (
	// reviewApproved means the reviewer approved and the PR was marked ready.
	reviewApproved reviewOutcome = iota
	// reviewEscalated means the PR was left as a Draft for human review.
	reviewEscalated
	// reviewCanceled means ctx was canceled before the loop finished.
	reviewCanceled
	// reviewMerged means the loop observed a merge and stopped writing.
	reviewMerged
	// reviewClosed means the loop observed closure and stopped writing.
	reviewClosed
	// reviewPaused means a provider quota stopped the loop in a mode that
	// does not wait for recovery (--once or no pause gate). The PR stays a
	// Draft and is neither escalated nor labeled.
	reviewPaused
)

// String returns a human-readable name for the outcome.
func (o reviewOutcome) String() string {
	switch o {
	case reviewApproved:
		return "approved"
	case reviewEscalated:
		return "escalated"
	case reviewCanceled:
		return "canceled"
	case reviewMerged:
		return "merged"
	case reviewClosed:
		return "closed"
	case reviewPaused:
		return "paused"
	}
	return fmt.Sprintf("reviewOutcome(%d)", int(o))
}

// reviewLoop holds everything needed to run the bounded Draft PR review/fix
// loop for one issue. GitHub and subprocess interactions are injected as
// functions so every branch can be unit-tested deterministically.
type reviewLoop struct {
	// repo is the GitHub repository in "owner/repo" format.
	repo string
	// repoRoot is the primary repository root used to resolve the review skill.
	repoRoot string
	// reviewerCfg is the enabled reviewer configuration.
	reviewerCfg *config.ReviewerConfig
	// issue is the issue being implemented.
	issue *github.Issue
	// prURL is the Draft pull request under review.
	prURL string
	// branch is the feature branch checked out in workDir.
	branch string
	// workDir is the issue worktree shared by reviewer and coder.
	workDir string
	// workflowPrompt is the original workflow_skill + issue prompt.
	workflowPrompt string
	// logger receives structured logs. Uses slog.Default() when nil.
	logger *slog.Logger

	reviewACP   acpReviewer
	newReviewer func(round int) runner.Reviewer
	// newCoder returns the coder used for the fix after the given round.
	newCoder func(round int) runner.Coder
	// comment posts a PR comment (github.CommentPR).
	comment func(ctx context.Context, repo, prURL, body string) error
	// ready promotes a Draft PR (github.ReadyPR).
	ready func(ctx context.Context, repo, prURL string) error
	// addLabel labels a PR after guard passes (github.AddPRLabelIf).
	addLabel func(ctx context.Context, repo, prURL, label string, guard func(context.Context) error) error
	// push verifies the fix checkout and returns the SHA it pushed.
	push func(ctx context.Context, repo, workDir, branch, expectedHead string, logger *slog.Logger) (string, error)
	// checkoutHead returns the clean local HEAD of the expected branch.
	checkoutHead func(ctx context.Context, repo, workDir, branch string) (string, error)

	// conflicts, when non-nil, verifies that the published head merges
	// cleanly with refreshed main before each review handoff and before
	// Ready, and routes confirmed conflicts to the coder. Its prURL must be
	// the PR under review so repairs are pushed.
	conflicts *conflictRepairer

	// coderProvider is the canonical provider of the fix coder, used to wait
	// for its quota pause.
	coderProvider string
	// waitProvider, when non-nil, enables resuming after a provider quota
	// pause (continuous mode): it blocks until a call to provider could be
	// admitted again or ctx is done (providerGate.waitAvailable). When nil, a
	// quota failure stops the loop with reviewPaused instead.
	waitProvider func(ctx context.Context, provider string) error
	// snapshot reads the published PR just before writes and after pauses
	// (github.FetchPRSnapshot).
	snapshot func(ctx context.Context, repo, prURL string) (github.PRSnapshot, error)
	// retryDelay spaces revalidation reads that failed; zero uses one second.
	retryDelay time.Duration
	// sleep waits d or until ctx is done before a retried PR read; defaults to sleepCtx.
	sleep func(ctx context.Context, d time.Duration) error

	// checkpoint, when non-nil, records the review in interim records of the
	// owned repository; see reviewCheckpoint. Only the ordinary issue review
	// sets it.
	checkpoint *reviewCheckpoint

	// escalation is the reason of the last escalation, set by escalate.
	escalation escalationReason
	// writeFailed records a failed best-effort GitHub write (review comment,
	// escalation note or label), which makes an escalation an operational
	// failure rather than a normal handoff.
	writeFailed bool
}

// run executes up to EffectiveMaxRounds review rounds. It returns
// reviewApproved once the reviewer approves and the PR is marked ready,
// reviewEscalated when the PR is left as a Draft labeled automation-stopped,
// or reviewCanceled when ctx is canceled. A confirmed Ready or an observed
// merge or closure retires the interim review record.
func (l *reviewLoop) run(ctx context.Context) reviewOutcome {
	outcome := l.rounds(ctx)
	l.checkpoint.finish(outcome)
	return outcome
}

// rounds is the body of run.
func (l *reviewLoop) rounds(ctx context.Context) reviewOutcome {
	logger := l.logger
	if logger == nil {
		logger = slog.Default()
	}
	var previousSHA string
	maxRounds := l.reviewerCfg.EffectiveMaxRounds()
	provider := l.reviewerCfg.ResolvedReviewer().Provider
	model := strings.TrimSpace(l.reviewerCfg.Model)

	for round := 1; round <= maxRounds; {
		rlog := logger.With("review_round", round, "max_rounds", maxRounds, "pr_url", l.prURL)
		if ctx.Err() != nil {
			return reviewCanceled
		}
		// Every invocation of this logical round, including a resumed one
		// after a quota pause, is recorded under the same round.
		ctx := withRound(ctx, round)

		// Hand off for review only a head that merges cleanly with
		// refreshed main; a confirmed conflict goes back to the coder.
		if _, outcome, ok := l.gateConflicts(ctx, rlog, round, maxRounds); !ok {
			return outcome
		}

		// Bind the round to the published commit: the clean local HEAD must
		// be the head of the verified open Draft. After a fix this requires
		// the newly pushed SHA.
		headSHA, err := l.roundHead(ctx, rlog, previousSHA, previousHeadRetryDelays[:]...)
		if ctx.Err() != nil {
			return reviewCanceled
		}
		if err != nil {
			return l.rejectWrite(ctx, rlog, round, maxRounds, headUnverified, err)
		}
		if l.conflicts != nil && l.conflicts.expectedHead != "" && !strings.EqualFold(headSHA, l.conflicts.expectedHead) {
			rlog.Error("published head differs from the factory head", "expected", l.conflicts.expectedHead, "current_sha", headSHA)
			return l.escalate(ctx, rlog, round, maxRounds, headChanged)
		}
		previousSHA = headSHA
		rlog = rlog.With("head_sha", headSHA)

		assignment := reviewAssignment{repoRoot: l.repoRoot, skill: l.reviewerCfg.EffectiveSkill(), workDir: l.workDir,
			issue: l.issue, prURL: l.prURL, branch: l.branch, head: headSHA, round: round, maxRounds: maxRounds}
		prepared, err := assignment.prepare(ctx, provider, l.reviewerCfg.EffectiveTransport())
		if ctx.Err() != nil {
			return reviewCanceled
		}
		if err != nil {
			rlog.Error("failed to build review prompt", "err", err)
			return l.escalate(ctx, rlog, round, maxRounds, promptFailed)
		}

		// The round start is verified: the local and published heads agree.
		// A call repeated after a quota pause continues this same round.
		l.checkpoint.roundStarted(round, maxRounds, headSHA)
		rlog.Info("starting PR review", "reviewer_provider", provider, "reviewer_model", model)
		res, outcome, ok := l.review(ctx, rlog, round, maxRounds, provider, prepared, assignment)
		if !ok {
			return outcome
		}
		rlog.Info("review finished",
			"verdict", res.Verdict,
			"comments", len(res.Comments),
			"cost_usd", res.CostUSD,
			"duration_ms", res.DurationMS,
			"log_file", res.LogFile,
		)

		// The verdict only applies to headSHA. Local edits, a switched
		// branch or an external push during review invalidate it.
		if outcome, ok := l.checkHead(ctx, rlog, round, maxRounds, headSHA, res.BaseSHA); !ok {
			return outcome
		}

		// The verdict is stored only after the head checks, before it is
		// published, so a stale verdict never reaches a record.
		l.checkpoint.verdictReached(round, maxRounds, headSHA, provider, model, res)

		body := formatReviewComment(round, maxRounds, provider, model, headSHA, res.Verdict, res.Summary, res.Comments)
		if err := l.postComment(ctx, ReviewMarkerReview, round, body); err != nil {
			if ctx.Err() != nil {
				return reviewCanceled
			}
			rlog.Warn("failed to post review comment", "err", err)
			l.writeFailed = true
		}

		if res.Verdict == runner.VerdictApprove {
			// Main may have advanced during review. A repaired conflict
			// pushes a new head, which invalidates this approval.
			repaired, outcome, ok := l.gateConflicts(ctx, rlog, round, maxRounds)
			if !ok {
				return outcome
			}
			if repaired {
				rlog.Info("conflict with main repaired after approval; repeating review on the new head")
				continue
			}
			// Query GitHub again immediately before Ready so only an
			// approval of the current published head promotes the Draft.
			if outcome, ok := l.checkHead(ctx, rlog, round, maxRounds, headSHA, res.BaseSHA); !ok {
				return outcome
			}
			if ctx.Err() != nil {
				return reviewCanceled
			}
			// The approval of this verified head and the intent of the one
			// Ready write are stored first; only a proven success confirms it.
			l.checkpoint.approvalIntent(round, headSHA)
			if err := l.ready(ctx, l.repo, l.prURL); err != nil {
				if ctx.Err() != nil {
					l.checkpoint.readyUnproven(ctx)
					return reviewCanceled
				}
				// The response may have been lost after GitHub applied the
				// write, so one fresh read decides. Ready is never repeated.
				if outcome, ok := l.reconcileReady(ctx, rlog, round, maxRounds, headSHA, res.BaseSHA, err); !ok {
					return outcome
				}
			}
			l.checkpoint.readyConfirmed()
			if l.conflicts != nil {
				l.conflicts.draft = false
			}
			rlog.Info("review approved; PR marked ready for review")
			return reviewApproved
		}

		if round == maxRounds {
			return l.escalate(ctx, rlog, round, maxRounds, roundsExhausted)
		}

		if outcome, ok := l.fix(ctx, rlog, round, maxRounds, res, headSHA); !ok {
			return outcome
		}
		round++
	}
	// Unreachable: the final round always returns.
	return reviewEscalated
}

// gateConflicts runs the conflict gate when one is configured. It reports
// repaired=true when a conflict was resolved and pushed (a new head), and
// ok=false with the terminal outcome when the gate failed or was canceled.
func (l *reviewLoop) gateConflicts(ctx context.Context, logger *slog.Logger, round, maxRounds int) (bool, reviewOutcome, bool) {
	if l.conflicts == nil {
		return false, 0, true
	}
	// The repairer is shared with merge monitoring and conflict resume, which
	// record nothing: the checkpoint sees its pushes only inside this gate.
	l.conflicts.onPush = l.checkpoint.repairHook(round, maxRounds)
	defer func() { l.conflicts.onPush = nil }()
	switch l.conflicts.ensureClean(ctx, nil) {
	case gateClean:
		return false, 0, true
	case gateRepaired:
		return true, 0, true
	case gateCanceled:
		return false, reviewCanceled, false
	case gatePaused:
		// A provider quota stopped the repair without waiting (--once):
		// nothing is reported and the open Draft is left as it is.
		return false, reviewPaused, false
	case gateHeadUnconfirmed:
		l.escalation = headUnverified
		return false, reviewEscalated, false
	case gateBlocked:
		l.escalation = prWriteBlocked
		return false, reviewEscalated, false
	case gateEnded:
		if l.conflicts.ended == monitorMerged {
			return false, reviewMerged, false
		}
		return false, reviewClosed, false
	}
	return false, l.escalate(ctx, logger, round, maxRounds, l.conflicts.failure), false
}

// checkHead re-verifies that the clean local HEAD and the open Draft head are
// still reviewedSHA. It reports ok=true when they are; otherwise it escalates
// (or reports cancellation) and returns the terminal outcome.
func (l *reviewLoop) checkHead(ctx context.Context, logger *slog.Logger, round, maxRounds int, reviewedSHA, base string) (reviewOutcome, bool) {
	sha, err := l.verifyReviewHead(ctx, reviewedSHA, base)
	if ctx.Err() != nil {
		return reviewCanceled, false
	}
	if err != nil {
		return l.rejectWrite(ctx, logger, round, maxRounds, headChanged, err), false
	}
	if !strings.EqualFold(sha, reviewedSHA) {
		logger.Error("published head changed during review", "reviewed_sha", reviewedSHA, "current_sha", sha)
		return l.escalate(ctx, logger, round, maxRounds, headChanged), false
	}
	return 0, true
}

// reconcileReady resolves a failed Ready write whose outcome is uncertain: the
// error may have followed an applied write. It makes one fresh read and admits
// the PR as a non-Draft with the exact reviewed head, so identity, branch,
// base, holds, labels and head are all rechecked. It reports ok=true only for
// that confirmed postcondition, which continues like a successful Ready. It
// never repeats Ready and does not write anything itself. Otherwise it reports
// ok=false with the terminal outcome: cancellation, a merged or closed PR, or
// the unchanged escalation, whose own guard rejects any PR that is no longer
// the reviewed Draft, so a PR in any unverified state gets no note or label.
func (l *reviewLoop) reconcileReady(ctx context.Context, logger *slog.Logger, round, maxRounds int, reviewedSHA, base string, readyErr error) (reviewOutcome, bool) {
	pr := l.publication()
	pr.draft = false
	pr.reviewedBase = base
	snap, err := readPRSnapshot(ctx, pr, l.snapshot)
	if ctx.Err() != nil {
		return reviewCanceled, false
	}
	if err == nil {
		err = pr.admit(snap, reviewedSHA)
	}
	if err == nil {
		logger.Warn("marking PR ready for review reported an error, but GitHub shows the reviewed head as ready; accepting without retry", "err", readyErr)
		return 0, true
	}
	if outcome, ok := reviewEnded(err); ok {
		return outcome, false
	}
	logger.Error("failed to mark PR ready for review", "err", readyErr, "reconcile_err", err)
	// Unproven: the escalation below must not record a second pending write.
	l.checkpoint.readyUnproven(ctx)
	return l.escalate(ctx, logger, round, maxRounds, readyFailed), false
}

func (l *reviewLoop) publication() publishedPR {
	pr := publishedPR{repo: l.repo, url: l.prURL, branch: l.branch, draft: true}
	if l.conflicts != nil {
		pr.recoveredLabels = l.conflicts.recoveredLabels
	}
	return pr
}

func (l *reviewLoop) verifyPublishedHead(ctx context.Context, head, base string) error {
	pr := l.publication()
	pr.reviewedBase = base
	snap, err := readPRSnapshot(ctx, pr, l.snapshot)
	if err != nil {
		return fmt.Errorf("%w: %w", errPRWriteBlocked, err)
	}
	return pr.admit(snap, head)
}

// verifyFixHead admits the push of the prepared review-fix commit. A failed
// read is retried; the commit stays as it is and the coder is not rerun.
func (l *reviewLoop) verifyFixHead(ctx context.Context, logger *slog.Logger, head, base string) error {
	sleep := l.sleep
	if sleep == nil {
		sleep = sleepCtx
	}
	pr := l.publication()
	pr.reviewedBase = base
	snap, err := readPRBeforeWrite(ctx, logger, pr, l.snapshot, sleep)
	if err != nil {
		return fmt.Errorf("%w: %w", errPRWriteBlocked, err)
	}
	return pr.admit(snap, head)
}

func (l *reviewLoop) verifyReviewHead(ctx context.Context, head, base string) (string, error) {
	local, err := l.checkoutHead(ctx, l.repo, l.workDir, l.branch)
	if err != nil {
		return "", err
	}
	if base != "" {
		localBase, err := acpChecker().ResolveCommit(ctx, l.workDir, reviewBaseRef)
		if err != nil {
			return "", err
		}
		if localBase != base {
			return "", fmt.Errorf("%w: local review base changed", errPRWriteBlocked)
		}
	}
	if head == "" {
		head = local
	}
	return local, l.verifyPublishedHead(ctx, head, base)
}

func (l *reviewLoop) rejectWrite(ctx context.Context, logger *slog.Logger, round, maxRounds int, reason escalationReason, err error) reviewOutcome {
	if ctx.Err() != nil {
		return reviewCanceled
	}
	if outcome, ok := reviewEnded(err); ok {
		return outcome
	}
	logger.Warn("could not admit automated PR write", "err", err)
	if errors.Is(err, errPRWriteBlocked) || errors.Is(err, errPreviousPRHead) {
		l.escalation = reason
		return reviewEscalated
	}
	return l.escalate(ctx, logger, round, maxRounds, reason)
}

func reviewEnded(err error) (reviewOutcome, bool) {
	outcome, ended := endedPR(err)
	if !ended {
		return 0, false
	}
	if outcome == monitorMerged {
		return reviewMerged, true
	}
	return reviewClosed, true
}

// review runs the reviewer on the round's prompt. A provider quota pause
// keeps the round: after recovery and a successful revalidation of the PR at
// headSHA only the interrupted review call is repeated, so no comment is
// posted twice and the round is not consumed. It reports ok=false with the
// terminal outcome otherwise.
func (l *reviewLoop) review(ctx context.Context, logger *slog.Logger, round, maxRounds int, provider string, prepared preparedReview, a reviewAssignment) (*runner.ReviewResult, reviewOutcome, bool) {
	for attempt := 1; ; attempt++ {
		res, err := prepared.run(ctx, a, l.snapshot, l.reviewACP, l.newReviewer)
		if err == nil {
			err = res.ValidateVerdict()
		}
		if err == nil {
			return res, 0, true
		}
		if errors.Is(err, context.Canceled) {
			return nil, reviewCanceled, false
		}
		if !isQuotaPause(err) {
			logger.Error("reviewer failed", "err", err)
			return nil, l.escalate(ctx, logger, round, maxRounds, reviewerFailed), false
		}
		if outcome, ok := l.awaitResume(ctx, logger, round, maxRounds, provider, roleReview, a.head, err); !ok {
			return nil, outcome, false
		}
		logger.Info("resuming interrupted review after provider quota pause", "reviewer_provider", provider, "attempt", attempt+1)
	}
}

// fix runs the coder with the review findings on the current branch and
// pushes the resulting commits. publishedSHA is the reviewed head the fix
// starts from. A provider quota pause keeps the round, the findings and any
// partial edits: after recovery and a successful revalidation only the fix
// call is repeated, with a continuation instruction. It reports ok=true when
// the next round may start; otherwise it returns the terminal outcome.
func (l *reviewLoop) fix(ctx context.Context, logger *slog.Logger, round, maxRounds int, res *runner.ReviewResult, publishedSHA string) (reviewOutcome, bool) {
	fixPrompt := buildReviewFixPrompt(l.workflowPrompt, l.branch, l.prURL, round, maxRounds, res)
	// The fix start is stored once, before the first coder call; a call
	// repeated after a quota pause continues the same fix.
	l.checkpoint.fixStarted(round, publishedSHA)
	logger.Info("running coder to address review findings", "branch", l.branch)
	prompt := fixPrompt
	var resp *runner.CoderResult
	resumed := false
	for attempt := 1; ; attempt++ {
		var err error
		resp, err = l.newCoder(round).Run(ctx, prompt, l.workDir)
		if err == nil {
			break
		}
		if errors.Is(err, context.Canceled) {
			return reviewCanceled, false
		}
		if !isQuotaPause(err) {
			logger.Error("review fix coder run failed", "err", err)
			return l.escalate(ctx, logger, round, maxRounds, fixFailed), false
		}
		if outcome, ok := l.awaitResume(ctx, logger, round, maxRounds, l.coderProvider, roleFix, publishedSHA, err); !ok {
			return outcome, false
		}
		logger.Info("resuming interrupted review fix after provider quota pause", "provider", l.coderProvider, "attempt", attempt+1)
		// A call skipped before it started changed nothing, but once any
		// attempt was interrupted every later one continues its work.
		resumed = resumed || !errors.Is(err, errProviderPaused)
		prompt = fixPrompt
		if resumed {
			prompt += reviewFixResume(publishedSHA)
		}
	}
	logger.Info("review fix coder finished",
		"status", resp.Status,
		"branch", deref(resp.Branch),
		"cost_usd", resp.CostUSD,
		"log_file", resp.LogFile,
		"summary", resp.Summary,
	)
	if resp.Status != "success" {
		return l.escalate(ctx, logger, round, maxRounds, fixIncomplete), false
	}
	if b := strings.TrimSpace(deref(resp.Branch)); b != "" && b != l.branch {
		return l.escalate(ctx, logger, round, maxRounds, wrongFixBranch), false
	}
	// push re-verifies that l.branch is still the clean checked-out branch
	// and that origin is l.repo before writing, even when the coder omitted
	// the branch in its response.
	if ctx.Err() != nil {
		return reviewCanceled, false
	}
	if err := l.verifyFixHead(ctx, logger, publishedSHA, res.BaseSHA); err != nil {
		return l.rejectWrite(ctx, logger, round, maxRounds, headChanged, err), false
	}
	pin, pending := l.pushIntent(ctx)
	if ctx.Err() != nil {
		return reviewCanceled, false
	}
	fixHead, err := l.push(ctx, l.repo, l.workDir, l.branch, pin, logger)
	l.checkpoint.pushed(ctx, pending, fixHead, err)
	if err != nil {
		if ctx.Err() != nil {
			return reviewCanceled, false
		}
		logger.Error("failed to push review fixes", "err", err)
		return l.escalate(ctx, logger, round, maxRounds, pushFailed), false
	}
	if l.conflicts != nil {
		l.conflicts.recordPush(publishedSHA, fixHead)
	}
	logger.Info("pushed review fixes", "branch", l.branch)
	return 0, true
}

// pushIntent saves the intent of the fix push when the checkpoint records the
// fix. It reads the clean local commit of the expected branch once, stores it as
// the commit to push and returns it as the head the push is pinned to. Without
// a recording checkpoint it reads nothing and pins nothing.
func (l *reviewLoop) pushIntent(ctx context.Context) (string, *pendingPush) {
	if !l.checkpoint.recordsFix() {
		return "", nil
	}
	local, err := l.checkoutHead(ctx, l.repo, l.workDir, l.branch)
	return l.checkpoint.pushIntent(ctx, local, err)
}

// Only fixed messages may reach the public escalation comment. Keep command
// output, paths and coder responses in local logs.
type escalationReason string

const (
	promptFailed    escalationReason = "could not build the review prompt"
	reviewerFailed  escalationReason = "the reviewer failed"
	readyFailed     escalationReason = "the reviewer approved, but marking the PR ready failed"
	roundsExhausted escalationReason = "the reviewer still requests changes after the final round"
	fixFailed       escalationReason = "the coder could not address review findings"
	fixIncomplete   escalationReason = "the coder reported an unsuccessful fix"
	wrongFixBranch  escalationReason = "the coder reported an unexpected branch"
	pushFailed      escalationReason = "pushing review fixes failed"
	headUnverified  escalationReason = "the local commit could not be verified as the published Draft head"
	headChanged     escalationReason = "the branch or published head changed during review, so the reviewed commit is no longer current"
	pauseHeadMoved  escalationReason = "the published head changed while automated review was paused for a provider usage limit"
)

// isQuotaPause reports whether err stopped a harness call because of a
// provider quota: a verified quota failure, or a call skipped because the
// provider is paused or exhausted.
func isQuotaPause(err error) bool {
	if _, ok := runner.AsQuotaError(err); ok {
		return true
	}
	return errors.Is(err, errProviderPaused)
}

// awaitResume handles a provider quota pause that interrupted a review or fix
// call. Without waitProvider it stops with reviewPaused and writes nothing
// to GitHub. Otherwise it keeps the round, waits until provider may be called
// again and revalidates the PR at publishedSHA. It reports ok=true when the
// interrupted call may be repeated; otherwise the terminal outcome.
func (l *reviewLoop) awaitResume(ctx context.Context, logger *slog.Logger, round, maxRounds int, provider, role, publishedSHA string, cause error) (reviewOutcome, bool) {
	qe, _ := runner.AsQuotaError(cause)
	attrs := []any{"provider", provider, "role", role, "head_sha", publishedSHA}
	if qe != nil {
		attrs = append(attrs, "reset_known", qe.ResetKnown())
	}
	if l.waitProvider == nil {
		logger.Warn("review stopped by provider quota; leaving Draft PR without escalation", attrs...)
		return reviewPaused, false
	}
	logger.Warn("review paused by provider quota; keeping round, findings and worktree", attrs...)
	if err := l.waitProvider(ctx, provider); err != nil || ctx.Err() != nil {
		return reviewCanceled, false
	}
	return l.revalidatePR(ctx, logger, round, maxRounds, publishedSHA)
}

// revalidatePR checks after a pause that the PR is still open at
// publishedSHA. A merged or closed PR stops the loop without writes; an
// unexpected published head escalates to a human. A failed read is retried
// after retryDelay so a transient error never abandons the round.
func (l *reviewLoop) revalidatePR(ctx context.Context, logger *slog.Logger, round, maxRounds int, publishedSHA string) (reviewOutcome, bool) {
	delay := l.retryDelay
	if delay <= 0 {
		delay = time.Second
	}
	pr := l.publication()
	for {
		snap, err := readPRSnapshot(ctx, pr, l.snapshot)
		switch {
		case ctx.Err() != nil:
			return reviewCanceled, false
		case err != nil:
			logger.Warn("could not revalidate PR after quota pause; retrying", "err", err, "wait", delay.String())
			if sleepCtx(ctx, delay) != nil {
				return reviewCanceled, false
			}
			continue
		}
		if err := pr.admit(snap, publishedSHA); err != nil {
			return l.rejectWrite(ctx, logger, round, maxRounds, pauseHeadMoved, err), false
		}
		return 0, true
	}
}

// reviewFixResume returns the continuation appended to the fix prompt when a
// review fix interrupted by a provider quota resumes in the same worktree.
func reviewFixResume(publishedSHA string) string {
	return "\n\n---\n\n## Resuming after a provider quota pause\n\n" +
		"A previous run of this review fix was interrupted because the coding harness reached its usage limit. " +
		"The worktree was kept as it was, including any fix commits and uncommitted edits.\n\n" +
		"Before editing anything:\n" +
		"- Inspect `git status`, `git branch --show-current` and `git log --oneline " + publishedSHA + "..HEAD`.\n" +
		"- Stay on the current branch and continue from the existing changes. Never reset, stash, clean or discard them.\n" +
		"- Finish addressing the reviewer findings above, rerun every required check and commit, then return the structured JSON response.\n"
}

// postComment posts the visible text of the review or escalation comment of
// round once and returns the error of that one post. A checkpoint with comment
// reads saves the intent first (unless the factory's head has moved past the
// recorded one), marks the comment invisibly and confirms it by
// one bounded read afterwards; without one the text is posted as it is. The
// confirmation never changes the result and a post is never repeated.
func (l *reviewLoop) postComment(ctx context.Context, kind ReviewMarkerKind, round int, visible string) error {
	if l.conflicts != nil {
		l.checkpoint.observeHead(l.conflicts.expectedHead)
	}
	body, pending := l.checkpoint.commentIntent(kind, round, visible)
	if kind == ReviewMarkerReview && pending != nil && ctx.Err() != nil {
		// The run was told to stop after the intent was saved and before the
		// call, so nothing was dispatched and the review ends here: the record
		// may prove the comment absent. Once the call is made this is never
		// possible, whatever it returns.
		l.checkpoint.commentNotSent(pending)
		return ctx.Err()
	}
	err := l.comment(ctx, l.repo, l.prURL, body)
	l.checkpoint.commentPosted(ctx, pending, err)
	return err
}

// escalationNote is the visible text of the escalation comment. The handoff
// proof rebuilds it to match the comment a covered record names.
func escalationNote(round, maxRounds int, reason escalationReason) string {
	return fmt.Sprintf("## Automated review — automation stopped (round %d/%d)\n\n"+
		"Automated review could not approve this pull request: %s.\n\n"+
		"The PR remains a **Draft**. Resolve the cause before resuming automation (`%s`).\n",
		round, maxRounds, reason, automationStoppedLabel)
}

// escalate posts an escalation note, applies the automation-stopped label on
// a best-effort basis, and leaves the PR as a Draft.
func (l *reviewLoop) escalate(ctx context.Context, logger *slog.Logger, round, maxRounds int, reason escalationReason) reviewOutcome {
	l.escalation = reason
	pr := l.publication()
	head := ""
	if l.conflicts != nil {
		head = l.conflicts.expectedHead
	}
	allowExternal := reason == headUnverified || reason == headChanged || reason == pauseHeadMoved || reason == conflictUnsafe
	check := pr.escalationCheck(l.snapshot, head, allowExternal)
	if err := check(ctx); ctx.Err() != nil || err != nil {
		return l.escalationBlocked(ctx, logger, err)
	}
	// The reason is saved before the comment and the label, so neither has to
	// say why the factory stopped.
	l.checkpoint.escalationIntent(round, reason)
	if ctx.Err() == nil {
		if err := l.postComment(ctx, ReviewMarkerEscalation, round, escalationNote(round, maxRounds, reason)); err != nil {
			if l.handedOff() && errors.Is(err, context.Canceled) {
				return reviewCanceled
			}
			logger.Warn("failed to post escalation comment", "err", err)
			l.writeFailed = true
		}
	}
	if ctx.Err() != nil {
		return l.escalationBlocked(ctx, logger, ctx.Err())
	}
	// The check runs again after the label is prepared, right before it is attached.
	// A label the guard admitted is recorded as intended before the attach.
	var blocked error
	var pending *pendingWrite
	guard := func(ctx context.Context) error {
		blocked = check(ctx)
		if blocked == nil {
			pending = l.checkpoint.labelIntent(round, automationStoppedLabel)
		}
		return blocked
	}
	err := l.addLabel(ctx, l.repo, l.prURL, automationStoppedLabel, guard)
	l.checkpoint.labelAttached(ctx, pending, err)
	if err != nil {
		if blocked != nil {
			return l.escalationBlocked(ctx, logger, blocked)
		}
		if l.handedOff() && errors.Is(err, context.Canceled) {
			return reviewCanceled
		}
		logger.Warn("failed to add label", "label", automationStoppedLabel, "err", err)
		l.writeFailed = true
	}
	logger.Warn("automated review stopped; leaving Draft PR open", "reason", reason)
	return reviewEscalated
}

func (l *reviewLoop) escalationBlocked(ctx context.Context, logger *slog.Logger, err error) reviewOutcome {
	if ctx.Err() != nil && l.handedOff() {
		return reviewCanceled
	}
	l.writeFailed = true
	if outcome, ok := reviewEnded(err); ok {
		return outcome
	}
	logger.Warn("PR cannot be verified for review escalation", "err", err)
	return reviewEscalated
}

// handedOff reports whether the loop escalated only because the review round
// limit was reached and every review comment, the escalation note and the
// label were written: a normal human handoff without an operational failure.
func (l *reviewLoop) handedOff() bool {
	return l.escalation == roundsExhausted && !l.writeFailed
}

// buildReviewPrompt reads the review skill from repoRoot and appends issue
// details, the PR URL, the branch, and round metadata.
func buildReviewPrompt(repoRoot, skillRel string, issue *github.Issue, prURL, branch string, round, maxRounds int) (string, error) {
	if issue == nil {
		return "", errors.New("build review prompt: nil issue")
	}
	skillPath := filepath.Join(repoRoot, skillRel)
	skill, err := os.ReadFile(skillPath)
	if err != nil {
		return "", fmt.Errorf("read review skill file %s: %w", skillPath, err)
	}

	var sb strings.Builder
	sb.Write(skill)
	sb.WriteString("\n\n---\n\n")
	fmt.Fprintf(&sb, "## Review round %d/%d\n\n", round, maxRounds)
	fmt.Fprintf(&sb, "**Pull request:** %s\n\n", prURL)
	if branch != "" {
		fmt.Fprintf(&sb, "**Branch:** %s\n\n", branch)
	}
	writeIssueDetails(&sb, issue)
	return sb.String(), nil
}

// buildReviewFixPrompt extends the original workflow prompt with the
// reviewer's findings and instructions to fix them on the current branch.
func buildReviewFixPrompt(workflowPrompt, branch, prURL string, round, maxRounds int, res *runner.ReviewResult) string {
	var sb strings.Builder
	sb.WriteString(workflowPrompt)
	sb.WriteString("\n\n---\n\n")
	fmt.Fprintf(&sb, "## Review fix (after review round %d/%d)\n\n", round, maxRounds)
	fmt.Fprintf(&sb, "Your implementation is already committed on branch `%s` and published as Draft pull request %s. "+
		"An automated reviewer requested changes.\n\n", branch, prURL)
	sb.WriteString("**Instructions (override the branch-creation step of the workflow above):**\n\n")
	fmt.Fprintf(&sb, "- Stay on the current branch `%s`. Do NOT create, switch, or reset branches, and do NOT branch from `origin/main`.\n", branch)
	sb.WriteString("- Address every blocker listed below (and any other `request_changes` finding).\n")
	sb.WriteString("- Re-run all `AGENTS.md` checks (`gofmt -l .`, `golangci-lint run ./...`, `go vet ./...`, `go test -race ./...`, `go build ./...`).\n")
	sb.WriteString("- Commit the fixes locally on the same branch with a clean working tree. Do NOT push or open a PR; the host pushes your commits.\n")
	fmt.Fprintf(&sb, "- Return the structured JSON response with `\"branch\": \"%s\"` and `\"prUrl\": null`.\n\n", branch)

	sb.WriteString("### Reviewer summary\n\n")
	if res != nil && strings.TrimSpace(res.Summary) != "" {
		sb.WriteString(strings.TrimSpace(res.Summary))
	} else {
		sb.WriteString("(no summary)")
	}
	sb.WriteString("\n\n### Reviewer comments\n\n")
	if res == nil || len(res.Comments) == 0 {
		sb.WriteString("(no individual comments)\n")
		return sb.String()
	}
	for _, c := range res.Comments {
		loc := strings.TrimSpace(c.File)
		if loc == "" {
			loc = "general"
		} else if c.Line > 0 {
			loc = fmt.Sprintf("%s:%d", loc, c.Line)
		}
		sev := strings.TrimSpace(c.Severity)
		if sev == "" {
			sev = "info"
		}
		fmt.Fprintf(&sb, "- [%s] `%s`: %s\n", sev, loc, strings.TrimSpace(c.Comment))
	}
	return sb.String()
}

// writeIssueDetails appends the issue number, title, optional Milestone, and
// body in the same layout as buildPrompt.
func writeIssueDetails(sb *strings.Builder, issue *github.Issue) {
	fmt.Fprintf(sb, "## GitHub Issue #%d\n\n", issue.Number)
	fmt.Fprintf(sb, "**Title:** %s\n\n", issue.Title)
	if ms := strings.TrimSpace(issue.MilestoneTitle()); ms != "" {
		fmt.Fprintf(sb, "**Milestone:** %s\n\n", ms)
	}
	fmt.Fprintf(sb, "**Body:**\n\n%s\n", issue.Body)
}

// roundHead tolerates propagation lag at the head replaced by the last push.
func (l *reviewLoop) roundHead(ctx context.Context, logger *slog.Logger, previous string, delays ...time.Duration) (string, error) {
	var expected string
	if l.conflicts != nil {
		previous, expected = l.conflicts.previousHead, l.conflicts.expectedHead
	}
	sha, err := verifyHeadWithRetry(ctx, logger, previous, expected, delays, sleepCtx, func(ctx context.Context) (string, error) {
		return l.verifyReviewHead(ctx, "", "")
	})
	if err == nil && l.conflicts != nil {
		l.conflicts.confirmHead(sha)
	}
	return sha, err
}

// verifyHeadWithRetry retries an identity-verified mismatch only if GitHub
// reports the previous SHA and the verified local commit stays unchanged.
func verifyHeadWithRetry(ctx context.Context, logger *slog.Logger, previous, expected string, delays []time.Duration,
	sleep func(context.Context, time.Duration) error, verify func(context.Context) (string, error),
) (string, error) {
	for attempt := 0; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		sha, err := verify(ctx)
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if err == nil {
			if attempt > 0 && !strings.EqualFold(sha, expected) {
				return "", fmt.Errorf("local head changed during verification: expected %s, got %s", expected, sha)
			}
			return sha, nil
		}
		var mismatch *github.HeadMismatchError
		if previous == "" || !errors.As(err, &mismatch) || !strings.EqualFold(mismatch.Published, previous) {
			return "", err
		}
		if attempt == len(delays) || (expected != "" && !strings.EqualFold(mismatch.Local, expected)) {
			return "", fmt.Errorf("%w: %w", errPreviousPRHead, err)
		}
		expected = mismatch.Local
		delay := delays[attempt]
		logger.Info("PR still reports previous head after push; retrying verification", "previous_sha", previous, "expected_sha", expected, "delay", delay)
		if err := sleep(ctx, delay); err != nil {
			return "", err
		}
	}
}
