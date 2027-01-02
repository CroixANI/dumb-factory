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
	"dumb-factory/internal/repoid"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/shutdown"
	"dumb-factory/internal/store"
	"dumb-factory/internal/toolversion"
)

func main() {
	if code, hook := git.RunPreservedPushHook(); hook {
		os.Exit(code)
	}
	os.Exit(run())
}

const (
	shutdownRequestedMessage = "shutdown requested; running agent turns finish and deliver their results; send the signal again to stop them now"
	shutdownForcedMessage    = "second shutdown signal; stopping running agents"
)

func signalShutdown(logger *slog.Logger) (*shutdown.Controller, func()) {
	signals := make(chan os.Signal, 2)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	c := shutdown.New(context.Background())
	done := make(chan struct{})
	go forwardSignals(c, logger, signals, done)
	return c, func() {
		signal.Stop(signals)
		close(done)
	}
}

func forwardSignals(c *shutdown.Controller, logger *slog.Logger, signals <-chan os.Signal, done <-chan struct{}) {
	for {
		select {
		case <-done:
			return
		case sig := <-signals:
			if c.Stop() {
				logger.Warn(shutdownRequestedMessage, "signal", sig.String())
				continue
			}
			logger.Warn(shutdownForcedMessage, "signal", sig.String())
			c.Force()
		}
	}
}

func verificationCanceled(err, parentErr error) bool {
	return errors.Is(err, context.Canceled) && errors.Is(parentErr, context.Canceled)
}

func run() int {
	return runWithIntervals(cliIntervals{})
}

type cliIntervals struct {
	minPRPoll, hub, control time.Duration
}

func runWithIntervals(intervals cliIntervals) int {
	if len(os.Args) > 1 && os.Args[1] == "mcp" {
		return runMCP(os.Args[2:], os.Stdin, os.Stdout, os.Stderr)
	}

	configFlag := flag.String("config", config.DefaultConfigPath, "path to config file")
	debugFlag := flag.Bool("debug", false, "enable debug logging")
	onceFlag := flag.Bool("once", false, "process a single batch of up to slots workable issues and exit")
	slotsFlag := flag.Int("slots", 0, fmt.Sprintf("number of concurrent worker slots (1 to %d, overrides config slots)", config.MaxSlots))
	uiFlag := flag.String("ui", "", "serve the live dashboard on this host:port, e.g. 127.0.0.1:8080 (default: no port is opened)")
	flag.Usage = func() {
		_, _ = fmt.Fprintf(flag.CommandLine.Output(), "Usage of %s:\n", os.Args[0])
		flag.PrintDefaults()
		_, _ = fmt.Fprintln(flag.CommandLine.Output(), "  resume --pr <number> [--config <path>] [--debug]")
		_, _ = fmt.Fprintln(flag.CommandLine.Output(), "  "+archiveUsage)
		_, _ = fmt.Fprintln(flag.CommandLine.Output(), "  "+hubUsage)
		_, _ = fmt.Fprintln(flag.CommandLine.Output(), "  "+agentsUsage)
		_, _ = fmt.Fprintln(flag.CommandLine.Output(), "  "+switchUsage)
		_, _ = fmt.Fprintln(flag.CommandLine.Output(), "  "+reloadUsage)
		_, _ = fmt.Fprintln(flag.CommandLine.Output(), "  "+sessionUsage)
	}
	flag.Parse()
	if args := flag.Args(); len(args) > 0 {
		switch args[0] {
		case "resume":
			return runResumeCLI(args[1:], *configFlag, *debugFlag)
		case "archive":
			return runArchiveCLI(args[1:], *configFlag, *debugFlag)
		case "hub":
			return runHubCLI(args[1:], intervals.hub)
		case sessionCommand:
			return runSessionCLI(args[1:])
		case agentsCommand, store.ControlSwitch, store.ControlReload:
			return runControlCLI(args[0], args[1:])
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
	if slotsSet {
		if err := config.ValidateSlots(*slotsFlag); err != nil {
			logger.Error("invalid --slots value", "err", err)
			return exitUsage
		}
	}

	if uiSet {
		if err := validateUIAddr(*uiFlag); err != nil {
			logger.Error("invalid --ui value", "err", err)
			return exitUsage
		}
	}

	controller, stopSignals := signalShutdown(logger)
	defer stopSignals()
	ctx, sched := controller.Execution(), controller.Scheduling()

	cfgPath := config.ExpandHome(*configFlag)
	startupPath, err := absoluteStartupPath(cfgPath)
	if err != nil {
		logger.Error("failed to resolve config path", "path", cfgPath, "err", err)
		return exitFailure
	}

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
		logger.Error("invalid slot count in config", "path", cfgPath, "err", err)
		return exitFailure
	}

	poll, err := cfg.PollDuration()
	if err != nil {
		logger.Error("invalid poll interval", "err", err)
		return exitFailure
	}

	owner, repo, bothPresent := repoid.Split(cfg.Repo)
	if !bothPresent {
		logger.Error("invalid repo format; expected owner/repo", "repo", cfg.Repo)
		return exitFailure
	}

	var res factory.Result
	defer func() {
		if res.Report != nil {
			logOnceReport(logger, res.Report)
		}
	}()

	var pending *store.Writer
	ownership, code := acquireOwnership(logger, os.Stderr, time.Now, store.StateRoot, owner, repo)
	if ownership == nil {
		return code
	}
	defer func() { releaseOwnership(ctx, logger, ownership, pending, telemetryExitTimeout) }()

	repoRoot, err := git.VerifyRepository(sched, "", cfg.Repo)
	if err != nil {
		if verificationCanceled(err, sched.Err()) {
			logger.Info("shutdown requested during repository verification")
			return stoppedExitCode(ctx)
		}
		logger.Error("failed to verify local checkout", "repo", cfg.Repo, "err", err)
		return exitFailure
	}
	if err := verifyCommandSource(sched, repoRoot, cfgPath, cfg); err != nil {
		logger.Error("refusing configuration", "path", cfgPath, "err", err)
		return exitFailure
	}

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

	versions := readToolVersions(sched, cfg, toolversion.DefaultTimeout)
	tele := startTelemetry(logger, store.StateRoot, owner, repo, repoRoot, slots, !*onceFlag, cfg, versions, *uiFlag, time.Now, nil)
	defer func() { pending = tele.close(telemetryCloseTimeout) }()
	defer tele.drainOnShutdown(ctx)()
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
		"max_open_issue_prs", cfg.MaxOpenIssuePRs,
		"coder_timeout", cfg.EffectiveCoderTimeout().String(),
		"ui", *uiFlag,
		"once", *onceFlag,
		"auto_close_features", cfg.AutoCloseFeatures,
		"auto_close_milestone", cfg.AutoCloseMilestone,
		"auto_archive_openspec", cfg.AutoArchiveOpenSpec,
		"archive_skill", cfg.ArchiveSkill,
		"compare_archive_plans", cfg.CompareArchivePlans,
		"debug", *debugFlag,
		toolVersionsAttr(versions),
	)
	if cfg.Reviewer.Enabled() {
		reviewer := cfg.Reviewer.ResolvedReviewer()
		logger.Info("automated PR review enabled",
			"reviewer", reviewer.Binary,
			"reviewer_provider", reviewer.Provider,
			"reviewer_model", reviewer.Model,
			"reviewer_effort", reviewer.Effort,
			"review_skill", cfg.Reviewer.Skill,
			"max_rounds", cfg.Reviewer.EffectiveMaxRounds(),
		)
	}
	logWorkerBindings(logger, cfg)
	logRepositoryChecks(logger, cfg)

	records := openReviewRecords(logger, ownership)
	reviewRecords := records
	if !cfg.Reviewer.Enabled() {
		reviewRecords = nil
	}

	var live *config.LiveAgents
	if !*onceFlag {
		live = config.NewLiveAgents(cfg)
		tele.follow(live)
	}
	d := delivery.New(delivery.Options{
		Config:        cfg,
		Owner:         owner,
		Repo:          repo,
		RepoRoot:      repoRoot,
		LogDir:        logDir,
		Poll:          poll,
		MinPRPoll:     intervals.minPRPoll,
		Slots:         slots,
		Once:          *onceFlag,
		Worktrees:     wm,
		Logger:        logger,
		Telemetry:     tele.recorder(),
		ReviewRecords: reviewRecords,
		Agents:        live,
	})

	ownerPRs := tele.ownerPRs(cfg, records, d)
	merged := make(map[int]int)
	p := &factory.Pool{
		HoldFailedIssues: cfg.HoldFailedIssues,
		MaxOpenIssuePRs:  cfg.MaxOpenIssuePRs,
		RecoverReady:     d.RecoverReady,
		UpdateArchives:   d.UpdateArchives,
		Merged:           merged,
		Slots:            slots,
		Poll:             poll,
		Once:             *onceFlag,
		Logger:           logger,
		FetchClaims:      ownerPRs.Claims,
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
				CoderLabels:   coderLabelCheck(cfg, live),
				CoderReady:    d.CoderReady,
				Merged:        merged,
				Logger:        logger,
				Exclude:       exclude,
			}, limit)
		},
		Work: func(ctx context.Context, slot int, issue github.Issue, published func(string)) factory.WorkResult {
			defer ownerPRs.Invalidate()
			return workResult(d.RunIssue(ctx, slot, issue, published))
		},
		Gate: d,
	}
	if !*onceFlag {
		p.Resume = resumeOptions(ownership, d, logger)
	}
	p.SettleOutcomes = tele.outcomeSettler(cfg.Repo, cfg.HumanReviewLogins, tele.publicationCollector(owner, repo))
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
	if !*onceFlag {
		defer tele.collectLimits(sched, cfg, repoRoot, runner.SystemClock{})()
		defer startAgentControl(sched, ownership, &agentControl{
			interval: intervals.control,
			startup:  cfg,
			live:     live,
			load:     startupFile{path: startupPath, repoRoot: repoRoot, slotsFlag: *slotsFlag, slotsSet: slotsSet}.load,
			logger:   logger,
		})()
	}
	stopOwnerPRs := ownerPRs.Start(ctx)
	res = runPool(ctx, p, tele)
	stopOwnerPRs()
	ownerPRs.Final(ctx)
	res = withForcedStop(ctx, res)
	if res.Report == nil {
		logger.Info("shutting down")
	}
	return exitCode(res)
}

func runPool(ctx context.Context, p *factory.Pool, tele *telemetry) factory.Result {
	if !p.Once && tele != nil {
		p.OnSlotQuarantine = tele.w.StopSlotDispatch
		p.OnFreeSlotReason = tele.w.SetFreeSlotReason
	}
	return p.Run(ctx)
}

func withForcedStop(ctx context.Context, res factory.Result) factory.Result {
	if !shutdown.Forced(ctx) {
		return res
	}
	res.Failed = true
	if res.Report != nil {
		res.Report.Shutdown = factory.ShutdownForced
	}
	return res
}

const (
	exitOK      = 0
	exitFailure = 1
	exitUsage   = 2
)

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

func logWorkerBindings(logger *slog.Logger, cfg *config.Config) {
	for _, worker := range cfg.Workers() {
		logger.Info("worker binding",
			"role", string(worker.Role),
			"provider", worker.Agent.Provider,
			"binary", worker.Agent.Binary,
			"model", worker.Agent.Model,
			"effort", worker.Agent.Effort,
			"skill", worker.Skill.Name,
			"skill_path", worker.Skill.Path,
			"read_only", worker.ReadOnly(),
		)
	}
}

func logRepositoryChecks(logger *slog.Logger, cfg *config.Config) {
	checks := cfg.Repository.DeclaredChecks()
	if len(checks) == 0 {
		logger.Warn("no repository checks declared; the Claude coder has no build commands")
		return
	}
	names := make([]string, 0, len(checks))
	for _, check := range checks {
		names = append(names, check.Name)
	}
	logger.Info("repository checks declared", "checks", names, "coder_programs", cfg.Repository.CheckPrograms())
}

func resolveSlots(flagValue int, flagSet bool, cfg *config.Config) (int, error) {
	slots := config.DefaultSlots
	if flagSet {
		slots = flagValue
	} else if cfg != nil {
		slots = cfg.EffectiveSlots()
	}
	if err := config.ValidateSlots(slots); err != nil {
		return 0, err
	}
	return slots, nil
}

const onceExitMessage = "completed single-batch run (--once); exiting"

func exitCode(r factory.Result) int {
	if r.Failed {
		return exitFailure
	}
	return exitOK
}

func stoppedExitCode(ctx context.Context) int {
	if shutdown.Forced(ctx) {
		return exitFailure
	}
	return exitOK
}

func shutdownLabel(state factory.ShutdownState) string {
	if state == "" {
		return string(factory.ShutdownNone)
	}
	return string(state)
}

func logOnceReport(logger *slog.Logger, r *factory.Report) {
	level, code := slog.LevelInfo, exitOK
	if r.AnyFailed() {
		level, code = slog.LevelError, exitFailure
	}
	logger.Log(context.Background(), level, onceExitMessage,
		"dispatched", r.Dispatched,
		"succeeded", r.Succeeded,
		"failed", r.Failed,
		"stopped", r.Stopped,
		"shutdown", shutdownLabel(r.Shutdown),
		"discovery_failed", r.DiscoveryFailed,
		"idle_failed", r.IdleFailed,
		"quota_exhausted", strings.Join(r.QuotaExhausted, ","),
		"exit_code", code,
	)
}

var (
	telemetryCloseTimeout = 10 * time.Second
	telemetryExitTimeout  = 5 * time.Second
)

const (
	telemetryLateMessage     = "telemetry finished during the final wait before exit"
	telemetryCutShortMessage = "telemetry was cut short: the process exits before the writer stored every update and the stopped state"
)

func startTelemetry(logger *slog.Logger, stateRoot func() (string, error), owner, repo, folder string, slots int, continuous bool, cfg *config.Config, tools []store.ToolVersion, uiAddr string, now func() time.Time, newTicker func(time.Duration) store.Ticker) *telemetry {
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
	displayName := owner + "/" + repo
	dash := newDashboardFeed(logger, dashboard.Path(st.Dir()), displayName, slots)
	agents := controlAgents(config.NewLiveAgents(cfg).Snapshot())
	boundAddr := ""
	if uiAddr != "" {
		boundAddr = dash.listen(uiAddr, displayName, slots, agents)
	}
	w, err := store.NewWriter(st, rec, store.WriterOptions{
		Repository:    strings.ToLower(displayName),
		Folder:        folder,
		Slots:         slots,
		Continuous:    continuous,
		Providers:     cfg.RoleProviders(),
		Agents:        &agents,
		DashboardAddr: boundAddr,
		ToolVersions:  tools,
		Now:           now,
		NewTicker:     newTicker,
		Warn:          func(err error) { logger.Warn("telemetry", "err", err) },
		OnSnapshot:    dash.publish,
		OnDrain:       func(r store.DrainReport) { logDrain(logger, r) },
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

type telemetry struct {
	rec    *delivery.Telemetry
	w      *store.Writer
	logger *slog.Logger
	dash   *dashboardFeed
}

func (t *telemetry) follow(live *config.LiveAgents) {
	if t == nil {
		return
	}
	live.Notify(func(snap config.AgentSnapshot) { t.w.SetAgents(controlAgents(snap)) })
}

func (t *telemetry) drainOnShutdown(ctx context.Context) func() {
	c := shutdown.From(ctx)
	if t == nil || c == nil {
		return func() {}
	}
	drain := func() { t.w.Drain() }
	unregister := c.OnStop(drain)
	stop := context.AfterFunc(c.Execution(), drain)
	return func() {
		unregister()
		stop()
	}
}

const (
	drainStartedMessage  = "shutdown drain started; waiting for running work to finish and deliver"
	drainSlotDoneMessage = "slot finished during shutdown"
)

func logDrain(logger *slog.Logger, r store.DrainReport) {
	running := describeSlots(r.Remaining)
	if r.Started {
		logger.Info(drainStartedMessage, "since", r.Since.Format(time.RFC3339), "busy_slots", len(r.Remaining), "running", running)
	}
	for _, s := range r.Finished {
		logger.Info(drainSlotDoneMessage, "slot", s.Slot, "finished", s.Describe(), "busy_slots", len(r.Remaining), "running", running)
	}
}

func describeSlots(slots []store.SlotState) string {
	if len(slots) == 0 {
		return "none"
	}
	described := make([]string, 0, len(slots))
	for _, s := range slots {
		described = append(described, s.Describe())
	}
	return strings.Join(described, "; ")
}

func (t *telemetry) recorder() *delivery.Telemetry {
	if t == nil {
		return nil
	}
	return t.rec
}

func (t *telemetry) outcomeSettler(repo string, humanReviewLogins []string, publications *release.PublicationCollector) func(context.Context) {
	if t == nil {
		return nil
	}
	budget := delivery.NewRequestBudget(0, 0)
	o := delivery.NewOutcomeReconciler(repo, t.w, github.FetchPRSnapshot, nil, t.logger).ShareBudget(budget)
	reviews := delivery.NewReviewCollector(repo, humanReviewLogins, t.w, github.FetchPRReviews, budget, nil, t.logger)
	return func(ctx context.Context) {
		o.Reconcile(ctx)
		reviews.Collect(ctx)
		refreshPublications(ctx, publications, t.logger)
	}
}

func (t *telemetry) ownerPRs(cfg *config.Config, records *store.ReviewRecords, d *delivery.Delivery) *delivery.OwnerPRCollector {
	owner, repo, _ := repoid.Split(cfg.Repo)
	opts := delivery.OwnerPROptions{
		Repo: cfg.Repo, Records: records, History: github.NewClient(nil).FetchPRHistory,
		List: func(ctx context.Context) (github.OpenPRList, error) { return github.OpenPRs(ctx, owner, repo) },
		Resume: func(ctx context.Context, target delivery.ResumeTarget) error {
			_, err := d.PrepareResume(ctx, target)
			return err
		},
	}
	if cfg.Reviewer.Enabled() {
		opts.MaxRounds = cfg.Reviewer.EffectiveMaxRounds()
	}
	if t != nil {
		opts.Ledger, opts.Logger, opts.Previous = t.w, t.logger, t.w.Snapshot().OwnerPRs
		opts.Working = func(prURL string) bool { return t.w.Snapshot().Working(prURL) }
	}
	return delivery.NewOwnerPRCollector(opts)
}

func (t *telemetry) publicationCollector(owner, repo string) *release.PublicationCollector {
	if t == nil {
		return nil
	}
	return release.NewPublicationCollector(release.PublicationOptions{Owner: owner, Repo: repo, Cache: t.w})
}

func refreshPublications(ctx context.Context, c *release.PublicationCollector, logger *slog.Logger) {
	if c == nil {
		return
	}
	if _, err := c.Refresh(ctx); err != nil && ctx.Err() == nil {
		logger.Debug("release outcome refresh incomplete", "err", err)
	}
}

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

func releaseOwnership(ctx context.Context, logger *slog.Logger, lock *store.RepoLock, pending *store.Writer, timeout time.Duration) {
	if pending == nil {
		releaseLock(logger, lock)
		return
	}
	wait, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if err := pending.Close(wait); err != nil {
		logger.Warn(telemetryCutShortMessage, "timeout", timeout.String(), "err", err)
		go releaseLockAfterWriter(logger, lock, pending)
		return
	}
	logger.Info(telemetryLateMessage)
	releaseLock(logger, lock)
}

func releaseLockAfterWriter(logger *slog.Logger, lock *store.RepoLock, pending *store.Writer) {
	_ = pending.Close(context.Background())
	releaseLock(logger, lock)
}

func releaseLock(logger *slog.Logger, lock *store.RepoLock) {
	if err := lock.Release(); err != nil {
		logger.Warn("failed to release repository lock", "lock", lock.Path(), "err", err)
	}
}
