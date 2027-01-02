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
	"dumb-factory/internal/launch"
	"dumb-factory/internal/prompts"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/runner/acp"
	"dumb-factory/internal/shutdown"
	"dumb-factory/internal/store"
)

type issueWorker struct {
	onPublished func(string)
	repairReady ReadyRepairFunc
	coderACP    acp.Launcher
	cfg         *config.Config
	repoRoot    string
	logDir      string
	poll        time.Duration
	minRetry    time.Duration
	checkSleep  func(context.Context, time.Duration) error
	slots       int
	wm          *git.WorktreeManager
	logger      *slog.Logger
	registry    *prRegistry
	gate        *providerGate
	revalidate  func(ctx context.Context, issue int) error
	claim       claimReader
	tele        *Telemetry
	records     *store.ReviewRecords
	updates     *branchUpdater
	pinned      *config.AgentConfig
	reviewLimit time.Duration
	runCodex    codexRun
}

func (w *issueWorker) run(ctx context.Context, slot int, issue github.Issue) Result {
	base := w.logger
	if base == nil {
		base = slog.Default()
	}
	logger := base.With("slot", slot, "issue", issue.Number)

	assigned, err := w.assign(issue)
	if err != nil {
		if w.liveAgents() != nil {
			logger.Warn("skipping issue: its coder labels do not fit the current coder", "err", err)
			return ResultCanceled
		}
		logger.Error("refusing issue with invalid coder labels", "err", err)
		return ResultFailed
	}
	if w.cfg.CoderLabelsEnabled() {
		logger.Info("assigned coder settings", "model", assigned.cfg.Coder.Model, "effort", assigned.cfg.Coder.Effort)
	}
	tr := w.tele.beginIssue(slot, &issue)
	ctx = withPinnedCoder(context.WithValue(ctx, launchIssueKey{}, issue), assigned.pinned)
	res := assigned.process(withTrace(ctx, tr), logger, issue)
	if res != ResultTransferred {
		tr.finishIssue(res)
	}
	return res
}

func (w *issueWorker) assign(issue github.Issue) (*issueWorker, error) {
	if !w.cfg.CoderLabelsEnabled() {
		return w, nil
	}
	current := w.cfg.Coder.ResolvedCoder()
	agents := w.liveAgents()
	if agents != nil {
		current = agents.Snapshot().Coder.Settings.AgentConfig()
	}
	coder, labelled, err := w.cfg.AssignCoder(current, issue.Number, issue.LabelNames())
	if err != nil {
		return nil, err
	}
	cfg := *w.cfg
	assigned := *w
	assigned.cfg = &cfg
	if agents == nil {
		cfg.Coder.Model, cfg.Coder.Effort = coder.Model, coder.Effort
		return &assigned, nil
	}
	skill := cfg.Coder.Skill
	cfg.Coder = coder
	cfg.Coder.Skill = skill
	if labelled {
		assigned.pinned = &coder
	}
	return &assigned, nil
}

func (w *issueWorker) process(ctx context.Context, logger *slog.Logger, issue github.Issue) Result {
	tr := traceFrom(ctx)
	if ctx.Err() != nil {
		return ResultCanceled
	}

	task, err := buildTaskPrompts(logger, w.cfg, w.repoRoot, &issue)
	if err != nil {
		return w.launchError(ctx, logger, "failed to build prompt", err)
	}

	dir, base, err := w.wm.PrepareIssue(ctx, issue.Number)
	if err != nil {
		res := w.launchError(ctx, logger, "failed to prepare worktree", err)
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
	cleanup := untilDone(func() error { return w.wm.Cleanup(issue.Number) })
	defer func() {
		if err := cleanup(); err != nil {
			logger.Warn("failed to clean up worktree", "worktree", dir, "err", err)
		} else {
			logger.Info("removed worktree", "worktree", dir)
		}
	}()
	logger.Info("prepared worktree", "worktree", dir)
	if err := w.setUpWorktree(ctx, logger, issue.Number, dir, base); err != nil {
		return w.launchError(ctx, logger, "failed to set up worktree", err)
	}

	coder := w.newCoder(fmt.Sprintf("issue-%d", issue.Number), logger)
	sessions := &coderSessions{worker: w, issue: issue.Number, dir: dir}
	defer func() {
		if err := sessions.close(); err != nil {
			logger.Warn("failed to close issue coder", "err", err)
		}
	}()
	var session *issueCoderSession
	var resp *runner.CoderResult
	turn := w.gate.coderTurn(ctx)
	if turn != nil {
		resp, session, err = w.runImplementation(ctx, logger, &issue, task.implement, dir, base, coder, turn, sessions.open)
		coder = coder.WithAgent(turn.agent)
	} else if session = sessions.openStartup(ctx); session != nil {
		resp, err = session.run(ctx, stepImplement, issue.Number, dir, "", "", task.implement, nil)
	} else {
		provider := coder.EffectiveProvider()
		edits := w.wm.EditSession(w.cfg.Repo, fmt.Sprintf("work/issue-%d-", issue.Number), provider)
		coder.BeginEdits = edits.Begin
		resp, err = w.implement(ctx, logger, &issue, task.implement, dir, coder, provider, edits.ImplementationSnapshot)
	}
	if writersMayRun(err) && !errors.Is(err, errCoderHandoff) {
		err = errors.Join(refuseRunningWriters(w, logger, dir), err)
	}
	if errors.Is(err, errCoderHandoff) {
		return ResultHeld
	}
	if err != nil {
		res := w.launchError(ctx, logger, "coder run failed", err)
		if !shutdown.IsStopped(err) {
			undelivered(ctx, logger, dir, reportedBranch(resp))
		}
		return res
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
		undelivered(ctx, logger, dir, branch)
		return ResultFailed
	}

	var openSession sessionOpener
	if turn != nil {
		openSession = sessions.open
	}
	pub, res, stop := w.publishIssue(ctx, logger, &issue, task, dir, coder, resp, session, openSession)
	watchedPR = pub.watched
	session = pub.session
	if stop {
		if pub.prURL == "" {
			undelivered(ctx, logger, dir, pub.branch)
		}
		return res
	}
	prURL, branch, repairer := pub.prURL, pub.branch, pub.repairer
	if shutdown.SchedulingStopped(ctx) {
		return w.leaveForResume(logger, issue.Number, pub)
	}

	if loop := w.newReviewLoop(&issue, task, dir, branch, prURL, logger); loop != nil {
		loop.conflicts = repairer
		loop.session, loop.openSession = session, openSession
		if loop.checkpoint = newReviewCheckpoint(w.records, issue.Number, prURL, branch, logger); loop.checkpoint != nil {
			loop.checkpoint.reads = productionCommentReads()
		}
		if result, done := reviewWorkResult(loop, loop.run(ctx), prURL, logger); done {
			return result
		}
		if shutdown.SchedulingStopped(ctx) {
			logger.Info("PR marked ready during shutdown; it waits for human merge", "pr_url", prURL)
			return ResultCanceled
		}
	}

	if err := sessions.close(); err != nil {
		return workError(logger, "failed to close issue coder before merge monitoring", err)
	}
	if result, done := w.transferReady(ctx, issue.Number, repairer.publication(), repairer.prRepairState, false, repairer.snapshot, cleanup); done {
		if result == ResultTransferred {
			watchedPR = ""
		}
		return result
	}
	endWait := tr.waitMerge()
	monitor := w.newMonitor(&issue, task, dir, branch, prURL, repairer, logger)
	monitor.onHold = w.transferHeld(ctx, logger, issue.Number, repairer, cleanup)
	outcome := monitor.run(ctx)
	if outcome == monitorTransferred {
		watchedPR = ""
		return ResultTransferred
	}
	endWait(outcome.String())
	logger.Info("PR wait completed", "pr_url", prURL, "outcome", outcome)
	return issueMonitorResult(outcome)
}

func untilDone(run func() error) func() error {
	done := false
	return func() error {
		if done {
			return nil
		}
		err := run()
		done = err == nil
		return err
	}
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

type issuePublication struct {
	prURL    string
	branch   string
	repairer *conflictRepairer
	watched  string
	session  *issueCoderSession
}

func (w *issueWorker) publishIssue(ctx context.Context, logger *slog.Logger, issue *github.Issue, task taskPrompts, dir string,
	coder *runner.SubprocessCoder, resp *runner.CoderResult, session *issueCoderSession, openSession sessionOpener,
) (pub issuePublication, result Result, stop bool) {
	tr := traceFrom(ctx)
	prURL := deref(resp.PRUrl)
	branch := deref(resp.Branch)

	if ctx.Err() != nil {
		logger.Info("shutdown requested; skipping publication")
		return pub, ResultCanceled, true
	}
	pub.branch, pub.session = branch, session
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
	if session != nil && session.head != "" && checkout.HeadSHA != session.head {
		logger.Error("refusing publication after coder head changed", "expected", session.head, "head", checkout.HeadSHA)
		return pub, ResultFailed, true
	}
	branch = checkout.Branch
	pub.branch = branch
	tr.published("", branch)

	repairer := w.newRepairer(issue, task, dir, branch, logger)
	req := publishRequest{
		repo: w.cfg.Repo, workDir: dir, registry: w.registry, onPublished: w.onPublished,
		checkout: checkout, supplied: supplied, draft: draft,
		create: issuePROptions(issue, resp, coder),
	}
	checks := w.newIssueChecks(logger, issue, task, dir, branch, session)
	if checks != nil {
		checks.openSession = openSession
		req.checkHead = checks.checkHead
		repairer.checks = checks.hostChecks
	}
	published := publish(ctx, req, repairer)
	if checks != nil {
		pub.session = checks.session
	}
	pub.watched, pub.prURL = published.watched, published.url
	switch {
	case published.gateStopped():
		return pub, w.issueGateResult(ctx, logger, published, repairer, prURL), true
	case errors.Is(published.err, errCoderHandoff):
		return pub, ResultHeld, true
	case errors.Is(published.err, errPRWatched) && published.supplied:
		logger.Error("cannot acquire verified PR for conflict checks", "pr_url", published.url)
		return pub, ResultFailed, true
	case errors.Is(published.err, errPRWatched):
		logger.Error("cannot acquire published PR for monitoring", "pr_url", published.url)
		return pub, ResultFailed, true
	case errors.Is(published.err, errChecksFailed), errors.Is(published.err, errCheckStateUnconfirmed), errors.Is(published.err, errCheckCanceled):
		return pub, checksWithheldResult(logger, published, branch), true
	case published.err != nil:
		return pub, workError(logger, "failed to publish PR from host", published.err, "branch", branch), true
	case published.supplied:
		logger.Info("verified PR reported by coder", "pr_url", published.url, "branch", branch, "head", checkout.HeadSHA)
	default:
		logger.Info("PR published by host", "pr_url", published.url, "branch", branch)
	}
	tr.published(published.url, branch)
	tr.milestone(store.MilestonePublished, published.url, repairer.currentHead())
	if !draft {
		phase := store.ReadyConfirmed
		if published.supplied {
			phase = store.ReadyObserved
		}
		tr.phaseMilestone(store.MilestoneReady, published.url, repairer.currentHead(), phase)
	}
	pub.prURL, pub.branch, pub.repairer = published.url, branch, repairer
	return pub, 0, false
}

func (w *issueWorker) issueGateResult(ctx context.Context, logger *slog.Logger, published publication, repairer *conflictRepairer, reportedPR string) Result {
	switch published.gate {
	case gateCanceled:
		logger.Info("shutdown requested; skipping publication")
		return ResultCanceled
	case gatePaused:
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
		report := newConflictReporter(logger, repairer.reportWrites())
		report(ctx, repairer.publication(), repairer.expectedHead, repairer.failure)
		return ResultEscalated
	}
	if repairer.failure == coderHandoffRefused {
		logger.Error("withholding publication: the conflict repair could not safely continue", "reason", repairer.failure)
		return ResultHeld
	}
	logger.Error("withholding publication: branch does not merge cleanly with main", "reason", repairer.failure)
	return ResultFailed
}

func (w *issueWorker) leaveForResume(logger *slog.Logger, issue int, pub issuePublication) Result {
	head := pub.repairer.currentHead()
	if !reviewEnabled(w.cfg) {
		logger.Info("PR published during shutdown; it waits for human review", "pr_url", pub.prURL, "head_sha", head)
		return ResultCanceled
	}
	checkpoint := newReviewCheckpoint(w.records, issue, pub.prURL, pub.branch, logger)
	if reason := checkpoint.pendingReview(w.cfg.Reviewer.EffectiveMaxRounds(), head); reason != "" {
		logger.Error("Draft PR published during shutdown needs manual handling: its review record was not saved",
			"pr_url", pub.prURL, "head_sha", head, "reason", reason)
		return ResultEscalated
	}
	logger.Info("Draft PR published during shutdown; run resume --pr to start its review",
		"pr_url", pub.prURL, "head_sha", head, "review_round", 1)
	return ResultCanceled
}

func undelivered(ctx context.Context, logger *slog.Logger, dir, branch string) {
	if shutdown.SchedulingStopped(ctx) {
		logger.Warn("result not delivered during shutdown; uncommitted edits stay in the worktree and commits on the local branch",
			"worktree", dir, "branch", branch)
	}
}

func reportedBranch(resp *runner.CoderResult) string {
	if resp == nil {
		return ""
	}
	return deref(resp.Branch)
}

func (w *issueWorker) launchError(ctx context.Context, logger *slog.Logger, message string, err error) Result {
	beforeStart := launch.Failed(ctx, err)
	once := w.gate != nil && w.gate.once
	if !beforeStart || once || errors.Is(err, context.Canceled) {
		return workError(logger, message, err)
	}
	logger.Warn(message, "err", err)
	return ResultFailed
}

func workError(logger *slog.Logger, message string, err error, attrs ...any) Result {
	if errors.Is(err, context.Canceled) {
		logger.Info("worker stopped by shutdown", append(attrs, "operation", message, "err", err)...)
		return ResultCanceled
	}
	logger.Error(message, append(attrs, "err", err)...)
	return ResultFailed
}

func reviewWorkResult(loop *reviewLoop, outcome reviewOutcome, prURL string, logger *slog.Logger) (Result, bool) {
	switch outcome {
	case reviewApproved:
		return 0, false
	case reviewMerged:
		logger.Info("PR merged during automated review", "pr_url", prURL)
		return ResultMerged, true
	case reviewClosed:
		logger.Warn("PR closed without merge during automated review", "pr_url", prURL)
		return ResultFailed, true
	case reviewPaused:
		logger.Warn("review stopped by provider quota; leaving Draft PR for a later run; releasing slot", "pr_url", prURL)
		return ResultEscalated, true
	case reviewEscalated:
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

func (w *issueWorker) newRepairer(issue *github.Issue, task taskPrompts, dir, branch string, logger *slog.Logger) *conflictRepairer {
	subject := fmt.Sprintf("issue #%d: %s", issue.Number, issue.Title)
	r := newHostRepairer(w.wm, w.cfg.Repo, dir, branch, subject, task, logger, func(attempt int) runner.Coder {
		return w.gate.gateCoder(w.newCoder(fmt.Sprintf("issue-%d-conflict-%d", issue.Number, attempt), logger), roleConflict)
	})
	r.provider = w.cfg.Coder.ResolvedCoder().Provider
	r.newCICoder = w.ciCoder(logger, task)
	r.newCIChecks = func(attempt int) *issueChecks {
		return w.newCIChecks(logger, issue, task.implement, dir, branch, attempt)
	}
	r.handoff, r.verifyClaim = w, w.claimCheck(issue)
	var revalidate func(ctx context.Context) error
	if w.revalidate != nil {
		revalidate = func(ctx context.Context) error { return w.revalidate(ctx, issue.Number) }
	}
	return r.resumeAfterPause(w.gate, revalidate)
}

func (w *issueWorker) newMonitor(issue *github.Issue, task taskPrompts, dir, branch, prURL string, repairer *conflictRepairer, logger *slog.Logger) *mergeMonitor {
	repo := w.cfg.Repo
	report := newConflictReporter(logger, repairer.reportWrites())
	return &mergeMonitor{
		mergeObserver: mergeObserver{
			repo: repo, prURL: prURL, branch: branch, poll: w.poll, minRetry: w.minRetry,
			state: repairer.prRepairState, snapshot: github.FetchPRSnapshot, updates: w.updates,
		},
		logger: logger,
		checkoutHead: func(ctx context.Context) (string, error) {
			return w.checkoutAt(ctx, logger, dir, branch, repairer.expectedHead)
		},
		branchHead: fetchBranchHead,
		onCI: func(ctx context.Context, s github.PRSnapshot, _ *prRepairState) (conflictAction, error) {
			if repairer.publication().admit(s, repairer.expectedHead) != nil {
				return conflictAction{}, nil
			}
			f, err := observeFailedCI(ctx, github.NewClient(nil), repo, s)
			if err != nil || f == nil {
				return conflictAction{}, err
			}
			if _, err := w.checkoutAt(ctx, logger, dir, branch, s.HeadSHA); err != nil {
				return conflictAction{}, err
			}
			action, err := repairer.recoverCI(ctx, s, f, reviewEnabled(w.cfg), github.DraftPR, func() *reviewLoop { return w.newReviewLoop(issue, task, dir, branch, prURL, logger) })
			if !action.stop && ctx.Err() == nil {
				traceFrom(ctx).stage(store.StageWaitingMerge)
			}
			return action, err
		},
		onConflict: func(ctx context.Context, _ github.PRSnapshot) conflictAction {
			action := resolvePublishedConflict(ctx, logger, repairer, reviewEnabled(w.cfg), github.DraftPR,
				func() *reviewLoop { return w.newReviewLoop(issue, task, dir, branch, prURL, logger) })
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

func (w *issueWorker) checkoutAt(ctx context.Context, logger *slog.Logger, dir, branch, head string) (string, error) {
	co, err := git.VerifyCheckout(ctx, dir, w.cfg.Repo, branch)
	if err != nil || strings.EqualFold(co.HeadSHA, head) {
		return co.HeadSHA, err
	}
	if err := w.wm.FastForward(ctx, dir, co.HeadSHA, strings.ToLower(head)); err != nil {
		logger.Warn("could not advance the checkout to the PR head", "local_head", co.HeadSHA, "head", head, "err", err)
		return co.HeadSHA, nil
	}
	co, err = git.VerifyCheckout(ctx, dir, w.cfg.Repo, branch)
	return co.HeadSHA, err
}

func reviewEnabled(cfg *config.Config) bool {
	return cfg != nil && cfg.Reviewer.Enabled()
}

func (w *issueWorker) liveAgents() *config.LiveAgents {
	if w.gate == nil {
		return nil
	}
	return w.gate.agents
}

func (w *issueWorker) newCoder(runLabel string, logger *slog.Logger) *runner.SubprocessCoder {
	coder := w.gate.newSubprocessCoder(w.cfg.Coder, runner.SubprocessOptions{
		LogDir:         w.logDir,
		RunLabel:       runLabel,
		Logger:         logger,
		SuppressStderr: w.slots > 1,
		CheckPrograms:  w.cfg.Repository.CheckPrograms(),
	})
	coder.HostChecks = len(w.cfg.Repository.DeclaredChecks()) > 0
	coder.Timeout = w.cfg.EffectiveCoderTimeout()
	return coder
}

func (w *issueWorker) newReviewLoop(issue *github.Issue, task taskPrompts, dir, branch, prURL string, logger *slog.Logger) *reviewLoop {
	if !reviewEnabled(w.cfg) {
		return nil
	}
	rc := w.cfg.Reviewer
	loop := &reviewLoop{
		repo:            w.cfg.Repo,
		repoRoot:        w.repoRoot,
		reviewerCfg:     rc,
		agents:          w.liveAgents(),
		reviewACP:       w.reviewACP,
		reviewAppServer: w.reviewAppServer,
		issue:           issue,
		prURL:           prURL,
		branch:          branch,
		workDir:         dir,
		workflowPrompt:  task.fix,
		logger:          logger,
		newReviewer: func(agent config.AgentConfig, round int) runner.Reviewer {
			reviewer := runner.NewSubprocessReviewer(agent, runner.SubprocessOptions{
				LogDir:         w.logDir,
				RunLabel:       fmt.Sprintf("review-issue-%d-round-%d", issue.Number, round),
				Logger:         logger,
				SuppressStderr: w.slots > 1,
			})
			return w.gate.gateReviewer(reviewer)
		},
		newCoder: func(round int) runner.Coder {
			return w.newReviewFixCoder(fmt.Sprintf("issue-%d-review-fix-%d", issue.Number, round), logger)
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
		handoff:       w,
		verifyClaim:   w.claimCheck(issue),
		snapshot:      github.FetchPRSnapshot,
		retryDelay:    w.poll,
		records:       w.records,
	}
	if w.gate != nil && !w.gate.once {
		loop.waitProvider = w.gate.waitAvailable
	}
	if len(w.cfg.Repository.DeclaredChecks()) > 0 {
		loop.newChecks = func(session *issueCoderSession, round int) *issueChecks {
			return w.newReviewChecks(logger, issue, task.fix, dir, branch, session, round)
		}
	}
	return loop
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func promptChecks(repository *config.RepositoryConfig) []prompts.Check {
	var checks []prompts.Check
	for _, check := range repository.DeclaredChecks() {
		checks = append(checks, prompts.Check{Name: check.Name, Run: check.Run})
	}
	return checks
}

func promptIssue(skill string, issue *github.Issue) prompts.Issue {
	return prompts.Issue{Skill: skill, Number: issue.Number, Title: issue.Title, Body: issue.Body, Milestone: strings.TrimSpace(issue.MilestoneTitle())}
}

func configureEdits(coder *runner.SubprocessCoder, cfg *config.Config, wm *git.WorktreeManager, branch string) *git.EditSession {
	session := wm.EditSession(cfg.Repo, branch, coder.EffectiveProvider())
	beginEditsAs(coder, session)
	return session
}

func beginEditsAs(coder *runner.SubprocessCoder, session *git.EditSession) {
	coder.BeginEdits = func(ctx context.Context, dir string) (string, func(context.Context, []string, string) error, error) {
		if turn := agentTurnFrom(ctx); turn != nil {
			session.Attempt(turn.provider(""), false)
		}
		return session.Begin(ctx, dir)
	}
}
