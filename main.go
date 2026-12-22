// dumb-factory: a terminal agent that finds unblocked GitHub issues,
// runs a coder (e.g. claude) on each one, then waits for the PR to merge.
//
// Wiring, signal handling, telemetry startup, final output and exit codes
// live here. The scheduler is internal/factory, issue delivery is
// internal/delivery and idle-time Feature and Milestone closure is
// internal/release; other domain logic is in internal/: config, git, github,
// runner.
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
	"strings"
	"syscall"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/dashboard"
	"dumb-factory/internal/delivery"
	"dumb-factory/internal/factory"
	"dumb-factory/internal/git"
	"dumb-factory/internal/github"
	"dumb-factory/internal/release"
	"dumb-factory/internal/store"
)

func main() {
	if code, hook := git.RunPreservedPushHook(); hook {
		os.Exit(code)
	}
	os.Exit(run())
}

func verificationCanceled(err, parentErr error) bool {
	return errors.Is(err, context.Canceled) && errors.Is(parentErr, context.Canceled)
}

// run wires configuration, the worktree manager and the worker pool, and
// returns the process exit code. Keeping it separate from main lets deferred
// cleanup (worktree manager Close, signal stop) run before os.Exit.
func run() int {
	if len(os.Args) > 1 && os.Args[1] == "mcp" {
		return runMCP(os.Args[2:], os.Stdin, os.Stdout, os.Stderr)
	}

	configFlag := flag.String("config", config.DefaultConfigPath, "path to config file")
	debugFlag := flag.Bool("debug", false, "enable debug logging")
	onceFlag := flag.Bool("once", false, "process a single batch of up to slots workable issues and exit")
	slotsFlag := flag.Int("slots", 0, "number of concurrent worker slots (overrides config slots; must be >= 1)")
	uiFlag := flag.String("ui", "", "serve the live dashboard on this host:port, e.g. 127.0.0.1:8080 (default: no port is opened)")
	flag.Usage = func() {
		_, _ = fmt.Fprintf(flag.CommandLine.Output(), "Usage of %s:\n", os.Args[0])
		flag.PrintDefaults()
		_, _ = fmt.Fprintln(flag.CommandLine.Output(), "  resume --pr <number> [--config <path>] [--debug]")
	}
	flag.Parse()
	if args := flag.Args(); len(args) > 0 {
		if args[0] == "resume" {
			return runResumeCLI(args[1:], *configFlag, *debugFlag)
		}
		_, _ = fmt.Fprintf(flag.CommandLine.Output(), "unknown command or unexpected argument %+q\n", args[0])
		flag.Usage()
		return exitUsage
	}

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

	// Release ownership after telemetry and worktree cleanup. A telemetry
	// writer that did not stop within its close timeout keeps the lock until
	// it has (see releaseOwnership).
	var pending *store.Writer
	ownership, code := acquireOwnership(logger, os.Stderr, time.Now, store.StateRoot, owner, repo)
	if ownership == nil {
		return code
	}
	defer func() { releaseOwnership(logger, ownership, pending) }()

	repoRoot, err := git.VerifyRepository(ctx, "", cfg.Repo)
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
	defer func() { pending = tele.close(telemetryCloseTimeout) }()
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

	// Interim review records live under the repository lock held here, so
	// they are opened only while the review is enabled and never outlive it.
	var reviewRecords *store.ReviewRecords
	if cfg.Reviewer.Enabled() {
		reviewRecords = openReviewRecords(logger, ownership)
	}

	d := delivery.New(delivery.Options{
		Config:        cfg,
		Owner:         owner,
		Repo:          repo,
		RepoRoot:      repoRoot,
		LogDir:        logDir,
		Poll:          poll,
		Slots:         slots,
		Once:          *onceFlag,
		Worktrees:     wm,
		Logger:        logger,
		Telemetry:     tele.recorder(),
		ReviewRecords: reviewRecords,
	})

	merged := make(map[int]int)
	p := &factory.Pool{
		HoldFailedIssues: cfg.HoldFailedIssues,
		Merged:           merged,
		Slots:            slots,
		Poll:             poll,
		Once:             *onceFlag,
		Logger:           logger,
		FetchClaims: func(ctx context.Context) (map[int]string, error) {
			return github.OpenPRClaimedIssues(ctx, owner, repo)
		},
		FetchIssues: func(ctx context.Context, exclude map[int]bool, limit int) ([]github.Issue, error) {
			client := github.NewClient(nil)
			required, err := client.PublicApprovalRequired(ctx, owner, repo)
			if err != nil {
				return nil, err
			}
			var approve func(context.Context, github.Issue) error
			if required {
				approve = func(ctx context.Context, issue github.Issue) error {
					return client.AuthorizeLaunch(ctx, owner, repo, issue)
				}
			}
			return factory.SelectIssues(ctx, factory.GitHubIssues{Owner: owner, Repo: repo}, factory.SelectOptions{
				Repo:          owner + "/" + repo,
				RequiredLabel: cfg.IssueLabel,
				Approve:       approve,
				Merged:        merged,
				Logger:        logger,
				Exclude:       exclude,
			}, limit)
		},
		Work: func(ctx context.Context, slot int, issue github.Issue) factory.WorkResult {
			return workResult(d.RunIssue(ctx, slot, issue))
		},
		Gate: d,
	}
	if !*onceFlag {
		p.Resume = resumeOptions(ownership, d, logger)
	}
	idle := []func(context.Context) factory.IdleResult{
		func(ctx context.Context) factory.IdleResult { return idleResult(d.ReconcileIdle(ctx)) },
	}
	rel := release.New(release.Options{
		Config:    cfg,
		Owner:     owner,
		Repo:      repo,
		RepoRoot:  repoRoot,
		Worktrees: wm,
		Poll:      poll,
		Logger:    logger,
		Delivery:  d,
		Telemetry: tele.recorder(),
	})
	if rel.Enabled() {
		idle = append(idle, func(ctx context.Context) factory.IdleResult { return releaseIdleResult(rel.Reconcile(ctx)) })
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
	// operational failure, or a resume completed or was accepted by the owner.
	exitOK = 0
	// exitFailure: startup failed (config, setup, repository format, repository
	// lock, checkout identity, runtime directory) or a --once batch had an
	// operational failure, or a resume failed, was refused or was unconfirmed.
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

// telemetryCloseTimeout bounds how long shutdown waits for the telemetry
// writer to drain and publish the stopped snapshot. Past it, shutdown goes on
// and a background waiter keeps the repository lock until the writer ends.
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
	return &telemetry{
		rec:    delivery.NewTelemetry(w, logger, dash.observePause),
		w:      w,
		logger: logger,
		dash:   dash,
	}
}

// telemetry is the process-wide telemetry started by startTelemetry: the
// single writer, the dashboard feed and the run recorder handed to delivery.
// Every method is safe on a nil *telemetry, which stands for a factory
// running without telemetry.
type telemetry struct {
	rec    *delivery.Telemetry
	w      *store.Writer
	logger *slog.Logger
	// dash feeds the offline and live dashboards.
	dash *dashboardFeed
}

// recorder returns the run recorder for delivery; nil disables recording.
func (t *telemetry) recorder() *delivery.Telemetry {
	if t == nil {
		return nil
	}
	return t.rec
}

// close stops the live dashboard server, then drains pending updates and
// publishes the stopped snapshot, which also becomes the final offline
// dashboard. It waits at most timeout for the writer, so shutdown stays
// bounded. When the writer has not finished by then, close logs a warning and
// returns it still draining; the caller must pass it to releaseOwnership,
// because releasing the repository lock now would let another factory write
// the same history. It returns nil when the writer stopped or there is no
// telemetry.
func (t *telemetry) close(timeout time.Duration) *store.Writer {
	if t == nil {
		return nil
	}
	t.dash.shutdown(dashboardShutdownTimeout)
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	if err := t.w.Close(ctx); err != nil {
		t.logger.Warn("telemetry did not drain before shutdown", "timeout", timeout.String(), "err", err)
		return t.w
	}
	return nil
}

// releaseOwnership gives up the repository lock only once the telemetry writer
// has stopped. Callers run it after the worktree cleanup. Normally pending is
// nil and the lock is released synchronously. Otherwise telemetry.close timed
// out and writes continue, so a single waiter repeats the idempotent Close
// without a deadline and holds the lock until it returns. Shutdown stays
// bounded, and a long-lived process cannot unlock early. When the process
// exits instead, the OS releases the lock.
func releaseOwnership(logger *slog.Logger, lock *store.RepoLock, pending *store.Writer) {
	if pending == nil {
		releaseLock(logger, lock)
		return
	}
	logger.Warn("repository lock stays held until the telemetry writer finishes", "lock", lock.Path())
	go func() {
		// Close with a background context returns only after the writer ends.
		_ = pending.Close(context.Background())
		releaseLock(logger, lock)
	}()
}

// releaseLock releases lock and logs a failure.
func releaseLock(logger *slog.Logger, lock *store.RepoLock) {
	if err := lock.Release(); err != nil {
		logger.Warn("failed to release repository lock", "lock", lock.Path(), "err", err)
	}
}
