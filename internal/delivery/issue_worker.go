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
	"dumb-factory/internal/git"
	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
)

// issueWorker holds the dependencies used to process a single issue inside an
// isolated worktree.
type issueWorker struct {
	cfg      *config.Config
	repoRoot string
	logDir   string
	poll     time.Duration
	slots    int
	wm       *git.WorktreeManager
	logger   *slog.Logger
	// registry tracks PR ownership and retains repair state after cleanup.
	registry *prRegistry
	// gate applies harness quota pauses; nil disables them.
	gate *providerGate
	// revalidate checks that the issue is still open and unclaimed before
	// an implementation resumes after a quota pause; nil skips the check.
	revalidate func(ctx context.Context, issue int) error
	// tele records the run; nil disables telemetry.
	tele *Telemetry
	// records stores the interim review records of ordinary issue reviews;
	// nil disables them.
	records *store.ReviewRecords
}

// run prepares the issue's worktree, runs the coder in it, publishes the PR
// from the host if needed, optionally runs the Draft PR review/fix loop, and
// waits for the PR to merge or close. The worktree is always removed before
// run returns. It reports ResultMerged when the PR was merged, ResultHandoff when
// review reached its round limit with a complete human handoff, ResultEscalated
// when a technical failure was escalated to a human (the open Draft PR
// prevents duplicate pickup, so no failure cooldown is needed), ResultCanceled
// when shutdown interrupts processing, and ResultFailed for other failures.
func (w *issueWorker) run(ctx context.Context, slot int, issue github.Issue) Result {
	base := w.logger
	if base == nil {
		base = slog.Default()
	}
	logger := base.With("slot", slot, "issue", issue.Number)

	// One run per attempt, correlated through ctx with every step below.
	tr := w.tele.beginIssue(slot, &issue)
	ctx = context.WithValue(ctx, launchIssueKey{}, issue)
	res := w.process(withTrace(ctx, tr), logger, issue)
	tr.finishIssue(res)
	return res
}

// process is the body of run: it works on issue until the worker reaches a
// terminal result.
func (w *issueWorker) process(ctx context.Context, logger *slog.Logger, issue github.Issue) Result {
	tr := traceFrom(ctx)
	if ctx.Err() != nil {
		return ResultCanceled
	}

	prompt, err := buildPrompt(w.cfg, w.repoRoot, &issue)
	if err != nil {
		logger.Error("failed to build prompt", "err", err)
		return ResultFailed
	}

	dir, err := w.wm.Prepare(ctx, issue.Number)
	if err != nil {
		res := workError(logger, "failed to prepare worktree", err)
		// Prepare may have partially created the worktree. Cleanup uses its
		// own bounded context, so it also runs after shutdown.
		if cerr := w.wm.Cleanup(issue.Number); cerr != nil {
			logger.Warn("failed to clean up worktree", "err", cerr)
		}
		return res
	}
	var watchedPR string
	defer func() {
		if watchedPR != "" {
			w.registry.release(watchedPR)
		}
	}()
	defer func() {
		if err := w.wm.Cleanup(issue.Number); err != nil {
			logger.Warn("failed to clean up worktree", "worktree", dir, "err", err)
		} else {
			logger.Info("removed worktree", "worktree", dir)
		}
	}()
	logger.Info("prepared worktree", "worktree", dir)

	coder := w.newCoder(fmt.Sprintf("issue-%d", issue.Number), logger)
	configureEdits(coder, w.cfg, w.wm, fmt.Sprintf("work/issue-%d-", issue.Number))
	resp, err := w.implement(ctx, logger, &issue, prompt, dir, coder, coder.EffectiveProvider())
	if err != nil {
		return workError(logger, "coder run failed", err)
	}

	prURL := deref(resp.PRUrl)
	branch := deref(resp.Branch)

	logger.Info("coder finished",
		"status", resp.Status,
		"pr_url", prURL,
		"branch", branch,
		"turns", resp.NumTurns,
		"cost_usd", resp.CostUSD,
		"duration_ms", resp.DurationMS,
		"session_id", resp.SessionID,
		"log_file", resp.LogFile,
		"summary", resp.Summary,
	)

	if resp.Status != "success" {
		logger.Warn("coder did not produce a mergeable PR", "status", resp.Status)
		return ResultFailed
	}

	pub, res, stop := w.publishIssue(ctx, logger, &issue, prompt, dir, coder, resp)
	watchedPR = pub.watched
	if stop {
		return res
	}
	prURL, branch, repairer := pub.prURL, pub.branch, pub.repairer
	tr.published(prURL, branch)

	if loop := w.newReviewLoop(&issue, prompt, dir, branch, prURL, logger); loop != nil {
		loop.conflicts = repairer
		if loop.checkpoint = newReviewCheckpoint(w.records, issue.Number, prURL, branch, logger); loop.checkpoint != nil {
			loop.checkpoint.reads = productionCommentReads()
		}
		if result, done := reviewWorkResult(loop, loop.run(ctx), prURL, logger); done {
			return result
		}
	}

	endWait := tr.waitMerge()
	outcome := w.newMonitor(&issue, prompt, dir, branch, prURL, repairer, logger).run(ctx)
	endWait(outcome.String())
	logger.Info("PR wait completed", "pr_url", prURL, "outcome", outcome)
	return issueMonitorResult(outcome)
}

func issueMonitorResult(outcome monitorOutcome) Result {
	switch outcome {
	case monitorMerged:
		return ResultMerged
	case monitorHandoff:
		return ResultHandoff
	case monitorEscalated:
		return ResultEscalated
	case monitorCanceled:
		return ResultCanceled
	}
	return ResultFailed
}

// issuePublication is the published PR of an issue run.
type issuePublication struct {
	prURL    string
	branch   string
	repairer *conflictRepairer
	// watched is the PR acquired in the registry; the caller releases it, also
	// when publication stopped after the acquisition.
	watched string
}

// publishIssue verifies the coder's result, gates the branch against main and
// hands the issue to a supplied or host-created PR through publish.
// Issue-specific policy stays here: the Draft stage follows the configured
// review, an unresolved conflict on a supplied PR is escalated to a human, and
// every outcome maps to a Result. stop reports that the worker is finished
// with the returned result.
func (w *issueWorker) publishIssue(ctx context.Context, logger *slog.Logger, issue *github.Issue, prompt, dir string,
	coder *runner.SubprocessCoder, resp *runner.CoderResult,
) (pub issuePublication, result Result, stop bool) {
	tr := traceFrom(ctx)
	prURL := deref(resp.PRUrl)
	branch := deref(resp.Branch)

	// Verify the actual checkout, origin and any coder-supplied PR before
	// any GitHub write. The verified branch replaces the reported one, so an
	// omitted branch is carried consistently into publication and fixes.
	if ctx.Err() != nil {
		logger.Info("shutdown requested; skipping publication")
		return pub, ResultCanceled, true
	}
	tr.stage(store.StagePublishingPR)
	draft := reviewEnabled(w.cfg)
	checkout, supplied, err := productionPublisher().verifyPublication(ctx, publicationRequest{
		Repo:         w.cfg.Repo,
		WorkDir:      dir,
		Branch:       branch,
		PRURL:        prURL,
		RequireDraft: draft,
	})
	if err != nil {
		return pub, workError(logger, "refusing publication: verification failed", err, "branch", branch, "pr_url", prURL), true
	}
	branch = checkout.Branch
	tr.published("", branch)

	// Publish or hand off only a head that merges cleanly with refreshed
	// main. A confirmed conflict goes back to the coder first.
	repairer := w.newRepairer(issue, prompt, dir, branch, logger)
	published := publish(ctx, publishRequest{
		repo: w.cfg.Repo, workDir: dir, registry: w.registry,
		checkout: checkout, supplied: supplied, draft: draft,
		create: issuePROptions(issue, resp, coder),
	}, repairer)
	pub.watched = published.watched
	switch {
	case published.gateStopped():
		return pub, w.issueGateResult(ctx, logger, published, repairer, prURL), true
	case errors.Is(published.err, errPRWatched) && published.supplied:
		logger.Error("cannot acquire verified PR for conflict checks", "pr_url", published.url)
		return pub, ResultFailed, true
	case errors.Is(published.err, errPRWatched):
		logger.Error("cannot acquire published PR for monitoring", "pr_url", published.url)
		return pub, ResultFailed, true
	case published.err != nil:
		return pub, workError(logger, "failed to publish PR from host", published.err, "branch", branch), true
	case published.supplied:
		logger.Info("verified PR reported by coder", "pr_url", published.url, "branch", branch, "head", checkout.HeadSHA)
	default:
		logger.Info("PR published by host", "pr_url", published.url, "branch", branch)
	}
	pub.prURL, pub.branch, pub.repairer = published.url, branch, repairer
	return pub, 0, false
}

// issueGateResult maps a conflict gate that stopped Issue publication to the
// worker result. A supplied PR is already visible to humans and claims the
// issue, so it is escalated instead of retried; without a PR nothing is
// written to GitHub and the failure cooldown applies.
func (w *issueWorker) issueGateResult(ctx context.Context, logger *slog.Logger, published publication, repairer *conflictRepairer, reportedPR string) Result {
	switch published.gate {
	case gateCanceled:
		logger.Info("shutdown requested; skipping publication")
		return ResultCanceled
	case gatePaused:
		// A provider quota stopped the repair without waiting (--once). Nothing
		// was reported; a supplied PR keeps claiming the issue.
		logger.Warn("conflict repair stopped by provider quota; withholding publication", "pr_url", reportedPR)
		if published.supplied {
			return ResultEscalated
		}
		return ResultFailed
	case gateHeadUnconfirmed, gateBlocked:
		return ResultEscalated
	case gateEnded:
		logger.Info("supplied PR reached a terminal state; stopping", "pr_url", published.url, "outcome", repairer.ended)
		if repairer.ended == monitorMerged {
			return ResultMerged
		}
		return ResultFailed
	}
	if published.supplied {
		report := newConflictReporter(logger, prWrites{snapshot: repairer.snapshot, comment: github.CommentPR, addLabel: github.AddPRLabelIf})
		report(ctx, repairer.publication(), repairer.expectedHead, repairer.failure)
		return ResultEscalated
	}
	logger.Error("withholding publication: branch does not merge cleanly with main", "reason", repairer.failure)
	return ResultFailed
}

// workError classifies the operation's own error so cleanup and later
// cancellation cannot change an attempt's outcome.
func workError(logger *slog.Logger, message string, err error, attrs ...any) Result {
	if errors.Is(err, context.Canceled) {
		logger.Info("worker stopped by shutdown", append(attrs, "operation", message, "err", err)...)
		return ResultCanceled
	}
	logger.Error(message, append(attrs, "err", err)...)
	return ResultFailed
}

// reviewWorkResult maps the outcome of the Draft review loop to the worker
// result. It reports done=false only for reviewApproved, after which the
// worker waits for the merge.
func reviewWorkResult(loop *reviewLoop, outcome reviewOutcome, prURL string, logger *slog.Logger) (Result, bool) {
	switch outcome {
	case reviewApproved:
		return 0, false
	case reviewMerged:
		logger.Info("PR merged during automated review", "pr_url", prURL)
		return ResultMerged, true
	case reviewClosed:
		// Like a PR closed while waiting for merge: the issue is free
		// again and is retried after the failure cooldown.
		logger.Warn("PR closed without merge during automated review", "pr_url", prURL)
		return ResultFailed, true
	case reviewPaused:
		// A provider quota stopped the review without waiting (--once).
		// Nothing was reported and the open Draft PR still claims the
		// issue, so release the slot without a failure cooldown; --once
		// still reports it as a failure.
		logger.Warn("review stopped by provider quota; leaving Draft PR for a later run; releasing slot", "pr_url", prURL)
		return ResultEscalated, true
	case reviewEscalated:
		// The open Draft PR claims the issue, so it is not picked up
		// again; release the slot without a failure cooldown.
		if loop.handedOff() {
			logger.Info("review round limit reached; handed off to human; releasing slot", "pr_url", prURL)
			return ResultHandoff, true
		}
		logger.Warn("review stopped after a technical failure; releasing slot",
			"pr_url", prURL, "reason", loop.escalation)
		return ResultEscalated, true
	case reviewCanceled:
		logger.Info("shutdown requested; review loop stopped", "pr_url", prURL)
		return ResultCanceled, true
	}
	logger.Error("unknown review outcome", "pr_url", prURL, "outcome", outcome)
	return ResultFailed, true
}

// newRepairer returns the conflict repairer for the issue branch in dir. Its
// repair budget is shared by publication, review and merge waiting.
func (w *issueWorker) newRepairer(issue *github.Issue, workflowPrompt, dir, branch string, logger *slog.Logger) *conflictRepairer {
	subject := fmt.Sprintf("issue #%d: %s", issue.Number, issue.Title)
	r := newHostRepairer(w.wm, w.cfg.Repo, dir, branch, subject, workflowPrompt, logger, func(attempt int) runner.Coder {
		return w.gate.gateCoder(w.newCoder(fmt.Sprintf("issue-%d-conflict-%d", issue.Number, attempt), logger), roleConflict)
	})
	r.newCICoder = w.ciCoder(logger)
	// Before publication a resumed repair rechecks that the issue is still
	// open and unclaimed; afterwards its PR snapshot takes over.
	var revalidate func(ctx context.Context) error
	if w.revalidate != nil {
		revalidate = func(ctx context.Context) error { return w.revalidate(ctx, issue.Number) }
	}
	return r.resumeAfterPause(w.gate, revalidate)
}

// newMonitor returns the merge monitor for the published issue PR. The
// expected factory head follows the PR from publication and review; a confirmed
// conflict is repaired in place and, when review is configured, the PR is
// returned to Draft and reviewed again before Ready.
func (w *issueWorker) newMonitor(issue *github.Issue, workflowPrompt, dir, branch, prURL string, repairer *conflictRepairer, logger *slog.Logger) *mergeMonitor {
	repo := w.cfg.Repo
	report := newConflictReporter(logger, prWrites{snapshot: repairer.snapshot, comment: github.CommentPR, addLabel: github.AddPRLabelIf})
	return &mergeMonitor{
		repo:   repo,
		prURL:  prURL,
		branch: branch,
		poll:   w.poll,
		logger: logger,
		state:  repairer.prRepairState,
		checkoutHead: func(ctx context.Context) (string, error) {
			co, err := git.VerifyCheckout(ctx, dir, repo, branch)
			return co.HeadSHA, err
		},
		snapshot:   github.FetchPRSnapshot,
		branchHead: fetchBranchHead,
		onCI: func(ctx context.Context, s github.PRSnapshot, _ *prRepairState) (conflictAction, error) {
			if repairer.publication().admit(s, repairer.expectedHead) != nil {
				return conflictAction{}, nil
			}
			f, err := github.NewClient(nil).FailedCI(ctx, repo, s)
			if err != nil || f == nil {
				return conflictAction{}, err
			}
			action, err := repairer.recoverCI(ctx, s, f, reviewEnabled(w.cfg), github.DraftPR, func() *reviewLoop { return w.newReviewLoop(issue, workflowPrompt, dir, branch, prURL, logger) })
			if !action.stop && ctx.Err() == nil {
				traceFrom(ctx).stage(store.StageWaitingMerge)
			}
			return action, err
		},
		onConflict: func(ctx context.Context, _ github.PRSnapshot) conflictAction {
			action := resolvePublishedConflict(ctx, logger, repairer, reviewEnabled(w.cfg), github.DraftPR,
				func() *reviewLoop { return w.newReviewLoop(issue, workflowPrompt, dir, branch, prURL, logger) })
			// After a repair the run goes back to waiting for the merge. A
			// stop or shutdown keeps the last active stage for the run's
			// terminal record.
			if !action.stop && ctx.Err() == nil {
				traceFrom(ctx).stage(store.StageWaitingMerge)
			}
			return action
		},
		report: func(ctx context.Context, _ github.PRSnapshot, head string, reason escalationReason) bool {
			if repairer.externalHead != "" {
				_, number, _ := github.ParsePRURL(prURL)
				return hostPRWrites().reportExternalConflict(ctx, logger, repo, prURL, number, branch, head, nil)
			}
			return report(ctx, repairer.publication(), head, reason)
		},
	}
}

// reviewEnabled reports whether the automated Draft PR review loop is
// configured.
func reviewEnabled(cfg *config.Config) bool {
	return cfg != nil && cfg.Reviewer.Enabled()
}

// newCoder returns the configured subprocess for implementation or repair.
func (w *issueWorker) newCoder(runLabel string, logger *slog.Logger) *runner.SubprocessCoder {
	return runner.NewSubprocessCoder(w.cfg.Coder, runner.SubprocessOptions{
		LogDir:         w.logDir,
		RunLabel:       runLabel,
		Logger:         logger,
		SuppressStderr: w.slots > 1,
	})
}

// newReviewLoop returns the Draft PR review/fix loop for the published PR,
// or nil when no reviewer is configured (the PR then goes straight to the
// merge monitor).
func (w *issueWorker) newReviewLoop(issue *github.Issue, workflowPrompt, dir, branch, prURL string, logger *slog.Logger) *reviewLoop {
	if !reviewEnabled(w.cfg) {
		return nil
	}
	rc := w.cfg.Reviewer
	loop := &reviewLoop{
		repo:           w.cfg.Repo,
		repoRoot:       w.repoRoot,
		reviewerCfg:    rc,
		reviewACP:      w.reviewACP,
		issue:          issue,
		prURL:          prURL,
		branch:         branch,
		workDir:        dir,
		workflowPrompt: workflowPrompt,
		logger:         logger,
		newReviewer: func(round int) runner.Reviewer {
			reviewer := runner.NewSubprocessReviewer(rc.AgentConfig, runner.SubprocessOptions{
				LogDir:         w.logDir,
				RunLabel:       fmt.Sprintf("review-issue-%d-round-%d", issue.Number, round),
				Logger:         logger,
				SuppressStderr: w.slots > 1,
			})
			return w.gate.gateReviewer(reviewer)
		},
		newCoder: func(round int) runner.Coder {
			coder := w.newCoder(fmt.Sprintf("issue-%d-review-fix-%d", issue.Number, round), logger)
			configureEdits(coder, w.cfg, w.wm, "")
			return w.gate.gateCoder(coder, roleFix)
		},
		comment:  github.CommentPR,
		ready:    github.ReadyPR,
		addLabel: github.AddPRLabelIf,
		push:     git.PushBranch,
		checkoutHead: func(ctx context.Context, repo, workDir, branch string) (string, error) {
			co, err := git.VerifyCheckout(ctx, workDir, repo, branch)
			return co.HeadSHA, err
		},
		coderProvider: w.cfg.Coder.ResolvedCoder().Provider,
		snapshot:      github.FetchPRSnapshot,
		retryDelay:    w.poll,
	}
	// Continuous mode resumes an interrupted review or fix after the shared
	// quota pause; --once stops without waiting.
	if w.gate != nil && !w.gate.once {
		loop.waitProvider = w.gate.waitAvailable
	}
	return loop
}

// deref returns *s, or "" when s is nil.
func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// buildPrompt reads the skill file from the repo and appends issue details,
// including the issue's Milestone when one is assigned.
func buildPrompt(cfg *config.Config, repoRoot string, issue *github.Issue) (string, error) {
	if cfg == nil || issue == nil {
		return "", errors.New("build prompt: nil config or issue")
	}
	skillPath := filepath.Join(repoRoot, cfg.WorkflowSkill)
	skill, err := os.ReadFile(skillPath)
	if err != nil {
		return "", fmt.Errorf("read skill file %s: %w", skillPath, err)
	}

	var sb strings.Builder
	sb.Write(skill)
	sb.WriteString("\n\n---\n\n")
	writeIssueDetails(&sb, issue)
	return sb.String(), nil
}

func configureEdits(coder *runner.SubprocessCoder, cfg *config.Config, wm *git.WorktreeManager, branch string) {
	if cfg.CodexHostCommit && coder.EffectiveProvider() == runner.ProviderCodex {
		coder.BeginEdits = func(ctx context.Context, dir string) (string, func(context.Context, []string) error, error) {
			return wm.BeginEdits(ctx, dir, cfg.Repo, branch)
		}
	}
}
