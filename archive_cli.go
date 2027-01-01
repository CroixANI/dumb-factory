package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/delivery"
	"dumb-factory/internal/git"
	"dumb-factory/internal/openspec"
	"dumb-factory/internal/release"
	"dumb-factory/internal/repoid"
	"dumb-factory/internal/store"
)

const (
	archiveUsage              = "archive --feature <number> [--change <name>]... [--config <path>] [--debug]"
	featureArchiveRecordsDir  = "feature-archives"
	maxFeatureArchiveNumber   = math.MaxInt32
	featureArchiveChangesHint = "rerun with one --change flag for each resolved active change"
)

type archiveRequest struct {
	feature int
	changes []string
}

type archiveArgs struct {
	request archiveRequest
	cfgPath string
	debug   bool
}

type featureArchiveDeliverer interface {
	Deliver(ctx context.Context, number int, explicit []string, run release.FeatureArchiveRunner) (release.FeatureArchiveResult, error)
}

type featureArchiveSession struct {
	authority featureArchiveDeliverer
	run       release.FeatureArchiveRunner
	close     func() *store.Writer
}

type archiveEnv struct {
	stateRoot func() (string, error)
	stderr    io.Writer
	now       func() time.Time
	open      func(ctx context.Context, logger *slog.Logger, cfgPath string, cfg *config.Config, lock *store.RepoLock) (featureArchiveSession, error)
}

func runArchiveCLI(args []string, cfgPath string, debug bool) int {
	var conflict string
	flag.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "once", "slots", "ui":
			conflict = f.Name
		}
	})
	parsed, code, ok := parseArchiveArgs(args, archiveArgs{cfgPath: cfgPath, debug: debug}, conflict, flag.CommandLine.Output())
	if !ok {
		return code
	}

	level := slog.LevelInfo
	if parsed.debug {
		level = slog.LevelDebug
	}
	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: level}))
	slog.SetDefault(logger)
	controller, stopSignals := signalShutdown(logger)
	defer stopSignals()

	env := archiveEnv{stateRoot: store.StateRoot, stderr: os.Stderr, now: time.Now, open: openFeatureArchiveSession}
	return runArchiveCommand(controller.Execution(), logger, config.ExpandHome(parsed.cfgPath), parsed.request, env)
}

func parseArchiveArgs(args []string, parsed archiveArgs, conflict string, output io.Writer) (archiveArgs, int, bool) {
	flags := flag.NewFlagSet("archive", flag.ContinueOnError)
	flags.SetOutput(output)
	flags.Usage = func() {
		_, _ = fmt.Fprintln(flags.Output(), "Usage: dumb-factory "+archiveUsage)
	}
	flags.StringVar(&parsed.cfgPath, "config", parsed.cfgPath, "path to config file")
	flags.BoolVar(&parsed.debug, "debug", parsed.debug, "enable debug logging")
	request := &parsed.request
	flags.Func("feature", "positive number of the completed Feature issue", func(value string) error {
		if request.feature != 0 {
			return errors.New("--feature must be supplied exactly once")
		}
		number, err := strconv.Atoi(value)
		if err != nil || number <= 0 || number > maxFeatureArchiveNumber || value[0] == '+' {
			return fmt.Errorf("--feature must be a decimal integer from 1 to %d", maxFeatureArchiveNumber)
		}
		request.feature = number
		return nil
	})
	flags.Func("change", "active OpenSpec change to archive; repeat for each change", func(value string) error {
		if !openspec.ValidChangeName(value) {
			return fmt.Errorf("--change %q is not a valid OpenSpec change name", value)
		}
		if slices.Contains(request.changes, value) {
			return fmt.Errorf("--change %q is repeated", value)
		}
		request.changes = append(request.changes, value)
		return nil
	})
	if conflict != "" {
		_, _ = fmt.Fprintf(flags.Output(), "archive cannot be combined with --%s\n", conflict)
		flags.Usage()
		return parsed, exitUsage, false
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return parsed, exitOK, false
		}
		return parsed, exitUsage, false
	}
	if request.feature == 0 || flags.NArg() != 0 {
		flags.Usage()
		return parsed, exitUsage, false
	}
	slices.Sort(request.changes)
	return parsed, exitOK, true
}

func runArchiveCommand(ctx context.Context, logger *slog.Logger, cfgPath string, request archiveRequest, env archiveEnv) int {
	cfg, err := config.Load(cfgPath)
	if err != nil {
		logger.Error("failed to load config", "path", cfgPath, "err", err)
		return exitFailure
	}
	if cfg == nil {
		logger.Error("no configuration found; archive requires an existing configuration", "path", cfgPath)
		return exitFailure
	}
	owner, repo, ok := repoid.Split(cfg.Repo)
	if !ok {
		logger.Error("invalid repo format; expected owner/repo", "repo", cfg.Repo)
		return exitFailure
	}
	lock, code := acquireOwnership(logger, env.stderr, env.now, env.stateRoot, owner, repo)
	if lock == nil {
		return code
	}
	var pending *store.Writer
	defer func() { releaseOwnership(ctx, logger, lock, pending, telemetryExitTimeout) }()

	session, err := env.open(ctx, logger, cfgPath, cfg, lock)
	if err != nil {
		logger.Error("Feature archive could not start", "feature", request.feature, "err", err)
		return exitFailure
	}
	defer func() { pending = session.close() }()
	run := presentFeatureArchiveLaunch(logger, session.run)
	result, err := session.authority.Deliver(ctx, request.feature, request.changes, run)
	return reportFeatureArchive(logger, request.feature, result, err)
}

func presentFeatureArchiveLaunch(logger *slog.Logger, run release.FeatureArchiveRunner) release.FeatureArchiveRunner {
	return func(ctx context.Context, assignment delivery.FeatureArchiveAssignment) (delivery.FeatureArchivePublication, error) {
		logger.Info("launching the Feature archive coder",
			"feature", assignment.Feature, "changes", strings.Join(assignment.Changes, ","))
		if run == nil {
			return delivery.FeatureArchivePublication{}, errors.New("feature archive requires a delivery runner")
		}
		return run(ctx, assignment)
	}
}

func reportFeatureArchive(logger *slog.Logger, feature int, result release.FeatureArchiveResult, err error) int {
	attrs := []any{"feature", feature, "result", string(result.Kind)}
	if len(result.Changes) > 0 {
		attrs = append(attrs, "changes", strings.Join(result.Changes, ","))
	}
	if result.PRURL != "" {
		attrs = append(attrs, "pr_url", result.PRURL)
	}
	if result.Reason != "" {
		attrs = append(attrs, "reason", result.Reason)
	}
	if err != nil {
		switch {
		case errors.Is(err, release.ErrFeatureArchiveHandoff):
			logger.Error("Feature archive needs a maintainer; no coder was launched and nothing was published", append(attrs, "err", err)...)
		case errors.Is(err, release.ErrFeatureArchiveChanges):
			logger.Error("Feature archive needs confirmed change names; "+featureArchiveChangesHint, append(attrs, "err", err)...)
		case errors.Is(err, context.Canceled):
			logger.Warn("Feature archive stopped", append(attrs, "err", err)...)
		default:
			logger.Error("Feature archive failed", append(attrs, "err", err)...)
		}
		return exitFailure
	}
	switch result.Kind {
	case release.FeatureArchivePublish:
		logger.Info("Feature archive PR published; the owner merges it", attrs...)
	case release.FeatureArchiveReuse:
		logger.Info("verified Feature archive PR already open; the owner merges it", attrs...)
	case release.FeatureArchiveNoWork:
		logger.Info("Feature archive has no work", attrs...)
	default:
		logger.Error("Feature archive ended without a verified result", attrs...)
		return exitFailure
	}
	return exitOK
}

func openFeatureArchiveSession(ctx context.Context, logger *slog.Logger, cfgPath string, cfg *config.Config, lock *store.RepoLock) (featureArchiveSession, error) {
	owner, repo, _ := repoid.Split(cfg.Repo)
	poll, err := cfg.PollDuration()
	if err != nil {
		return featureArchiveSession{}, err
	}
	repoRoot, err := git.VerifyRepository(schedulingContext(ctx), "", cfg.Repo)
	if err != nil {
		return featureArchiveSession{}, fmt.Errorf("verify local checkout: %w", err)
	}
	if err := verifyCommandSource(schedulingContext(ctx), repoRoot, cfgPath, cfg); err != nil {
		return featureArchiveSession{}, err
	}
	wm, err := git.NewWorktreeManager(repoRoot, owner, repo)
	if err != nil {
		return featureArchiveSession{}, fmt.Errorf("create runtime directory: %w", err)
	}
	const slot = 1
	tele := startTelemetry(logger, store.StateRoot, owner, repo, repoRoot, slot, false, cfg.RoleProviders(), nil, "", time.Now, nil)
	stopDrain := tele.drainOnShutdown(ctx)
	d := delivery.New(delivery.Options{
		Config: cfg, Owner: owner, Repo: repo, RepoRoot: repoRoot,
		LogDir: cfg.EffectiveLogDir(), Poll: poll,
		Slots: slot, Once: true, Worktrees: wm, Logger: logger,
		Telemetry: tele.recorder(),
	})
	records := release.NewFeatureArchiveRecords(filepath.Join(filepath.Dir(lock.Path()), featureArchiveRecordsDir))
	authority := release.NewFeatureArchiveAuthority(release.FeatureArchiveOptions{
		Owner: owner, Repo: repo, RepoRoot: repoRoot, Worktrees: wm, Logger: logger,
		Telemetry: tele.recorder(),
	}, records)
	return featureArchiveSession{
		authority: authority,
		run:       d.RunFeatureArchive,
		close: func() *store.Writer {
			stopDrain()
			pending := tele.close(telemetryCloseTimeout)
			if err := wm.Close(); err != nil {
				logger.Warn("failed to remove runtime directory", "runtime_dir", wm.RuntimeRoot(), "err", err)
			}
			return pending
		},
	}, nil
}
