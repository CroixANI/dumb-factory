package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/git"
	"dumb-factory/internal/github"
	"dumb-factory/internal/prompts"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/runner/acp"
	"dumb-factory/internal/shutdown"
	"dumb-factory/internal/skills"
	"dumb-factory/internal/store"
)

const (
	needsHumanReviewLabel  = "needs-human-review"
	automationStoppedLabel = "automation-stopped"
)

func AutomationHeld(pr interface{ HasLabel(string) bool }) bool {
	return pr.HasLabel(needsHumanReviewLabel) || pr.HasLabel(automationStoppedLabel)
}

type reviewOutcome int

const (
	reviewApproved reviewOutcome = iota
	reviewEscalated
	reviewCanceled
	reviewMerged
	reviewClosed
	reviewPaused
)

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

type reviewLoop struct {
	repo           string
	repoRoot       string
	reviewerCfg    *config.ReviewerConfig
	agents         *config.LiveAgents
	issue          *github.Issue
	prURL          string
	branch         string
	workDir        string
	workflowPrompt string
	history        []prompts.ReviewRound
	logger         *slog.Logger

	reviewACP        acpReviewer
	reviewAppServer  appServerReviewer
	appServerVerdict bool
	newReviewer      headlessReviewer
	newCoder         func(round int) runner.Coder
	comment          func(ctx context.Context, repo, prURL, body string) error
	ready            func(ctx context.Context, repo, prURL string) error
	addLabel         func(ctx context.Context, repo, prURL, label string, guard func(context.Context) error) error
	push             func(ctx context.Context, repo, workDir, branch, expectedHead string, logger *slog.Logger) (string, error)
	checkoutHead     func(ctx context.Context, repo, workDir, branch string) (string, error)

	session     *issueCoderSession
	openSession sessionOpener
	handoff     handoffGuard
	verifyClaim claimCheck
	conflicts   *conflictRepairer
	newChecks   func(session *issueCoderSession, round int) *issueChecks

	coderProvider string
	waitProvider  func(ctx context.Context, provider string) error
	snapshot      func(ctx context.Context, repo, prURL string) (github.PRSnapshot, error)
	retryDelay    time.Duration
	sleep         func(ctx context.Context, d time.Duration) error

	checkpoint *reviewCheckpoint
	records    *store.ReviewRecords

	prepareReview func(context.Context, reviewAssignment, string, string) (preparedReview, error)

	escalation  escalationReason
	writeFailed bool
	repaired    bool
	reviewed    bool
}

func (l *reviewLoop) run(ctx context.Context) reviewOutcome {
	if tr := traceFrom(ctx); tr != nil {
		l.checkpoint.observeRounds(tr.reviewRound)
	}
	outcome := l.rounds(ctx)
	l.checkpoint.finish(outcome)
	return outcome
}

func (l *reviewLoop) rounds(ctx context.Context) reviewOutcome {
	logger := l.logger
	if logger == nil {
		logger = slog.Default()
	}
	var previousSHA string
	maxRounds := l.reviewerCfg.EffectiveMaxRounds()

	for round := 1; round <= maxRounds; {
		rlog := logger.With("review_round", round, "max_rounds", maxRounds, "pr_url", l.prURL)
		if ctx.Err() != nil {
			return reviewCanceled
		}
		ctx := withRound(ctx, round)

		if _, outcome, ok := l.gateConflicts(ctx, rlog, round, maxRounds); !ok {
			return outcome
		}

		headSHA, err := l.roundHead(ctx, rlog, previousSHA)
		if ctx.Err() != nil || shutdown.IsStopped(err) {
			return reviewCanceled
		}
		if err != nil {
			return l.rejectWrite(ctx, rlog, round, maxRounds, headUnverified, err)
		}
		if l.session != nil && l.session.head != headSHA {
			return l.rejectWrite(ctx, rlog, round, maxRounds, headChanged, errors.Join(errPRWriteBlocked, l.session.close()))
		}
		if l.conflicts != nil && l.conflicts.expectedHead != "" && !strings.EqualFold(headSHA, l.conflicts.expectedHead) {
			rlog.Error("published head differs from the factory head", "expected", l.conflicts.expectedHead, "current_sha", headSHA)
			return l.escalate(ctx, rlog, round, maxRounds, headChanged)
		}
		previousSHA = headSHA
		rlog = rlog.With("head_sha", headSHA)

		assignment := reviewAssignment{history: l.history, repoRoot: l.repoRoot, skill: l.reviewerCfg.ReviewSkill(), logger: rlog, workDir: l.workDir,
			issue: l.issue, prURL: l.prURL, branch: l.branch, head: headSHA, round: round, maxRounds: maxRounds}
		turn := newReviewerTurn(l.reviewerCfg, l.agents)
		prepared, err := l.prepareAssignment(ctx, assignment, turn.agent)
		if ctx.Err() != nil {
			return reviewCanceled
		}
		if err != nil {
			rlog.Error("failed to build review prompt", "err", err)
			return l.escalate(ctx, rlog, round, maxRounds, promptFailed)
		}

		l.checkpoint.roundStarted(round, maxRounds, headSHA)
		rlog.Info("starting PR review", "reviewer_provider", turn.agent.Provider, "reviewer_model", strings.TrimSpace(turn.agent.Model))
		res, outcome, ok := l.review(ctx, rlog, round, maxRounds, turn, prepared, assignment)
		if !ok {
			return outcome
		}
		l.reviewed = true
		provider, model := turn.agent.Provider, strings.TrimSpace(turn.agent.Model)
		rlog.Info("review finished",
			"verdict", res.Verdict,
			"comments", len(res.Comments),
			"cost_usd", res.CostUSD,
			"duration_ms", res.DurationMS,
			"log_file", res.LogFile,
		)

		if outcome, ok := l.checkHead(ctx, rlog, round, maxRounds, headSHA, res.PinnedBase()); !ok {
			if l.escalation == publishedUnread {
				l.resumeHint(rlog, "the review result was not saved or posted; run resume --pr to repeat it")
			}
			return outcome
		}

		l.checkpoint.verdictReached(round, maxRounds, headSHA, provider, model, res)

		body := formatReviewComment(round, maxRounds, provider, model, headSHA, res.Verdict, res.Summary, res.Comments)
		if err := l.postComment(ctx, ReviewMarkerReview, round, body); err != nil {
			if ctx.Err() != nil {
				return reviewCanceled
			}
			rlog.Warn("failed to post review comment", "err", err)
			l.writeFailed = true
		}
		if l.checkpoint.holdsComment() {
			rlog.Warn("review comment unconfirmed during shutdown; it stays pending for a readback; run resume --pr to continue")
			return reviewCanceled
		}

		if suggestionOnlyRequest(res) {
			return l.escalate(ctx, rlog, round, maxRounds, suggestionOnlyVerdict)
		}

		if res.Verdict == runner.VerdictApprove {
			repaired, outcome, ok := l.gateConflicts(ctx, rlog, round, maxRounds)
			if !ok {
				if outcome == reviewCanceled && !repaired && drained(ctx) {
					l.resumeHint(rlog, "approval saved during shutdown; the Draft PR stays unpromoted; run resume --pr to continue")
				}
				return outcome
			}
			if repaired {
				rlog.Info("conflict with main repaired after approval; repeating review on the new head")
				continue
			}
			if outcome, ok := l.checkApproval(ctx, rlog, round, maxRounds, headSHA, provider, model, res); !ok {
				return outcome
			}
			if ctx.Err() != nil {
				return reviewCanceled
			}
			l.checkpoint.approvalIntent(round, headSHA)
			traceFrom(ctx).milestone(store.MilestoneApproved, l.prURL, headSHA)
			if err := l.ready(ctx, l.repo, l.prURL); err != nil {
				if ctx.Err() != nil {
					l.checkpoint.readyUnproven(ctx)
					return reviewCanceled
				}
				if outcome, ok := l.reconcileReady(ctx, rlog, round, maxRounds, headSHA, res.PinnedBase(), err); !ok {
					return outcome
				}
			}
			l.checkpoint.readyConfirmed()
			h := historyFor(l.records, rlog, l.prURL, l.branch, l.issue)
			h.save(headSHA, append(l.history, prompts.ReviewRound{Round: round, Head: headSHA, Findings: body, Approved: true}))
			traceFrom(ctx).phaseMilestone(store.MilestoneReady, l.prURL, headSHA, store.ReadyConfirmed)
			if l.conflicts != nil {
				l.conflicts.draft = false
			}
			rlog.Info("review approved; PR marked ready for review")
			return reviewApproved
		}

		if round == maxRounds {
			return l.escalate(ctx, rlog, round, maxRounds, roundsExhausted)
		}
		if shutdown.SchedulingStopped(ctx) {
			l.resumeHint(rlog, "review delivered during shutdown; run resume --pr to start its fix")
			return reviewCanceled
		}

		if outcome, ok := l.fix(ctx, rlog, round, maxRounds, res, headSHA, body); !ok {
			return outcome
		}
		if shutdown.SchedulingStopped(ctx) {
			if !l.repaired && drained(ctx) {
				if l.checkpoint.prepareNextReview() {
					rlog.Info("review fix pushed during shutdown; run resume --pr to start the next review")
				} else {
					rlog.Warn("review fix pushed during shutdown; the next review lacks a verified history and needs manual handling")
				}
			}
			return reviewCanceled
		}
		round++
	}
	return reviewEscalated
}

func (l *reviewLoop) gateConflicts(ctx context.Context, logger *slog.Logger, round, maxRounds int) (bool, reviewOutcome, bool) {
	if l.conflicts == nil {
		return false, 0, true
	}
	l.conflicts.onPush = l.checkpoint.repairHook(round, maxRounds)
	defer func() { l.conflicts.onPush = nil }()
	switch l.conflicts.ensureClean(ctx, nil) {
	case gateClean:
		return false, 0, true
	case gateRepaired:
		if drained(ctx) {
			l.resumeHint(logger, "conflict repair pushed during shutdown; run resume --pr to start the next review")
			return true, reviewCanceled, false
		}
		return true, 0, true
	case gateCanceled:
		return false, reviewCanceled, false
	case gatePaused:
		return false, reviewPaused, false
	case gateHeadUnconfirmed:
		return false, l.stopUnconfirmed(ctx, logger, round, maxRounds, headUnverified), false
	case gateBlocked:
		return false, l.stopUnconfirmed(ctx, logger, round, maxRounds, prWriteBlocked), false
	case gateEnded:
		if l.conflicts.ended == monitorMerged {
			return false, reviewMerged, false
		}
		return false, reviewClosed, false
	case gateChecksFailed:
		action := l.conflicts.withheldChecksAction(logger)
		switch {
		case action.outcome == monitorCanceled:
			return false, reviewCanceled, false
		case action.escalate == "":
			return false, l.stopUnconfirmed(ctx, logger, round, maxRounds, prWriteBlocked), false
		}
		return false, l.escalate(ctx, logger, round, maxRounds, action.escalate), false
	}
	return false, l.escalate(ctx, logger, round, maxRounds, l.conflicts.failure), false
}

func (l *reviewLoop) stopUnconfirmed(ctx context.Context, logger *slog.Logger, round, maxRounds int, reason escalationReason) reviewOutcome {
	if l.repaired {
		return l.escalate(ctx, logger, round, maxRounds, repairUnconfirmed)
	}
	l.escalation = reason
	return reviewEscalated
}

func (l *reviewLoop) resumeHint(logger *slog.Logger, message string) {
	if !l.repaired {
		logger.Info(message)
	}
}

func (l *reviewLoop) checkHead(ctx context.Context, logger *slog.Logger, round, maxRounds int, reviewedSHA, base string) (reviewOutcome, bool) {
	sha, err := l.awaitReviewHead(ctx, logger, reviewedSHA, base, nil)
	return l.headOutcome(ctx, logger, round, maxRounds, reviewedSHA, sha, err)
}

func (l *reviewLoop) checkApproval(ctx context.Context, logger *slog.Logger, round, maxRounds int, reviewedSHA, provider, model string, res *runner.ReviewResult) (reviewOutcome, bool) {
	var unmoved func(context.Context) error
	checkedBase := ""
	if l.conflicts != nil {
		unmoved, checkedBase = l.conflicts.mainUnchanged, l.conflicts.checkedBase
	}
	sha, err := l.awaitReviewHead(ctx, logger, reviewedSHA, res.PinnedBase(), unmoved)
	if ctx.Err() != nil || l.refusalReason(reviewedSHA, sha, err) != publishedUnread {
		return l.headOutcome(ctx, logger, round, maxRounds, reviewedSHA, sha, err)
	}
	l.escalation = publishedUnread
	l.recordStoppedApproval(logger, round, maxRounds, reviewedSHA, provider, model, res)
	advice := "mark it ready for review by hand only after a fresh check on GitHub shows the reviewed head and base, Draft status, no hold label and no merge conflict; otherwise inspect the PR"
	if res.BaseSHA == "" {
		advice = "the reviewed base is unknown, so inspect the PR before you mark it ready for review by hand"
	}
	logger.Warn("the review approved this commit, but the PR could not be read from GitHub and stays a Draft; "+advice,
		"reviewed_base_sha", res.BaseSHA, "checked_base_sha", checkedBase, "err", err)
	return reviewEscalated, false
}

func (l *reviewLoop) recordStoppedApproval(logger *slog.Logger, round, maxRounds int, head, provider, model string, res *runner.ReviewResult) {
	if l.checkpoint != nil || l.issue == nil {
		return
	}
	newReviewCheckpoint(l.records, l.issue.Number, l.prURL, l.branch, logger).verdictReached(round, maxRounds, head, provider, model, res)
}

func (l *reviewLoop) refusalReason(reviewedSHA, sha string, err error) escalationReason {
	var moved *github.HeadMismatchError
	switch {
	case errors.Is(err, errCheckoutUnverified):
		return headUnverified
	case errors.As(err, &moved), !errors.Is(err, errPRWriteBlocked), sha != "" && !strings.EqualFold(sha, reviewedSHA):
		return headChanged
	case errors.Is(err, errPRUnread):
		return publishedUnread
	case l.repaired:
		return repairUnconfirmed
	}
	return prWriteBlocked
}

func (l *reviewLoop) headOutcome(ctx context.Context, logger *slog.Logger, round, maxRounds int, reviewedSHA, sha string, err error) (reviewOutcome, bool) {
	if ctx.Err() != nil {
		return reviewCanceled, false
	}
	if err != nil {
		return l.rejectWrite(ctx, logger, round, maxRounds, l.refusalReason(reviewedSHA, sha, err), err), false
	}
	if !strings.EqualFold(sha, reviewedSHA) {
		logger.Error("published head changed during review", "reviewed_sha", reviewedSHA, "current_sha", sha)
		return l.escalate(ctx, logger, round, maxRounds, headChanged), false
	}
	return 0, true
}

func (l *reviewLoop) awaitReviewHead(ctx context.Context, logger *slog.Logger, reviewedSHA, base string, beforeRetry func(context.Context) error) (string, error) {
	sleep := l.sleep
	if sleep == nil {
		sleep = sleepCtx
	}
	retries := &readRetries{}
	var recheck func(context.Context) error
	retrying := false
	for {
		sha, err := l.verifyReviewRevision(ctx, reviewedSHA, base, recheck)
		if retrying && sha == "" && err != nil && !errors.Is(err, errPRWriteBlocked) {
			return sha, fmt.Errorf("%w: %w", errCheckoutUnverified, err)
		}
		if ctx.Err() != nil || !errors.Is(err, errPRUnread) || !strings.EqualFold(sha, reviewedSHA) {
			return sha, err
		}
		delay, ok := retries.next()
		if !ok {
			return sha, err
		}
		logger.Warn("failed to read the reviewed PR; repeating the checks", "err", err, "delay", delay)
		if sleep(ctx, delay) != nil {
			return sha, err
		}
		recheck, retrying = beforeRetry, true
	}
}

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
	l.checkpoint.readyUnproven(ctx)
	return l.escalate(ctx, logger, round, maxRounds, readyFailed), false
}

func (l *reviewLoop) publication() publishedPR {
	pr := publishedPR{repo: l.repo, url: l.prURL, branch: l.branch, draft: true}
	if l.conflicts != nil {
		pr.recoveredLabels, pr.previousHead = l.conflicts.recoveredLabels, l.conflicts.previousHead
	}
	return pr
}

func (l *reviewLoop) verifyPublishedHead(ctx context.Context, head, base string) error {
	pr := l.publication()
	pr.reviewedBase = base
	snap, err := readPRSnapshot(ctx, pr, l.snapshot)
	switch {
	case err == nil:
		return pr.admit(snap, head)
	case unreadPR(err):
		return fmt.Errorf("%w: %w", errPRUnread, err)
	}
	return fmt.Errorf("%w: %w", errPRWriteBlocked, err)
}

func (l *reviewLoop) verifyFixHead(ctx context.Context, logger *slog.Logger, head, base string) error {
	sleep := l.sleep
	if sleep == nil {
		sleep = sleepCtx
	}
	pr := l.publication()
	pr.reviewedBase = base
	snap, err := readPRBeforeWrite(ctx, logger, pr, l.snapshot, &readRetries{}, sleep)
	if err != nil {
		return fmt.Errorf("%w: %w", errPRWriteBlocked, err)
	}
	return pr.admit(snap, head)
}

func (l *reviewLoop) verifyReviewHead(ctx context.Context, head, base string) (string, error) {
	return l.verifyReviewRevision(ctx, head, base, nil)
}

func (l *reviewLoop) verifyReviewRevision(ctx context.Context, head, base string, recheck func(context.Context) error) (string, error) {
	local, err := l.checkoutHead(ctx, l.repo, l.workDir, l.branch)
	if err != nil {
		return "", err
	}
	if recheck != nil {
		if err := recheck(ctx); err != nil {
			return local, err
		}
	}
	if base != "" {
		if err := l.verifyLocalBase(ctx, base); err != nil {
			return "", err
		}
	}
	if head == "" {
		head = local
	}
	return local, l.verifyPublishedHead(ctx, head, base)
}

func (l *reviewLoop) verifyLocalBase(ctx context.Context, base string) error {
	local, err := acpChecker().ResolveCommit(ctx, l.workDir, reviewBaseRef)
	if err != nil {
		return err
	}
	if local != base {
		return fmt.Errorf("%w: local review base changed", errPRWriteBlocked)
	}
	return nil
}

func (l *reviewLoop) rejectWrite(ctx context.Context, logger *slog.Logger, round, maxRounds int, reason escalationReason, err error) reviewOutcome {
	if ctx.Err() != nil {
		return reviewCanceled
	}
	if outcome, ok := reviewEnded(err); ok {
		return outcome
	}
	logger.Warn("could not admit automated PR write", "err", err)
	if !l.repaired && (errors.Is(err, errPRWriteBlocked) || errors.Is(err, errPreviousPRHead)) {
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

func (l *reviewLoop) review(ctx context.Context, logger *slog.Logger, round, maxRounds int, turn *agentTurn, prepared preparedReview, a reviewAssignment) (*runner.ReviewResult, reviewOutcome, bool) {
	ctx = turn.enter(ctx)
	rejected := false
	for attempt := 1; ; attempt++ {
		if turn.refresh() {
			var outcome reviewOutcome
			var ok bool
			if prepared, outcome, ok = l.prepareSwitched(ctx, logger, turn.agent, a); !ok {
				return nil, outcome, false
			}
		}
		res, err := prepared.run(ctx, a, l.routes())
		if err == nil {
			err = res.ValidateVerdict()
		}
		if err == nil {
			l.appServerVerdict = prepared.appServer != nil
			return res, 0, true
		}
		if errors.Is(err, context.Canceled) {
			return nil, reviewCanceled, false
		}
		if errors.Is(err, errAppServerRevision) {
			logger.Warn("discarding the App Server review verdict: the reviewed revision changed or could not be verified", "err", err)
			return nil, l.rejectWrite(ctx, logger, round, maxRounds, l.refusalReason(a.head, "", err), err), false
		}
		if errors.Is(err, errReviewerChanged) {
			logger.Info("reviewer settings changed before launch; rechecking the pull request", "err", err)
			if outcome, ok := l.revalidatePR(ctx, logger, round, maxRounds, a.head, headChanged); !ok {
				return nil, outcome, false
			}
			continue
		}
		if runner.IsRejectedAnswer(err) {
			if outcome, ok := l.retryRejected(ctx, logger, round, maxRounds, a.head, rejected, err); !ok {
				return nil, outcome, false
			}
			rejected = true
			continue
		}
		if !isQuotaPause(err) {
			logger.Error("reviewer failed", "err", err)
			return nil, l.escalate(ctx, logger, round, maxRounds, reviewerFailed), false
		}
		if outcome, ok := l.awaitResume(ctx, logger, turn.agent.Provider, roleReview, a.head, err); !ok {
			return nil, outcome, false
		}
		if outcome, ok := l.revalidatePR(ctx, logger, round, maxRounds, a.head, pauseHeadMoved); !ok {
			return nil, outcome, false
		}
		logger.Info("resuming interrupted review after provider quota pause", "reviewer_provider", turn.current().agent.Provider, "attempt", attempt+1)
	}
}

func (l *reviewLoop) routes() reviewRoutes {
	return reviewRoutes{snapshot: l.snapshot, acp: l.reviewACP, appServer: l.reviewAppServer, headless: l.newReviewer}
}

func (l *reviewLoop) prepareSwitched(ctx context.Context, logger *slog.Logger, agent config.AgentConfig, a reviewAssignment) (preparedReview, reviewOutcome, bool) {
	logger.Info("reviewer settings changed; starting a fresh attempt in the same round",
		"reviewer_provider", agent.Provider, "reviewer_model", agent.Model)
	local, err := l.checkoutHead(ctx, l.repo, l.workDir, l.branch)
	switch {
	case ctx.Err() != nil:
		return preparedReview{}, reviewCanceled, false
	case err != nil:
		return preparedReview{}, l.rejectWrite(ctx, logger, a.round, a.maxRounds, headUnverified, err), false
	case !strings.EqualFold(local, a.head):
		logger.Error("local head changed before the next review attempt", "reviewed_sha", a.head, "current_sha", local)
		return preparedReview{}, l.escalate(ctx, logger, a.round, a.maxRounds, headChanged), false
	}
	prepared, err := l.prepareAssignment(ctx, a, agent)
	if ctx.Err() != nil {
		return preparedReview{}, reviewCanceled, false
	}
	if err != nil {
		logger.Error("failed to build review prompt", "err", err)
		return preparedReview{}, l.escalate(ctx, logger, a.round, a.maxRounds, promptFailed), false
	}
	return prepared, 0, true
}

func (l *reviewLoop) retryRejected(ctx context.Context, logger *slog.Logger, round, maxRounds int, head string, again bool, err error) (reviewOutcome, bool) {
	switch {
	case ctx.Err() != nil:
		return reviewCanceled, false
	case again:
		logger.Error("reviewer answer rejected again", "err", err)
		return l.escalate(ctx, logger, round, maxRounds, reviewerRejected), false
	case shutdown.SchedulingStopped(ctx):
		logger.Warn("reviewer answer rejected during shutdown", "err", err)
		l.resumeHint(logger, "the review has no accepted answer; run resume --pr to repeat it")
		return reviewCanceled, false
	}
	logger.Warn("reviewer answer rejected; starting one new attempt in the same round", "err", err)
	return l.revalidatePR(ctx, logger, round, maxRounds, head, headChanged)
}

func (l *reviewLoop) fix(ctx context.Context, logger *slog.Logger, round, maxRounds int, res *runner.ReviewResult, publishedSHA, comment string) (reviewOutcome, bool) {
	if l.appServerVerdict {
		if outcome, ok := l.recheckFixDispatch(ctx, logger, round, maxRounds, publishedSHA, res.PinnedBase()); !ok {
			return outcome, false
		}
	}
	fixPrompt := buildReviewFixPrompt(l.workflowPrompt, l.branch, l.prURL, round, maxRounds, res)
	l.checkpoint.fixStarted(round, publishedSHA)
	logger.Info("running coder to address review findings", "branch", l.branch)
	evidence := &reviewFixEvidence{round: round, head: publishedSHA, base: res.PinnedBase(), comment: comment, recorded: l.checkpoint.authorizesFix(round, publishedSHA)}
	resp, outcome, ok := l.runFix(ctx, logger, maxRounds, fixPrompt, evidence)
	if !ok {
		return outcome, false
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
	if ctx.Err() != nil {
		return reviewCanceled, false
	}
	checked, outcome, ok := l.checkFix(ctx, logger, maxRounds, *evidence)
	if !ok {
		return outcome, false
	}
	if err := l.verifyFixHead(ctx, logger, publishedSHA, res.PinnedBase()); err != nil {
		return l.rejectWrite(ctx, logger, round, maxRounds, headChanged, err), false
	}
	pin, pending := l.pushIntent(ctx)
	if l.session != nil && (pending == nil || pin != l.session.head) {
		return l.rejectWrite(ctx, logger, round, maxRounds, headChanged, fmt.Errorf("%w: missing push intent for the verified coder commit", errPRWriteBlocked)), false
	}
	if checked != "" {
		if pin == "" {
			pin = checked
		}
		if pin != checked {
			logger.Error("refusing to push a review fix that differs from the checked head", "checked_sha", checked, "head_sha", pin)
			return l.rejectWrite(ctx, logger, round, maxRounds, headChanged, fmt.Errorf("%w: the review fix head %s is not the checked head %s", errPRWriteBlocked, pin, checked)), false
		}
	}
	if ctx.Err() != nil {
		return reviewCanceled, false
	}
	fixHead, err := l.push(ctx, l.repo, l.workDir, l.branch, pin, logger)
	l.checkpoint.pushed(ctx, pending, fixHead, err)
	if err == nil {
		traceFrom(ctx).recordChangeSize(ctx, l.repoRoot, fixHead)
	}
	if l.session != nil && l.checkpoint.disabled {
		return l.rejectWrite(ctx, logger, round, maxRounds, pushFailed, errors.Join(errPRWriteBlocked, err)), false
	}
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
	traceFrom(ctx).milestone(store.MilestoneHeadChanged, l.prURL, fixHead)
	l.history = append(l.history, prompts.ReviewRound{Round: round, Head: publishedSHA, Fix: fixHead, Findings: comment})
	logger.Info("pushed review fixes", "branch", l.branch)
	return 0, true
}

func (l *reviewLoop) runFix(ctx context.Context, logger *slog.Logger, maxRounds int, fixPrompt string, evidence *reviewFixEvidence) (*runner.CoderResult, reviewOutcome, bool) {
	round, publishedSHA := evidence.round, evidence.head
	var coder runner.Coder
	prompt := fixPrompt
	turn := newCoderTurn(ctx, l.agents).withSessions(l.openSession)
	var resp *runner.CoderResult
	resumed, edited := false, false
	revalidate := func(moved escalationReason) (reviewOutcome, bool) {
		outcome, ok := l.revalidateFix(ctx, logger, maxRounds, *evidence, moved)
		if !ok && turn != nil && ctx.Err() == nil {
			_ = l.handoff.admitHeadless(ctx, logger, l.workDir, l.branch, publishedSHA)
		}
		return outcome, ok
	}
	proceed := func(interrupted bool) (reviewOutcome, bool) {
		outcome, ok := l.refreshFixCoder(ctx, logger, round, maxRounds, turn, coder, publishedSHA, interrupted, edited)
		if !ok {
			return outcome, false
		}
		prompt = fixPrompt
		if !resumed {
			return 0, true
		}
		note, err := reviewFixRetryPrompt(ctx, coder, l.workDir, l.branch, publishedSHA)
		switch {
		case err == nil:
			prompt += note
			return 0, true
		case shutdown.IsStopped(err) || ctx.Err() != nil:
			return reviewCanceled, false
		case turn != nil:
			return l.refuseFixHandoff(ctx, logger, round, maxRounds, publishedSHA, l.handoff.refuseHandoff(logger, l.workDir, err)), false
		}
		logger.Error("review fix retry preparation failed", "err", err)
		return l.escalateAtHead(ctx, logger, round, maxRounds, fixFailed, publishedSHA), false
	}
	for attempt := 1; ; attempt++ {
		err := l.selectFixTransport(ctx, turn, publishedSHA)
		if err != nil {
			return nil, l.rejectWrite(ctx, logger, round, maxRounds, fixFailed, err), false
		}
		evidence.recorded, edited = evidence.recorded || l.session != nil, edited && l.session == nil
		if l.session == nil {
			if coder == nil {
				coder = l.newCoder(round)
				if fix, ok := coder.(reviewFixCoder); ok && turn != nil {
					fix.edits.Expect(l.branch, publishedSHA)
				}
			}
			resp, err = coder.Run(turn.enter(ctx), prompt, l.workDir)
		} else {
			resp, err = l.session.run(turn.enter(ctx), stepFix, l.issue.Number, l.workDir, l.branch, publishedSHA, prompt, func(ctx context.Context) error {
				return l.verifyCoderFix(ctx, round, publishedSHA, evidence.base, evidence.comment)
			})
		}
		if err == nil {
			break
		}
		if writersMayRun(err) {
			return nil, l.refuseFixHandoff(ctx, logger, round, maxRounds, publishedSHA, refuseRunningWriters(l.handoff, logger, l.workDir)), false
		}
		if errors.Is(err, context.Canceled) {
			return nil, reviewCanceled, false
		}
		if turn != nil && errors.Is(err, git.ErrCheckoutMoved) {
			return nil, l.refuseFixHandoff(ctx, logger, round, maxRounds, publishedSHA, l.handoff.refuseHandoff(logger, l.workDir, err)), false
		}
		if errors.Is(err, acp.ErrCoderDisconnected) && ctx.Err() == nil {
			logger.Info("revalidating review fix after retained coder disconnected")
			if turn != nil {
				if outcome, ok := revalidate(headChanged); !ok {
					return nil, outcome, false
				}
			}
			if outcome, ok := proceed(true); !ok {
				return nil, outcome, false
			}
			continue
		}
		if errors.Is(err, errCoderChanged) {
			logger.Info("coder settings changed before launch; rechecking the review fix")
			if outcome, ok := revalidate(headChanged); !ok {
				return nil, outcome, false
			}
			if outcome, ok := proceed(resumed); !ok {
				return nil, outcome, false
			}
			continue
		}
		if !isQuotaPause(err) {
			if l.session != nil {
				return nil, l.rejectWrite(ctx, logger, round, maxRounds, fixFailed, err), false
			}
			logger.Error("review fix coder run failed", "err", err)
			return nil, l.escalate(ctx, logger, round, maxRounds, fixFailed), false
		}
		skipped := errors.Is(err, errProviderPaused)
		if turn != nil && l.session != nil && !skipped {
			if outcome, ok := l.admitFixHandoff(ctx, logger, round, maxRounds, publishedSHA); !ok {
				return nil, outcome, false
			}
		}
		provider := turn.provider(l.coderProvider)
		if outcome, ok := l.awaitResume(turn.enter(ctx), logger, provider, roleFix, publishedSHA, err); !ok {
			return nil, outcome, false
		}
		if outcome, ok := revalidate(pauseHeadMoved); !ok {
			return nil, outcome, false
		}
		resumed, edited = resumed || !skipped, l.session == nil && (edited || !skipped)
		if outcome, ok := proceed(resumed); !ok {
			return nil, outcome, false
		}
		logger.Info("resuming interrupted review fix after provider quota pause", "provider", turn.provider(l.coderProvider), "attempt", attempt+1)
	}
	return resp, 0, true
}

func (l *reviewLoop) selectFixTransport(ctx context.Context, turn *agentTurn, head string) error {
	if turn == nil {
		return nil
	}
	session, err := selectSession(ctx, l.session, turn, l.openSession, l.branch, head)
	l.session = session
	return err
}

func (l *reviewLoop) refreshFixCoder(ctx context.Context, logger *slog.Logger, round, maxRounds int, turn *agentTurn, coder runner.Coder, head string, interrupted, edited bool) (reviewOutcome, bool) {
	if turn == nil {
		return 0, true
	}
	if turn.refresh() {
		logCoderChange(logger, turn.agent, l.workDir)
	}
	retained := l.openSession != nil && turn.usesACP()
	if retained || (interrupted && l.session != nil) {
		return l.admitFixHandoff(ctx, logger, round, maxRounds, head)
	}
	if fix, ok := coder.(reviewFixCoder); ok && edited && fix.begun() {
		return 0, true
	}
	if err := l.handoff.admitHeadless(ctx, logger, l.workDir, l.branch, head); err != nil {
		return l.refuseFixHandoff(ctx, logger, round, maxRounds, head, err), false
	}
	return 0, true
}

func (l *reviewLoop) admitFixHandoff(ctx context.Context, logger *slog.Logger, round, maxRounds int, head string) (reviewOutcome, bool) {
	if err := l.handoff.admitHandoff(ctx, logger, l.workDir, l.branch, head); err != nil {
		return l.refuseFixHandoff(ctx, logger, round, maxRounds, head, err), false
	}
	return 0, true
}

func (l *reviewLoop) refuseFixHandoff(ctx context.Context, logger *slog.Logger, round, maxRounds int, head string, err error) reviewOutcome {
	if ctx.Err() != nil || shutdown.IsStopped(err) {
		return reviewCanceled
	}
	return l.escalateAtHead(ctx, logger, round, maxRounds, coderHandoffRefused, head)
}

func (l *reviewLoop) verifyCoderFix(ctx context.Context, round int, publishedSHA, base, comment string) error {
	if err := l.checkpoint.verifyFixComment(ctx, round, publishedSHA, comment); err != nil {
		return errors.Join(errPRWriteBlocked, err)
	}
	local, err := l.verifyReviewHead(ctx, publishedSHA, base)
	if err != nil {
		return err
	}
	if local != publishedSHA {
		return errors.New("reviewed checkout changed before coder fix")
	}
	return nil
}

func (l *reviewLoop) recheckFixDispatch(ctx context.Context, logger *slog.Logger, round, maxRounds int, head, base string) (reviewOutcome, bool) {
	err := verifyPinnedReviewCheckout(ctx, l.workDir, l.branch, head)
	if err != nil {
		err = fmt.Errorf("%w: %w", errCheckoutUnverified, err)
	}
	local := ""
	if err == nil {
		local, err = l.verifyReviewHead(ctx, head, base)
	}
	if ctx.Err() != nil {
		return reviewCanceled, false
	}
	if err == nil && !strings.EqualFold(local, head) {
		err = fmt.Errorf("%w: the reviewed checkout moved to %s", errPRWriteBlocked, local)
	}
	if err != nil {
		logger.Warn("discarding the App Server review verdict before its fix: the reviewed revision changed or could not be verified", "err", err)
		return l.rejectWrite(ctx, logger, round, maxRounds, l.refusalReason(head, local, err), err), false
	}
	return 0, true
}

func (l *reviewLoop) pushIntent(ctx context.Context) (string, *pendingPush) {
	if l.session != nil {
		return l.checkpoint.pushIntent(ctx, l.session.head, nil)
	}
	if !l.checkpoint.recordsFix() {
		return "", nil
	}
	local, err := l.checkoutHead(ctx, l.repo, l.workDir, l.branch)
	return l.checkpoint.pushIntent(ctx, local, err)
}

type escalationReason string

const (
	suggestionOnlyVerdict escalationReason = "the reviewer requested changes but reported only suggestions"
	promptFailed          escalationReason = "could not build the review prompt"
	reviewerFailed        escalationReason = "the reviewer failed"
	reviewerRejected      escalationReason = "the reviewer answer was rejected twice as contradictory or unreadable"
	readyFailed           escalationReason = "the reviewer approved, but marking the PR ready failed"
	roundsExhausted       escalationReason = "the reviewer still requests changes after the final round"
	fixFailed             escalationReason = "the coder could not address review findings"
	fixIncomplete         escalationReason = "the coder reported an unsuccessful fix"
	wrongFixBranch        escalationReason = "the coder reported an unexpected branch"
	pushFailed            escalationReason = "pushing review fixes failed"
	headUnverified        escalationReason = "the local commit could not be verified as the published Draft head"
	headChanged           escalationReason = "the branch or published head changed during review, so the reviewed commit is no longer current"
	publishedUnread       escalationReason = "the pull request could not be read from GitHub, so the reviewed commit was not verified"
	pauseHeadMoved        escalationReason = "the published head changed while automated review was paused for a provider usage limit"
)

func isQuotaPause(err error) bool {
	if _, ok := runner.AsQuotaError(err); ok {
		return true
	}
	return errors.Is(err, errProviderPaused)
}

func (l *reviewLoop) awaitResume(ctx context.Context, logger *slog.Logger, provider, role, publishedSHA string, cause error) (reviewOutcome, bool) {
	qe, _ := runner.AsQuotaError(cause)
	attrs := []any{"provider", provider, "role", role, "head_sha", publishedSHA}
	if qe != nil {
		attrs = append(attrs, "reset_known", qe.ResetKnown())
	}
	if l.waitProvider == nil {
		message := "review stopped by provider quota; leaving Draft PR without escalation"
		if l.repaired {
			message = "review stopped by provider quota"
		}
		logger.Warn(message, attrs...)
		return reviewPaused, false
	}
	logger.Warn("review paused by provider quota; keeping round, findings and worktree", attrs...)
	if err := l.waitProvider(ctx, provider); err != nil || ctx.Err() != nil {
		return reviewCanceled, false
	}
	return 0, true
}

func (l *reviewLoop) revalidateFix(ctx context.Context, logger *slog.Logger, maxRounds int, evidence reviewFixEvidence, moved escalationReason) (reviewOutcome, bool) {
	if _, err := l.publishedFix(evidence, nil).await(ctx, logger); err != nil {
		if shutdown.IsStopped(err) {
			return reviewCanceled, false
		}
		return l.rejectWrite(ctx, logger, evidence.round, maxRounds, staleFixReason(err, moved), err), false
	}
	return 0, true
}

func (l *reviewLoop) revalidatePR(ctx context.Context, logger *slog.Logger, round, maxRounds int, publishedSHA string, moved escalationReason) (reviewOutcome, bool) {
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
			logger.Warn("could not revalidate PR before the next attempt; retrying", "err", err, "wait", delay.String())
			if shutdown.Sleep(ctx, delay) != nil {
				return reviewCanceled, false
			}
			continue
		}
		if err := pr.admit(snap, publishedSHA); err != nil {
			return l.rejectWrite(ctx, logger, round, maxRounds, moved, err), false
		}
		return 0, true
	}
}

func reviewFixResume(publishedSHA string) string {
	return prompts.ResumeReview(publishedSHA)
}

func (l *reviewLoop) postComment(ctx context.Context, kind ReviewMarkerKind, round int, visible string) error {
	if l.conflicts != nil {
		l.checkpoint.observeHead(l.conflicts.expectedHead)
	}
	body, pending := l.checkpoint.commentIntent(kind, round, visible)
	if kind == ReviewMarkerReview && pending != nil && ctx.Err() != nil {
		l.checkpoint.commentNotSent(pending)
		return ctx.Err()
	}
	err := l.comment(ctx, l.repo, l.prURL, body)
	l.checkpoint.commentPosted(ctx, pending, err)
	return err
}

func (l *reviewLoop) escalate(ctx context.Context, logger *slog.Logger, round, maxRounds int, reason escalationReason) reviewOutcome {
	head := ""
	if l.conflicts != nil {
		head = l.conflicts.expectedHead
	}
	return l.escalateAtHead(ctx, logger, round, maxRounds, reason, head)
}

func (l *reviewLoop) escalateAtHead(ctx context.Context, logger *slog.Logger, round, maxRounds int, reason escalationReason, head string) reviewOutcome {
	l.escalation = reason
	pr := l.publication()
	allowExternal := reason == headUnverified || reason == headChanged || reason == pauseHeadMoved ||
		reason.toleratesMovedHead()
	read := l.snapshot
	if l.repaired {
		read = l.conflicts.handoffSnapshot(read)
	}
	check := pr.escalationCheck(read, head, allowExternal)
	if err := check(ctx); ctx.Err() != nil || err != nil {
		var moved *github.HeadMismatchError
		if l.repaired && !allowExternal && ctx.Err() == nil && errors.As(err, &moved) {
			return l.escalateAtHead(ctx, logger, round, maxRounds, headChanged, head)
		}
		return l.escalationBlocked(ctx, logger, err)
	}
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

func (l *reviewLoop) handedOff() bool {
	return l.escalation == roundsExhausted && !l.writeFailed
}

func buildReviewPrompt(logger *slog.Logger, repoRoot string, ref config.SkillRef, issue *github.Issue, prURL, branch string, round, maxRounds int) (string, error) {
	prompt, _, err := resolveReviewPrompt(logger, repoRoot, ref, issue, prURL, branch, round, maxRounds)
	return prompt, err
}

func resolveReviewPrompt(logger *slog.Logger, repoRoot string, ref config.SkillRef, issue *github.Issue, prURL, branch string, round, maxRounds int) (prompt, procedure string, err error) {
	if issue == nil {
		return "", "", errors.New("build review prompt: nil issue")
	}
	skill, err := skills.Resolve(logger, repoRoot, skills.Name(ref.Name), ref.Path)
	if err != nil {
		return "", "", fmt.Errorf("read review skill file: %w", err)
	}
	prompt = prompts.Review{Issue: promptIssue(skill.Content, issue), PR: prURL, Branch: branch, Round: round, MaxRounds: maxRounds}.Render()
	return prompt, skill.Content, nil
}

func buildReviewFixPrompt(workflowPrompt, branch, prURL string, round, maxRounds int, res *runner.ReviewResult) string {
	data := prompts.ReviewFix{Workflow: workflowPrompt, Branch: branch, PR: prURL, Round: round, MaxRounds: maxRounds}
	if res == nil {
		return data.Render()
	}
	data.Summary = strings.TrimSpace(res.Summary)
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
		data.Comments = append(data.Comments, prompts.Comment{Location: loc, Severity: sev, Text: strings.TrimSpace(c.Comment)})
	}
	return data.Render()
}

func (l *reviewLoop) roundHead(ctx context.Context, logger *slog.Logger, previous string) (string, error) {
	var expected string
	retries := &readRetries{}
	if l.conflicts != nil {
		previous, expected = l.conflicts.previousHead, l.conflicts.expectedHead
		retries = l.conflicts.readbackRetries()
	}
	sleep := l.sleep
	if sleep == nil {
		sleep = sleepCtx
	}
	sha, err := verifyHeadWithRetry(ctx, logger, previous, expected, retries, scheduledWait(sleep), func(ctx context.Context) (string, error) {
		return l.verifyReviewHead(ctx, "", "")
	})
	if err == nil && l.conflicts != nil {
		l.conflicts.confirmHead(sha)
	}
	return sha, err
}

func verifyHeadWithRetry(ctx context.Context, logger *slog.Logger, previous, expected string, retries *readRetries,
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
		if previous == "" || !errors.As(err, &mismatch) {
			return "", err
		}
		staleSnapshot := expected != "" && strings.EqualFold(mismatch.Published, expected) && strings.EqualFold(mismatch.Local, previous)
		if !staleSnapshot && !strings.EqualFold(mismatch.Published, previous) {
			return "", err
		}
		if !staleSnapshot && expected != "" && !strings.EqualFold(mismatch.Local, expected) {
			return "", fmt.Errorf("%w: %w", errPreviousPRHead, err)
		}
		delay, ok := retries.next()
		if !ok {
			return "", fmt.Errorf("%w: %w", errPreviousPRHead, err)
		}
		if !staleSnapshot {
			expected = mismatch.Local
		}
		logger.Info("PR still reports previous head after push; retrying verification", "previous_sha", previous, "expected_sha", expected, "delay", delay)
		if err := sleep(ctx, delay); err != nil {
			return "", err
		}
	}
}

func suggestionOnlyRequest(res *runner.ReviewResult) bool {
	if res == nil || res.Verdict != runner.VerdictRequestChanges || len(res.Comments) == 0 {
		return false
	}
	for _, c := range res.Comments {
		if !runner.IsSuggestionSeverity(c.Severity) {
			return false
		}
	}
	return true
}
