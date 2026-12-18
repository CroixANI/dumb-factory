// dumb-factory: a terminal agent that finds unblocked GitHub issues,
// runs a coder (e.g. claude) on each one, then waits for the PR to merge.
//
// Wiring, signal handling, final output and exit codes live here. The
// scheduler is internal/factory; other domain logic is in internal/: config,
// git, github, runner.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/dashboard"
	"dumb-factory/internal/factory"
	"dumb-factory/internal/git"
	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
)

func main() {
	os.Exit(run())
}

func verificationCanceled(err, parentErr error) bool {
	return errors.Is(err, context.Canceled) && errors.Is(parentErr, context.Canceled)
}

// run wires configuration, the worktree manager and the worker pool, and
// returns the process exit code. Keeping it separate from main lets deferred
// cleanup (worktree manager Close, signal stop) run before os.Exit.
func run() int {
	configFlag := flag.String("config", config.DefaultConfigPath, "path to config file")
	debugFlag := flag.Bool("debug", false, "enable debug logging")
	onceFlag := flag.Bool("once", false, "process a single batch of up to slots workable issues and exit")
	slotsFlag := flag.Int("slots", 0, "number of concurrent worker slots (overrides config slots; must be >= 1)")
	uiFlag := flag.String("ui", "", "serve the live dashboard on this host:port, e.g. 127.0.0.1:8080 (default: no port is opened)")
	flag.Parse()

	level := slog.LevelInfo
	if *debugFlag {
		level = slog.LevelDebug
	}
	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: level}))
	slog.SetDefault(logger)

	slotsSet, uiSet := false, false
	flag.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "slots":
			slotsSet = true
		case "ui":
			uiSet = true
		}
	})
	if slotsSet && *slotsFlag <= 0 {
		logger.Error("invalid --slots value; must be >= 1", "slots", *slotsFlag)
		return exitUsage
	}

	if uiSet {
		if err := validateUIAddr(*uiFlag); err != nil {
			logger.Error("invalid --ui value", "err", err)
			return exitUsage
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	cfgPath := config.ExpandHome(*configFlag)

	cfg, err := config.Load(cfgPath)
	if err != nil {
		logger.Error("failed to load config", "path", cfgPath, "err", err)
		return exitFailure
	}
	if cfg == nil {
		cfg, err = config.RunSetup(cfgPath)
		if err != nil {
			logger.Error("setup failed", "path", cfgPath, "err", err)
			return exitFailure
		}
	}

	slots, err := resolveSlots(*slotsFlag, slotsSet, cfg)
	if err != nil {
		logger.Error("invalid slot count", "err", err)
		return exitUsage
	}

	owner, repo, found := strings.Cut(cfg.Repo, "/")
	if !found || owner == "" || repo == "" {
		logger.Error("invalid repo format; expected owner/repo", "repo", cfg.Repo)
		return exitFailure
	}

	// Register before resource cleanup so the batch summary is the last line.
	var res factory.Result
	defer func() {
		if res.Report != nil {
			logOnceReport(logger, res.Report)
		}
	}()

	// Release ownership after telemetry and worktree cleanup.
	ownership, code := acquireOwnership(logger, os.Stderr, time.Now, store.StateRoot, owner, repo)
	if ownership == nil {
		return code
	}
	defer func() {
		if err := ownership.Release(); err != nil {
			logger.Warn("failed to release repository lock", "lock", ownership.Path(), "err", err)
		}
	}()

	repoRoot, err := runner.VerifyRepository(ctx, "", cfg.Repo)
	if err != nil {
		if verificationCanceled(err, ctx.Err()) {
			logger.Info("shutdown requested during repository verification")
			return exitOK
		}
		logger.Error("failed to verify local checkout", "repo", cfg.Repo, "err", err)
		return exitFailure
	}

	poll := time.Duration(cfg.EffectivePollInterval()) * time.Second
	logDir := cfg.EffectiveLogDir()

	wm, err := git.NewWorktreeManager(repoRoot, owner, repo)
	if err != nil {
		logger.Error("failed to create runtime directory", "repo_root", repoRoot, "err", err)
		return exitFailure
	}
	defer func() {
		if err := wm.Close(); err != nil {
			logger.Warn("failed to remove runtime directory", "runtime_dir", wm.RuntimeRoot(), "err", err)
		} else {
			logger.Info("removed runtime directory", "runtime_dir", wm.RuntimeRoot())
		}
	}()
	if err := wm.Prune(); err != nil {
		logger.Warn("startup git worktree prune failed", "repo_root", repoRoot, "err", err)
	}

	// The single telemetry writer starts before any dispatch and stops
	// before the runtime directory is removed and ownership is released.
	// The optional live dashboard binds only after the repository lock is
	// held and stops, with the writer drained, before it is released.
	// Storage and dashboard problems only produce warnings: the factory runs
	// without them.
	tele := startTelemetry(logger, store.StateRoot, owner, repo, slots, *uiFlag, time.Now, nil)
	defer tele.close(telemetryCloseTimeout)
	if tele == nil && *uiFlag != "" {
		logger.Warn("--ui ignored: telemetry is unavailable, so there is nothing to serve", "ui", *uiFlag)
	}

	coder := cfg.Coder.ResolvedCoder()
	logger.Info("dumb-factory started",
		"repo", cfg.Repo,
		"coder", coder.Binary,
		"coder_provider", coder.Provider,
		"coder_model", coder.Model,
		"coder_effort", coder.Effort,
		"reviewer_enabled", cfg.Reviewer.Enabled(),
		"workflow_skill", cfg.WorkflowSkill,
		"repo_root", repoRoot,
		"runtime_dir", wm.RuntimeRoot(),
		"poll_interval", poll.String(),
		"issue_label", cfg.IssueLabel,
		"log_dir", logDir,
		"slots", slots,
		"ui", *uiFlag,
		"once", *onceFlag,
		"auto_close_features", cfg.AutoCloseFeatures,
		"auto_close_milestone", cfg.AutoCloseMilestone,
		"auto_archive_openspec", cfg.AutoArchiveOpenSpec,
		"archive_skill", cfg.EffectiveArchiveSkill(),
		"debug", *debugFlag,
	)
	if cfg.Reviewer.Enabled() {
		reviewer := cfg.Reviewer.ResolvedReviewer()
		logger.Info("automated PR review enabled",
			"reviewer", reviewer.Binary,
			"reviewer_provider", reviewer.Provider,
			"reviewer_model", reviewer.Model,
			"reviewer_effort", reviewer.Effort,
			"review_skill", cfg.Reviewer.EffectiveSkill(),
			"max_rounds", cfg.Reviewer.EffectiveMaxRounds(),
		)
	}

	registry := newPRRegistry()
	gate := newConfiguredProviderGate(cfg.Coder, *onceFlag, logger, tele.observePause)
	w := &issueWorker{
		tele:       tele,
		cfg:        cfg,
		repoRoot:   repoRoot,
		logDir:     logDir,
		poll:       poll,
		slots:      slots,
		wm:         wm,
		logger:     logger,
		registry:   registry,
		gate:       gate,
		revalidate: githubIssueRevalidator(owner, repo),
	}
	repair := newPublishedRepair(cfg, owner, repo, repoRoot, logDir, wm, logger, gate)
	repair.tele = tele
	recoveredRepair := *repair
	recoveredRepair.attributed = true
	recoveredRepair.report = newConflictReporter(logger, hostPRWrites)

	merged := make(map[int]int)
	p := &factory.Pool{
		Merged: merged,
		Slots:  slots,
		Poll:   poll,
		Once:   *onceFlag,
		Logger: logger,
		FetchClaims: func(ctx context.Context) (map[int]string, error) {
			return github.OpenPRClaimedIssues(ctx, owner, repo)
		},
		FetchIssues: func(ctx context.Context, exclude map[int]bool, limit int) ([]github.Issue, error) {
			return factory.SelectIssues(ctx, factory.GitHubIssues{Owner: owner, Repo: repo}, factory.SelectOptions{
				Repo:          owner + "/" + repo,
				RequiredLabel: cfg.IssueLabel,
				Merged:        merged,
				Logger:        logger,
				Exclude:       exclude,
			}, limit)
		},
		Work: w.run,
		Gate: gate,
	}
	reconciler := &conflictReconciler{
		repo:     cfg.Repo,
		logger:   logger,
		registry: registry,
		listOpen: func(ctx context.Context) ([]github.PullRequest, error) {
			return github.ListOpenPRs(ctx, owner, repo)
		},
		snapshot:   runner.FetchPRSnapshot,
		branchHead: fetchBranchHead,
		repair:     recoveredRepair.repair,
		report:     reconcilerReport(logger, cfg.Repo, recoveredRepair.report),
	}
	idle := []func(context.Context) factory.IdleResult{reconciler.onIdle}
	if lm := newLifecycleManager(cfg, owner, repo, repoRoot, logDir, poll, wm, logger, registry, repair, gate); lm.enabled() {
		lm.tele = tele
		idle = append(idle, lm.onIdle)
	}
	p.OnIdle = factory.CombineIdle(idle...)
	res = p.Run(ctx)
	if res.Report == nil {
		logger.Info("shutting down")
	}
	return exitCode(res)
}

// Process exit codes. See README.md ("Exit codes").
const (
	// exitOK: a run shut down on a signal without an earlier --once failure,
	// or a --once batch was empty, merged or handed off to a human without an
	// operational failure.
	exitOK = 0
	// exitFailure: startup failed (config, setup, repository format, repository
	// lock, checkout identity, runtime directory) or a --once batch had an
	// operational failure.
	exitFailure = 1
	// exitUsage: invalid command-line arguments (including --slots < 1).
	exitUsage = 2
)

// acquireOwnership takes the exclusive local lock for owner/repo under the
// user state root. On failure it logs a repository-specific diagnostic and
// returns a nil lock with the exit code: contention and other lock errors
// (state directory, permissions) both stop startup with exitFailure, but only
// contention claims that another factory owns the repository. On contention
// only, it reads the owner's last local state.json once and prints a
// sanitized status to stderr; the snapshot never overrides the OS lock.
func acquireOwnership(logger *slog.Logger, stderr io.Writer, now func() time.Time, stateRoot func() (string, error), owner, repo string) (*store.RepoLock, int) {
	root, err := stateRoot()
	if err != nil {
		logger.Error("failed to resolve state directory for repository lock", "repo", owner+"/"+repo, "err", err)
		return nil, exitFailure
	}
	lock, err := store.AcquireRepoLock(root, owner, repo)
	switch {
	case err == nil:
		logger.Debug("acquired repository lock", "repo", owner+"/"+repo, "lock", lock.Path())
		return lock, exitOK
	case errors.Is(err, store.ErrRepoLocked):
		lockPath, _ := store.LockPath(root, owner, repo)
		logger.Error("another dumb-factory process already owns this repository; exiting",
			"repo", owner+"/"+repo, "lock", lockPath)
		if werr := store.WriteContentionReport(stderr, store.ObserveContention(root, owner, repo, now())); werr != nil {
			logger.Warn("failed to report repository status", "repo", owner+"/"+repo, "err", werr)
		}
		return nil, exitFailure
	default:
		logger.Error("failed to acquire repository lock", "repo", owner+"/"+repo, "err", err)
		return nil, exitFailure
	}
}

// resolveSlots returns the effective slot count: the --slots flag when it was
// explicitly set (it must be >= 1), otherwise cfg.EffectiveSlots().
func resolveSlots(flagValue int, flagSet bool, cfg *config.Config) (int, error) {
	if flagSet {
		if flagValue <= 0 {
			return 0, fmt.Errorf("--slots must be >= 1, got %d", flagValue)
		}
		return flagValue, nil
	}
	if cfg == nil {
		return 1, nil
	}
	return cfg.EffectiveSlots(), nil
}

// onceExitMessage is logged exactly once when a --once run finishes, after
// all workers drained and idle reconciliation completed.
const onceExitMessage = "completed single-batch run (--once); exiting"

// exitCode maps the scheduler outcome to the process exit code.
func exitCode(r factory.Result) int {
	if r.Failed {
		return exitFailure
	}
	return exitOK
}

// logOnceReport logs the final --once batch line.
func logOnceReport(logger *slog.Logger, r *factory.Report) {
	level, code := slog.LevelInfo, exitOK
	if r.AnyFailed() {
		level, code = slog.LevelError, exitFailure
	}
	logger.Log(context.Background(), level, onceExitMessage,
		"dispatched", r.Dispatched,
		"succeeded", r.Succeeded,
		"failed", r.Failed,
		"discovery_failed", r.DiscoveryFailed,
		"idle_failed", r.IdleFailed,
		"quota_exhausted", strings.Join(r.QuotaExhausted, ","),
		"exit_code", code,
	)
}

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
	tele *telemetry
}

// run prepares the issue's worktree, runs the coder in it, publishes the PR
// from the host if needed, optionally runs the Draft PR review/fix loop, and
// waits for the PR to merge or close. The worktree is always removed before
// run returns. It reports factory.WorkMerged when the PR was merged, factory.WorkHandoff when
// review reached its round limit with a complete human handoff, factory.WorkEscalated
// when a technical failure was escalated to a human (the open Draft PR
// prevents duplicate pickup, so no failure cooldown is needed), factory.WorkCanceled
// when shutdown interrupts processing, and factory.WorkFailed for other failures.
func (w *issueWorker) run(ctx context.Context, slot int, issue github.Issue) factory.WorkResult {
	base := w.logger
	if base == nil {
		base = slog.Default()
	}
	logger := base.With("slot", slot, "issue", issue.Number)

	// One run per attempt, correlated through ctx with every step below.
	tr := w.tele.beginIssue(slot, &issue)
	res := w.process(withTrace(ctx, tr), logger, issue)
	tr.finishIssue(res)
	return res
}

// process is the body of run: it works on issue until the worker reaches a
// terminal result.
func (w *issueWorker) process(ctx context.Context, logger *slog.Logger, issue github.Issue) factory.WorkResult {
	tr := traceFrom(ctx)
	if ctx.Err() != nil {
		return factory.WorkCanceled
	}

	prompt, err := buildPrompt(w.cfg, w.repoRoot, &issue)
	if err != nil {
		logger.Error("failed to build prompt", "err", err)
		return factory.WorkFailed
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
		return factory.WorkFailed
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
		if result, done := reviewWorkResult(loop, loop.run(ctx), prURL, logger); done {
			return result
		}
	}

	endWait := tr.waitMerge()
	outcome := w.newMonitor(&issue, prompt, dir, branch, prURL, repairer, logger).run(ctx)
	endWait(outcome.String())
	logger.Info("PR wait completed", "pr_url", prURL, "outcome", outcome)
	switch outcome {
	case monitorMerged:
		return factory.WorkMerged
	case monitorHandoff:
		return factory.WorkHandoff
	case monitorEscalated:
		return factory.WorkEscalated
	case monitorCanceled:
		return factory.WorkCanceled
	}
	return factory.WorkFailed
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
// every outcome maps to a factory.WorkResult. stop reports that the worker is finished
// with the returned result.
func (w *issueWorker) publishIssue(ctx context.Context, logger *slog.Logger, issue *github.Issue, prompt, dir string,
	coder *runner.SubprocessCoder, resp *runner.CoderResult,
) (pub issuePublication, result factory.WorkResult, stop bool) {
	tr := traceFrom(ctx)
	prURL := deref(resp.PRUrl)
	branch := deref(resp.Branch)

	// Verify the actual checkout, origin and any coder-supplied PR before
	// any GitHub write. The verified branch replaces the reported one, so an
	// omitted branch is carried consistently into publication and fixes.
	if ctx.Err() != nil {
		logger.Info("shutdown requested; skipping publication")
		return pub, factory.WorkCanceled, true
	}
	tr.stage(store.StagePublishingPR)
	draft := reviewEnabled(w.cfg)
	checkout, supplied, err := runner.VerifyPublication(ctx, runner.PublicationRequest{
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
		return pub, factory.WorkFailed, true
	case errors.Is(published.err, errPRWatched):
		logger.Error("cannot acquire published PR for monitoring", "pr_url", published.url)
		return pub, factory.WorkFailed, true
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
func (w *issueWorker) issueGateResult(ctx context.Context, logger *slog.Logger, published publication, repairer *conflictRepairer, reportedPR string) factory.WorkResult {
	switch published.gate {
	case gateCanceled:
		logger.Info("shutdown requested; skipping publication")
		return factory.WorkCanceled
	case gatePaused:
		// A provider quota stopped the repair without waiting (--once). Nothing
		// was reported; a supplied PR keeps claiming the issue.
		logger.Warn("conflict repair stopped by provider quota; withholding publication", "pr_url", reportedPR)
		if published.supplied {
			return factory.WorkEscalated
		}
		return factory.WorkFailed
	case gateHeadUnconfirmed, gateBlocked:
		return factory.WorkEscalated
	case gateEnded:
		logger.Info("supplied PR reached a terminal state; stopping", "pr_url", published.url, "outcome", repairer.ended)
		if repairer.ended == monitorMerged {
			return factory.WorkMerged
		}
		return factory.WorkFailed
	}
	if published.supplied {
		report := newConflictReporter(logger, prWrites{snapshot: repairer.snapshot, comment: runner.CommentPR, addLabel: runner.AddPRLabelIf})
		report(ctx, repairer.publication(), repairer.expectedHead, repairer.failure)
		return factory.WorkEscalated
	}
	logger.Error("withholding publication: branch does not merge cleanly with main", "reason", repairer.failure)
	return factory.WorkFailed
}

// workError classifies the operation's own error so cleanup and later
// cancellation cannot change an attempt's outcome.
func workError(logger *slog.Logger, message string, err error, attrs ...any) factory.WorkResult {
	if errors.Is(err, context.Canceled) {
		logger.Info("worker stopped by shutdown", append(attrs, "operation", message, "err", err)...)
		return factory.WorkCanceled
	}
	logger.Error(message, append(attrs, "err", err)...)
	return factory.WorkFailed
}

// reviewWorkResult maps the outcome of the Draft review loop to the worker
// result. It reports done=false only for reviewApproved, after which the
// worker waits for the merge.
func reviewWorkResult(loop *reviewLoop, outcome reviewOutcome, prURL string, logger *slog.Logger) (factory.WorkResult, bool) {
	switch outcome {
	case reviewApproved:
		return 0, false
	case reviewMerged:
		logger.Info("PR merged during automated review", "pr_url", prURL)
		return factory.WorkMerged, true
	case reviewClosed:
		// Like a PR closed while waiting for merge: the issue is free
		// again and is retried after the failure cooldown.
		logger.Warn("PR closed without merge during automated review", "pr_url", prURL)
		return factory.WorkFailed, true
	case reviewPaused:
		// A provider quota stopped the review without waiting (--once).
		// Nothing was reported and the open Draft PR still claims the
		// issue, so release the slot without a failure cooldown; --once
		// still reports it as a failure.
		logger.Warn("review stopped by provider quota; leaving Draft PR for a later run; releasing slot", "pr_url", prURL)
		return factory.WorkEscalated, true
	case reviewEscalated:
		// The open Draft PR claims the issue, so it is not picked up
		// again; release the slot without a failure cooldown.
		if loop.handedOff() {
			logger.Info("review round limit reached; handed off to human; releasing slot", "pr_url", prURL)
			return factory.WorkHandoff, true
		}
		logger.Warn("review stopped after a technical failure; releasing slot",
			"pr_url", prURL, "reason", loop.escalation)
		return factory.WorkEscalated, true
	case reviewCanceled:
		logger.Info("shutdown requested; review loop stopped", "pr_url", prURL)
		return factory.WorkCanceled, true
	}
	logger.Error("unknown review outcome", "pr_url", prURL, "outcome", outcome)
	return factory.WorkFailed, true
}

// newRepairer returns the conflict repairer for the issue branch in dir. Its
// repair budget is shared by publication, review and merge waiting.
func (w *issueWorker) newRepairer(issue *github.Issue, workflowPrompt, dir, branch string, logger *slog.Logger) *conflictRepairer {
	subject := fmt.Sprintf("issue #%d: %s", issue.Number, issue.Title)
	r := newHostRepairer(w.cfg.Repo, dir, branch, subject, workflowPrompt, logger, func(attempt int) runner.Coder {
		return w.gate.gateCoder(w.newCoder(fmt.Sprintf("issue-%d-conflict-%d", issue.Number, attempt), logger), roleConflict)
	})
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
	report := newConflictReporter(logger, prWrites{snapshot: repairer.snapshot, comment: runner.CommentPR, addLabel: runner.AddPRLabelIf})
	return &mergeMonitor{
		repo:   repo,
		prURL:  prURL,
		branch: branch,
		poll:   w.poll,
		logger: logger,
		state:  repairer.prRepairState,
		checkoutHead: func(ctx context.Context) (string, error) {
			co, err := runner.VerifyCheckout(ctx, dir, repo, branch)
			return co.HeadSHA, err
		},
		snapshot:   runner.FetchPRSnapshot,
		branchHead: fetchBranchHead,
		onConflict: func(ctx context.Context, _ runner.PRSnapshot) conflictAction {
			action := resolvePublishedConflict(ctx, logger, repairer, reviewEnabled(w.cfg), runner.DraftPR,
				func() *reviewLoop { return w.newReviewLoop(issue, workflowPrompt, dir, branch, prURL, logger) })
			// After a repair the run goes back to waiting for the merge. A
			// stop or shutdown keeps the last active stage for the run's
			// terminal record.
			if !action.stop && ctx.Err() == nil {
				traceFrom(ctx).stage(store.StageWaitingMerge)
			}
			return action
		},
		report: func(ctx context.Context, head string, reason escalationReason) bool {
			if repairer.externalHead != "" {
				_, number, _ := runner.ParsePRURL(prURL)
				return reportExternalConflict(ctx, logger, repo, prURL, number, branch, head, nil)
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
// or nil when no reviewer is configured (the PR then goes straight to
// WaitForMerge).
func (w *issueWorker) newReviewLoop(issue *github.Issue, workflowPrompt, dir, branch, prURL string, logger *slog.Logger) *reviewLoop {
	if !reviewEnabled(w.cfg) {
		return nil
	}
	rc := w.cfg.Reviewer
	loop := &reviewLoop{
		repo:           w.cfg.Repo,
		repoRoot:       w.repoRoot,
		reviewerCfg:    rc,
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
			return w.gate.gateCoder(w.newCoder(fmt.Sprintf("issue-%d-review-fix-%d", issue.Number, round), logger), roleFix)
		},
		comment:  runner.CommentPR,
		ready:    runner.ReadyPR,
		addLabel: runner.AddPRLabelIf,
		push:     runner.PushBranch,
		checkoutHead: func(ctx context.Context, repo, workDir, branch string) (string, error) {
			co, err := runner.VerifyCheckout(ctx, workDir, repo, branch)
			return co.HeadSHA, err
		},
		coderProvider: w.cfg.Coder.ResolvedCoder().Provider,
		snapshot:      runner.FetchPRSnapshot,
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

// telemetryCloseTimeout bounds how long shutdown waits for the telemetry
// writer to drain and publish the stopped snapshot.
const telemetryCloseTimeout = 10 * time.Second

// startTelemetry opens the repository's telemetry history, flags runs left
// unfinished by a previous process as interrupted and starts the single
// writer, which publishes its first snapshot before returning and refreshes
// state.json on its own timer. Any failure is logged and returns nil: the
// factory then runs without telemetry. The writer keeps the offline
// dashboard.html current; a non-empty uiAddr also serves the live dashboard
// on exactly that address, and no port is opened otherwise. A failed bind
// only logs an error. newTicker, when set, replaces the real heartbeat
// ticker.
func startTelemetry(logger *slog.Logger, stateRoot func() (string, error), owner, repo string, slots int, uiAddr string, now func() time.Time, newTicker func(time.Duration) store.Ticker) *telemetry {
	root, err := stateRoot()
	if err != nil {
		logger.Warn("telemetry disabled: cannot resolve state directory", "err", err)
		return nil
	}
	st, err := store.Open(root, owner, repo)
	if err != nil {
		logger.Warn("telemetry disabled: cannot open history", "repo", owner+"/"+repo, "err", err)
		return nil
	}
	rec, err := st.Recover(now().UTC())
	if err != nil {
		logger.Warn("telemetry disabled: cannot read history", "dir", st.Dir(), "err", err)
		return nil
	}
	for _, werr := range rec.Warnings {
		logger.Warn("telemetry history problem", "err", werr)
	}
	if len(rec.Interrupted) > 0 {
		logger.Info("recovered interrupted runs from a previous process", "count", len(rec.Interrupted), "runs", rec.Interrupted)
	}
	repository := strings.ToLower(owner) + "/" + strings.ToLower(repo)
	dash := newDashboardFeed(logger, dashboard.Path(st.Dir()), repository, slots)
	boundAddr := ""
	if uiAddr != "" {
		boundAddr = dash.listen(uiAddr, repository, slots)
	}
	w, err := store.NewWriter(st, rec, store.WriterOptions{
		Repository:    repository,
		Slots:         slots,
		DashboardAddr: boundAddr,
		Now:           now,
		NewTicker:     newTicker,
		Warn:          func(err error) { logger.Warn("telemetry", "err", err) },
		OnSnapshot:    dash.publish,
	})
	if err != nil {
		dash.shutdown(dashboardShutdownTimeout)
		logger.Warn("telemetry disabled: cannot start writer", "dir", st.Dir(), "err", err)
		return nil
	}
	logger.Debug("telemetry started", "dir", st.Dir())
	t := newTelemetry(w, logger)
	t.dash = dash
	return t
}
