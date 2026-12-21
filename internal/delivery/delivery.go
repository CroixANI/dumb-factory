// Package delivery carries work from a claimed GitHub issue to a merged pull
// request: the issue worker, host publication, the optional Draft review and
// fix loop, merge monitoring, conflict repair, PR write admission, the shared
// harness quota pause and the run trace of each attempt. It also executes the
// archive coder for a Milestone and waits for the archive PR.
//
// The package knows nothing about slot scheduling, issue selection, Feature
// or Milestone policy, the command line or the dashboard. It imports neither
// internal/factory nor any release code: the caller maps the results below to
// its own types and wires the callbacks. Workflow internals stay private.
//
// A Delivery is built once with the dependencies shared by every scenario:
// one PR registry, one provider gate, one set of repair budgets and one
// telemetry recorder. Issue workers, idle reconciliation and archive runs all
// use the same instances.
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

// Result is the terminal state of one Issue run.
type Result int

const (
	// ResultMerged means the issue's PR was merged.
	ResultMerged Result = iota
	// ResultHandoff means automated review reached its round limit and the
	// Draft PR was handed off to a human as a normal outcome.
	ResultHandoff
	// ResultEscalated means a technical failure was escalated to a human.
	// The open Draft PR claims the issue, so no failure cooldown applies.
	ResultEscalated
	// ResultFailed means the run failed, including a PR closed without merge.
	ResultFailed
	// ResultCanceled means shutdown interrupted the attempt.
	ResultCanceled
)

// String returns a human-readable name for the result.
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
	}
	return "unknown"
}

// IdleResult reports one idle reconciliation pass.
type IdleResult struct {
	// Changed reports that a repair was pushed, so the caller re-evaluates
	// work immediately.
	Changed bool
	// Failed reports an operational failure (a failed query, repair or
	// escalation).
	Failed bool
}

// Options are the dependencies shared by every delivery scenario.
type Options struct {
	// ACPSandbox prepares the configured reviewer binary under verified isolation.
	// A nil launcher leaves ACP unavailable on unqualified hosts.
	ACPSandbox acp.Sandbox
	Config     *config.Config
	// Owner and Repo identify the configured GitHub repository.
	Owner, Repo string
	// RepoRoot is the verified local checkout.
	RepoRoot string
	// LogDir receives the harness transcripts.
	LogDir string
	// Poll is the interval between PR reads while waiting and the retry
	// delay after a transient failure.
	Poll time.Duration
	// Slots is the number of worker slots; it only decides whether harness
	// stderr is suppressed on the console.
	Slots int
	// Once selects the --once quota policy: no waiting for a provider reset.
	Once bool
	// Worktrees prepares and removes the isolated worktrees.
	Worktrees *git.WorktreeManager
	// Logger receives every delivery log; nil uses slog.Default().
	Logger *slog.Logger
	// Telemetry records runs; nil disables recording.
	Telemetry *Telemetry
	// ReviewRecords stores the interim records of ordinary issue reviews. The
	// caller owns it through the repository lock; nil disables them.
	ReviewRecords *store.ReviewRecords
}

// Delivery runs the delivery scenarios over shared dependencies. Its methods
// are safe for the concurrent use the factory makes of them: any number of
// slots call RunIssue, while idle reconciliation and archive runs happen only
// while no slot is active.
type Delivery struct {
	cfg    *config.Config
	poll   time.Duration
	logger *slog.Logger

	registry *prRegistry
	gate     *providerGate
	worker   *issueWorker
	// repair serves archive PRs during merge waiting.
	repair *publishedRepair
	// archive runs the archive coder over the shared dependencies.
	archive archiveRunner
	// reconciler resumes conflict monitoring of recovered PRs.
	reconciler *conflictReconciler
}

// New wires a Delivery. It creates the PR registry and the provider gate that
// every scenario shares.
func New(opts Options) *Delivery {
	cfg, logger := opts.Config, opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	owner, repo := opts.Owner, opts.Repo
	registry := newPRRegistry()
	gate := newConfiguredProviderGate(cfg.Coder, opts.Once, logger, opts.Telemetry.observePause)
	gate.authorize = func(ctx context.Context, issue github.Issue) error {
		return github.NewClient(nil).AuthorizeLaunch(ctx, owner, repo, issue)
	}
	worker := &issueWorker{
		tele:       opts.Telemetry,
		cfg:        cfg,
		repoRoot:   opts.RepoRoot,
		logDir:     opts.LogDir,
		poll:       opts.Poll,
		slots:      opts.Slots,
		wm:         opts.Worktrees,
		acpSandbox: opts.ACPSandbox,
		logger:     logger,
		registry:   registry,
		gate:       gate,
		revalidate: githubIssueRevalidator(owner, repo),
		records:    opts.ReviewRecords,
	}
	repair := newPublishedRepair(cfg, owner, repo, opts.RepoRoot, opts.LogDir, opts.Slots, opts.Worktrees, logger, gate)
	repair.tele = opts.Telemetry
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
			report:     reconcilerReport(logger, cfg.Repo, recovered.report, writes),
		},
	}
}

// RunIssue prepares the issue's worktree, runs the coder in it, publishes the
// PR from the host if needed, optionally runs the Draft PR review/fix loop and
// waits for the PR to merge or close. The worktree is always removed before it
// returns. It returns promptly once ctx is canceled.
func (d *Delivery) RunIssue(ctx context.Context, slot int, issue github.Issue) Result {
	return d.worker.run(ctx, slot, issue)
}

// ReconcileIdle resumes conflict monitoring of tracked factory PRs that no
// worker watches. It must only run while no worker is active. Changed means a
// repair was pushed.
func (d *Delivery) ReconcileIdle(ctx context.Context) IdleResult {
	return d.reconciler.onIdle(ctx)
}

// RunArchive runs the archive coder for ms in its own worktree and publishes
// the archive PR from the host, or returns an archive PR found open after a
// provider quota pause. resume rechecks the Milestone after such a pause.
func (d *Delivery) RunArchive(ctx context.Context, ms github.MilestoneInfo, changes []string, resume ArchiveResumeFunc) (github.ArchivePR, error) {
	return d.archive.run(ctx, ms, changes, resume)
}

// WaitArchiveMerge monitors an archive PR until it is merged or closed.
// Eligible conflicts are repaired in a fresh worktree.
func (d *Delivery) WaitArchiveMerge(ctx context.Context, pr github.ArchivePR) PROutcome {
	return waitForArchiveMerge(ctx, d.cfg.Repo, pr, d.poll, d.logger, d.registry, d.repair)
}

// DispatchReady reports whether new issues may be dispatched. While the coder
// provider is paused it returns a channel closed on the next pause change and
// the next attempt time (zero while a recovery probe is in flight). Under
// --once it always reports ready.
func (d *Delivery) DispatchReady() (bool, <-chan struct{}, time.Time) {
	return d.gate.DispatchReady()
}

// ExhaustedProviders lists the providers that reached their quota in a
// --once batch, as provider@reset.
func (d *Delivery) ExhaustedProviders() []string {
	return d.gate.ExhaustedProviders()
}
