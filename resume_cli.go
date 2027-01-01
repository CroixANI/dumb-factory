package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/delivery"
	"dumb-factory/internal/git"
	"dumb-factory/internal/github"
	"dumb-factory/internal/repoid"
	"dumb-factory/internal/shutdown"
	"dumb-factory/internal/store"
)

func runResumeCLI(args []string, cfgPath string, debug bool) int {
	var conflict string
	flag.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "once", "slots", "ui":
			conflict = f.Name
		}
	})
	flags := flag.NewFlagSet("resume", flag.ContinueOnError)
	flags.Usage = func() {
		_, _ = fmt.Fprintln(flags.Output(), "Usage: dumb-factory resume --pr <number> [--config <path>] [--debug]")
	}
	flags.StringVar(&cfgPath, "config", cfgPath, "path to config file")
	flags.BoolVar(&debug, "debug", debug, "enable debug logging")
	var pr int
	flags.Func("pr", "positive pull request number", func(value string) error {
		if pr != 0 {
			return errors.New("--pr must be supplied exactly once")
		}
		number, err := strconv.Atoi(value)
		if err != nil || number <= 0 || number > store.MaxReviewPR || value[0] == '+' {
			return fmt.Errorf("--pr must be a decimal integer from 1 to %d", store.MaxReviewPR)
		}
		pr = number
		return nil
	})
	if conflict != "" {
		_, _ = fmt.Fprintf(flags.Output(), "resume cannot be combined with --%s\n", conflict)
		flags.Usage()
		return exitUsage
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitOK
		}
		return exitUsage
	}
	if pr == 0 || flags.NArg() != 0 {
		flags.Usage()
		return exitUsage
	}

	level := slog.LevelInfo
	if debug {
		level = slog.LevelDebug
	}
	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: level}))
	slog.SetDefault(logger)
	controller, stopSignals := signalShutdown(logger)
	defer stopSignals()

	report := resumeReport{pr: pr, head: "unknown", disposition: "failed"}
	err := runResumeCommand(controller.Execution(), logger, config.ExpandHome(cfgPath), &report)
	if errors.Is(err, context.Canceled) && report.disposition == "failed" && report.requestID == "" {
		report.disposition = "canceled"
	}
	report.markStopped(controller.Execution(), err)
	return report.log(logger, err)
}

func (r *resumeReport) markStopped(ctx context.Context, err error) {
	if err == nil || r.disposition != "canceled" || !shutdown.SchedulingStopped(ctx) || shutdown.Forced(ctx) {
		return
	}
	r.disposition = "stopped"
}

func schedulingContext(ctx context.Context) context.Context {
	if c := shutdown.From(ctx); c != nil {
		return c.Scheduling()
	}
	return ctx
}

type resumeReport struct {
	pr          int
	head        string
	disposition string
	requestID   string
	reason      store.ResumeReason
}

func (r *resumeReport) log(logger *slog.Logger, err error) int {
	attrs := []any{"pr", r.pr, "expected_sha", r.head, "disposition", r.disposition}
	if r.requestID != "" {
		attrs = append(attrs, "request_id", r.requestID)
	}
	if err != nil {
		message := "PR resume"
		if r.disposition == "ready-cleanup-failed" {
			message = "PR resume reached verified Ready. Local worktree cleanup failed. Do not retry resume."
		}
		logger.Error(message, append(attrs, "err", err)...)
		return exitFailure
	}
	switch r.disposition {
	case string(store.ResumeAccepted):
		logger.Info("PR resume accepted by running scheduler", attrs...)
		return exitOK
	case "completed":
		logger.Info("PR resume completed through verified Ready", attrs...)
		return exitOK
	default:
		if r.reason.Code != "" {
			attrs = append(attrs, "reason", r.reason.Code, "detail", r.reason.Detail)
		}
		logger.Warn("PR resume admission declined", attrs...)
		return exitFailure
	}
}

func runResumeCommand(ctx context.Context, logger *slog.Logger, cfgPath string, report *resumeReport) error {
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return fmt.Errorf("load config %s: %w", cfgPath, err)
	}
	if cfg == nil {
		return fmt.Errorf("no configuration at %s; resume requires an existing configuration", cfgPath)
	}
	poll, err := cfg.PollDuration()
	if err != nil {
		return err
	}
	owner, repo, _ := repoid.Split(cfg.Repo)
	root, err := store.StateRoot()
	if err != nil {
		return fmt.Errorf("resolve state directory for repository lock: %w", err)
	}
	lock, err := store.AcquireRepoLock(root, owner, repo)
	if err != nil && !errors.Is(err, store.ErrRepoLocked) {
		return fmt.Errorf("acquire repository lock for %s: %w", cfg.Repo, err)
	}
	var pending *store.Writer
	if lock != nil {
		defer func() { releaseOwnership(ctx, logger, lock, pending, telemetryExitTimeout) }()
	}

	sched := schedulingContext(ctx)
	repoRoot, err := git.VerifyRepository(sched, "", cfg.Repo)
	if err != nil {
		return fmt.Errorf("verify local checkout: %w", err)
	}
	if err := verifyCommandSource(sched, repoRoot, cfgPath, cfg); err != nil {
		return err
	}
	url := fmt.Sprintf("https://github.com/%s/pull/%d", cfg.Repo, report.pr)
	snap, err := github.FetchPRSnapshot(sched, cfg.Repo, url)
	if err != nil {
		return fmt.Errorf("observe PR head: %w", err)
	}
	if !snap.URLVerified || !git.IsCommitID(snap.HeadSHA) {
		return errors.New("observe PR head: GitHub did not return the requested PR identity and a full commit SHA")
	}
	report.head = snap.HeadSHA
	if lock == nil {
		return dispatchResume(sched, root, owner, repo, report)
	}
	if !cfg.Reviewer.Enabled() {
		report.disposition = "refused"
		return errors.New("no reviewer is configured for foreground resume")
	}

	pending, err = runStandaloneResume(ctx, logger, cfg, poll, lock, root, repoRoot, owner, repo, report)
	return err
}

func dispatchResume(ctx context.Context, root, owner, repo string, report *resumeReport) error {
	ticket, err := store.SubmitResume(ctx, root, owner, repo, report.pr, report.head)
	if err != nil {
		if errors.Is(err, store.ErrResumeUnavailable) {
			report.disposition = "refused"
		}
		return fmt.Errorf("submit resume request: %w", err)
	}
	report.requestID = ticket.Request().ID
	disposition, err := ticket.Wait(ctx)
	if err != nil {
		report.disposition = "unconfirmed"
		return fmt.Errorf("%w; the scheduler may already have reserved a worker", err)
	}
	report.disposition, report.reason = string(disposition), ticket.Reason()
	return nil
}

func runStandaloneResume(ctx context.Context, logger *slog.Logger, cfg *config.Config, poll time.Duration,
	lock *store.RepoLock, root, repoRoot, owner, repo string, report *resumeReport) (pending *store.Writer, err error) {
	if err := schedulingContext(ctx).Err(); err != nil {
		return nil, err
	}
	records, err := lock.ReviewRecords()
	if err != nil {
		return nil, fmt.Errorf("open review records: %w", err)
	}
	wm, err := git.NewWorktreeManager(repoRoot, owner, repo)
	if err != nil {
		return nil, fmt.Errorf("create runtime directory: %w", err)
	}
	var result delivery.ResumeResult
	defer func() {
		cleanupErr := wm.CloseWithoutPrune()
		if cleanupErr != nil && err != nil {
			logger.Warn("resume worktree cleanup needs attention", "runtime_dir", wm.RuntimeRoot(), "err", cleanupErr)
		}
		err = report.finishStandalone(result, err, cleanupErr)
	}()
	const slot = 1
	tele := startTelemetry(logger, func() (string, error) { return root, nil }, owner, repo, repoRoot, slot, false, cfg.RoleProviders(), nil, "", time.Now, nil)
	defer func() { pending = tele.close(telemetryCloseTimeout) }()
	defer tele.drainOnShutdown(ctx)()
	d := delivery.New(delivery.Options{
		Config: cfg, Owner: owner, Repo: repo, RepoRoot: repoRoot,
		LogDir: cfg.EffectiveLogDir(), Poll: poll,
		Slots: slot, Once: true, Worktrees: wm, Logger: logger,
		Telemetry: tele.recorder(), ReviewRecords: records,
	})
	target := delivery.ResumeTarget{Repo: cfg.Repo, PR: report.pr, Head: report.head}
	result, err = d.RunResume(ctx, slot, target)
	if result.Action != "" || !shutdown.IsStopped(err) {
		tele.ownerPRs(cfg, records, d).Final(ctx)
	}
	if ref := result.LastStep.PreservedRef; ref != "" && err != nil {
		logger.Info("resume fix preserved locally", "pr", target.PR, "ref", ref)
	}
	return nil, err
}

func (r *resumeReport) finishStandalone(result delivery.ResumeResult, err, cleanupErr error) error {
	step := result.LastStep
	switch {
	case err == nil && cleanupErr != nil:
		r.disposition = "ready-cleanup-failed"
		return cleanupErr
	case err == nil:
		r.disposition = "completed"
	case errors.Is(err, context.Canceled) || step.Outcome == delivery.ResumeStepCanceled:
		r.disposition = "canceled"
	case resumeRefusalOnly(err), step.Outcome == delivery.ResumeStepRefused && step.Reason == delivery.ResumeStepDrift:
		r.disposition = "refused"
	}
	return err
}

func resumeRefusalOnly(err error) bool {
	var joined interface{ Unwrap() []error }
	if errors.As(err, &joined) {
		causes := joined.Unwrap()
		for _, cause := range causes {
			if !resumeRefusalOnly(cause) {
				return false
			}
		}
		return len(causes) > 0
	}
	var refusal *delivery.ResumeRefusal
	return errors.As(err, &refusal) || errors.Is(err, delivery.ErrResumeRecordUnsupported) ||
		errors.Is(err, store.ErrReviewRecordMissing) ||
		errors.Is(err, git.ErrBranchBusy) || errors.Is(err, git.ErrBranchDiverged) ||
		errors.Is(err, git.ErrBranchSymbolic) || errors.Is(err, git.ErrStaleHead) ||
		errors.Is(err, git.ErrWorktreePathOccupied) || errors.Is(err, git.ErrWorktreeLeased)
}
