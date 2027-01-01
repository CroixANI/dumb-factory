package delivery

import (
	"context"
	"log/slog"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/git"
	"dumb-factory/internal/github"
	"dumb-factory/internal/runner/acp"
	"dumb-factory/internal/store"
)

type Result int

const (
	ResultMerged Result = iota
	ResultHandoff
	ResultEscalated
	ResultFailed
	ResultCanceled
	ResultTransferred
	ResultHeld
)

func (r Result) String() string {
	switch r {
	case ResultMerged:
		return "merged"
	case ResultHandoff:
		return "handoff"
	case ResultEscalated:
		return "escalated"
	case ResultFailed:
		return "failed"
	case ResultCanceled:
		return "canceled"
	case ResultTransferred:
		return "ready-transferred"
	case ResultHeld:
		return "held"
	}
	return "unknown"
}

type IdleResult struct {
	Changed bool
	Failed  bool
}

type Options struct {
	Config        *config.Config
	Owner, Repo   string
	RepoRoot      string
	LogDir        string
	Poll          time.Duration
	MinPRPoll     time.Duration
	Slots         int
	Once          bool
	Worktrees     *git.WorktreeManager
	Logger        *slog.Logger
	Telemetry     *Telemetry
	ReviewRecords *store.ReviewRecords
	RepairReady   ReadyRepairFunc
	Agents        *config.LiveAgents
}

type Delivery struct {
	cfg    *config.Config
	poll   time.Duration
	logger *slog.Logger

	registry   *prRegistry
	gate       *providerGate
	worker     *issueWorker
	repair     *publishedRepair
	archive    archiveRunner
	reconciler *conflictReconciler
}

func New(opts Options) *Delivery {
	cfg, logger := opts.Config, opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	owner, repo := opts.Owner, opts.Repo
	if opts.Worktrees != nil {
		opts.Worktrees.AcceptIgnoredFiles(cfg.Repository.DeclaresCommands())
	}
	registry := newPRRegistry()
	gate := newConfiguredProviderGate(cfg.Coder, opts.Once, logger, opts.Telemetry.observePause)
	gate.agents = opts.Agents
	if gate.agents != nil && gate.pauses != nil {
		gate.agents.Notify(gate.pauses.Wake)
	}
	gate.authorize = func(ctx context.Context, issue github.Issue) error {
		return github.NewClient(nil).AuthorizeLaunch(ctx, owner, repo, issue)
	}
	if cfg.AutoArchiveOpenSpec && cfg.AutoCloseMilestone {
		gate.authorizeArchive = func(ctx context.Context, ms github.MilestoneInfo) error {
			return github.NewClient(nil).AuthorizeArchive(ctx, owner, repo, ms)
		}
	}
	worker := &issueWorker{
		tele:       opts.Telemetry,
		cfg:        cfg,
		repoRoot:   opts.RepoRoot,
		logDir:     opts.LogDir,
		poll:       opts.Poll,
		minRetry:   opts.MinPRPoll,
		slots:      opts.Slots,
		wm:         opts.Worktrees,
		logger:     logger,
		registry:   registry,
		gate:       gate,
		revalidate: githubIssueRevalidator(owner, repo),
		records:    opts.ReviewRecords,

		repairReady: opts.RepairReady,
	}
	if cfg.Coder.EffectiveTransport() == "acp" {
		worker.coderACP = acp.NativeCommand
	}
	repair := newPublishedRepair(cfg, owner, repo, opts.RepoRoot, opts.LogDir, opts.Slots, opts.Worktrees, logger, gate, opts.ReviewRecords)
	repair.tele = opts.Telemetry
	worker.updates = newBranchUpdater(cfg.Repo, opts.Worktrees, logger)
	repair.updates = worker.updates
	if worker.repairReady == nil {
		client := github.NewClient(nil)
		slotWorker := readyRepairWorker{publishedRepair: repair, worktrees: opts.Worktrees, client: client, ciPath: ciPath, claim: client.VerifyPRIssueClaim, listedClaim: client.VerifyListedPRIssueClaim, authorize: gate.authorize}
		worker.repairReady = slotWorker.run
	}
	recovered := *repair
	recovered.attributed = true
	writes := hostPRWrites()
	recovered.report = newConflictReporter(logger, writes)
	return &Delivery{
		cfg:      cfg,
		poll:     opts.Poll,
		logger:   logger,
		registry: registry,
		gate:     gate,
		worker:   worker,
		repair:   repair,
		archive: archiveRunner{
			cfg: cfg, repoRoot: opts.RepoRoot, logDir: opts.LogDir, wm: opts.Worktrees,
			logger: logger, gate: gate, registry: registry,
		},
		reconciler: &conflictReconciler{
			repo:     cfg.Repo,
			logger:   logger,
			registry: registry,
			listOpen: func(ctx context.Context) ([]github.PullRequest, error) {
				return github.ListOpenPRs(ctx, owner, repo)
			},
			snapshot:   github.FetchPRSnapshot,
			branchHead: fetchBranchHead,
			repair:     recovered.repair,
			onCI:       recovered.checkCI,
			updates:    worker.updates,
			tele:       opts.Telemetry,
			claim:      github.NewClient(nil).VerifyPRIssueClaim,
			report:     reconcilerReport(logger, cfg.Repo, recovered.report, writes),
		},
	}
}

func (d *Delivery) RunIssue(ctx context.Context, slot int, issue github.Issue, published func(string)) Result {
	worker := *d.worker
	worker.onPublished = published
	return worker.run(ctx, slot, issue)
}

func (d *Delivery) ReconcileIdle(ctx context.Context) IdleResult {
	return d.reconciler.onIdle(ctx)
}

func (d *Delivery) UpdateArchives(ctx context.Context) {
	const timeout = 30 * time.Second
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	d.reconciler.updateArchives(ctx)
}

func (d *Delivery) RunArchive(ctx context.Context, ms github.MilestoneInfo, changes []string, resume ArchiveResumeFunc) (github.ArchivePR, error) {
	return d.archive.run(ctx, ms, changes, resume)
}

func (d *Delivery) WaitArchiveMerge(ctx context.Context, pr github.ArchivePR) PROutcome {
	return waitForArchiveMerge(ctx, d.cfg.Repo, pr, d.poll, d.logger, d.registry, d.repair)
}

func (d *Delivery) DispatchReady() (bool, <-chan struct{}, time.Time) {
	return d.gate.DispatchReady()
}

func (d *Delivery) ExhaustedProviders() []string {
	return d.gate.ExhaustedProviders()
}

func (d *Delivery) DispatchChanges() <-chan struct{} {
	return d.gate.DispatchChanges()
}
