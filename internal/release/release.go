// Package release closes completed Features and Milestones while the factory
// is idle. It archives the OpenSpec changes a release references through a
// pull request first, reusing the archive operations of internal/delivery.
// It owns no slot: the scheduler calls Reconcile only when no worker runs and
// reads the result through the idle callback, so the package imports neither
// the scheduler nor the main package.
package release

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/delivery"
	"dumb-factory/internal/git"
	"dumb-factory/internal/github"
	"dumb-factory/internal/hostcmd"
)

// featureLabel is the label identifying parent Feature issues.
const featureLabel = "type:feature"

// IdleResult reports one idle reconciliation pass.
type IdleResult struct {
	// Changed reports that GitHub state changed (a Feature or Milestone was
	// closed), so continuous mode re-evaluates work immediately.
	Changed bool
	// Failed reports an operational failure (a failed query, archive or
	// write).
	Failed bool
}

// combine merges two results: either side may report a change or a failure.
func (r IdleResult) combine(other IdleResult) IdleResult {
	return IdleResult{
		Changed: r.Changed || other.Changed,
		Failed:  r.Failed || other.Failed,
	}
}

// operations abstracts every side effect of the Reconciler so the
// reconciliation logic can be unit tested without GitHub, git, or a coder.
type operations struct {
	// listAllIssues returns open and closed issues of the repository.
	listAllIssues func(ctx context.Context) ([]github.Issue, error)
	// subIssues returns every native GitHub sub-issue of a Feature. An error
	// wrapping github.ErrUnsupported falls back to textual children; any
	// other error keeps the Feature open.
	subIssues func(ctx context.Context, featureNumber int) ([]github.RelatedIssue, error)
	// closeIssue closes an issue after posting comment.
	closeIssue func(ctx context.Context, number int, comment string) error
	// listMilestones returns open release/* Milestones.
	listMilestones func(ctx context.Context) ([]github.MilestoneInfo, error)
	// getMilestone returns the current state of a Milestone by number.
	getMilestone func(ctx context.Context, number int) (github.MilestoneInfo, error)
	// listMilestoneIssues returns open and closed issues of a Milestone.
	listMilestoneIssues func(ctx context.Context, ms github.MilestoneInfo) ([]github.Issue, error)
	// closeMilestone closes a Milestone by number.
	closeMilestone func(ctx context.Context, number int) error
	// refreshMain returns the verified origin/main commit.
	refreshMain func(ctx context.Context) (string, error)
	// changeExists reports whether openspec/changes/<name> exists at commit.
	changeExists func(ctx context.Context, commit, name string) (bool, error)
	// listOpenPRs identifies Milestones worth checking for an attached archive.
	listOpenPRs func(ctx context.Context) ([]github.PullRequest, error)
	// findArchivePR verifies the existing archive PR for a Milestone, if any.
	findArchivePR func(ctx context.Context, milestoneNumber int) (github.ArchivePR, error)
	// runArchive runs the archive coder for a Milestone and publishes its PR
	// from the host, or returns an existing PR verified after a quota pause.
	runArchive func(ctx context.Context, ms github.MilestoneInfo, changes []string, resume delivery.ArchiveResumeFunc) (github.ArchivePR, error)
	// waitForMerge blocks until the PR is merged, closed, or ctx is canceled.
	waitForMerge func(ctx context.Context, pr github.ArchivePR) delivery.PROutcome
}

// Reconciler performs opt-in idle-time reconciliation: closing completed
// Features, archiving OpenSpec changes, and closing completed release/*
// Milestones. It is driven only from the idle callback of the scheduler and
// is therefore not safe for concurrent use.
type Reconciler struct {
	autoCloseFeatures   bool
	autoCloseMilestone  bool
	autoArchiveOpenSpec bool
	poll                time.Duration
	logger              *slog.Logger
	// owner and repo identify the configured repository so native
	// sub-issues of other repositories are not confused with local issues.
	owner, repo string
	ops         operations
	// tele records archive runs; nil disables telemetry.
	tele *delivery.Telemetry
	// now returns the current time; defaults to time.Now.
	now func() time.Time
	// cooldowns maps Milestone number to the time before which it is skipped.
	cooldowns map[int]time.Time
}

// Options are the dependencies of a Reconciler.
type Options struct {
	Config *config.Config
	// Owner and Repo identify the configured GitHub repository.
	Owner, Repo string
	// RepoRoot is the host checkout whose origin/main is inspected.
	RepoRoot string
	// Worktrees is the repository's shared manager, required for archive checks.
	Worktrees *git.WorktreeManager
	// Poll is the retry interval, also used as the cooldown of a failed
	// Milestone.
	Poll   time.Duration
	Logger *slog.Logger
	// Delivery runs the archive coder and waits for the archive PR.
	Delivery *delivery.Delivery
	// Telemetry records archive runs; nil disables recording.
	Telemetry *delivery.Telemetry
}

// New wires a Reconciler to GitHub, git and the archive operations of
// opts.Delivery.
func New(opts Options) *Reconciler {
	cfg, owner, repo, repoRoot, logger := opts.Config, opts.Owner, opts.Repo, opts.RepoRoot, opts.Logger
	return &Reconciler{
		autoCloseFeatures:   cfg.AutoCloseFeatures,
		autoCloseMilestone:  cfg.AutoCloseMilestone,
		autoArchiveOpenSpec: cfg.AutoArchiveOpenSpec,
		poll:                opts.Poll,
		logger:              logger,
		owner:               owner,
		repo:                repo,
		tele:                opts.Telemetry,
		ops: operations{
			listAllIssues: func(ctx context.Context) ([]github.Issue, error) {
				return github.ListAllIssues(ctx, owner, repo)
			},
			subIssues: func(ctx context.Context, n int) ([]github.RelatedIssue, error) {
				return github.SubIssues(ctx, owner, repo, n)
			},
			closeIssue: func(ctx context.Context, n int, comment string) error {
				return github.CloseIssueWithComment(ctx, owner, repo, n, comment)
			},
			listMilestones: func(ctx context.Context) ([]github.MilestoneInfo, error) {
				return github.ListOpenReleaseMilestones(ctx, owner, repo)
			},
			getMilestone: func(ctx context.Context, n int) (github.MilestoneInfo, error) {
				return github.GetMilestone(ctx, owner, repo, n)
			},
			listMilestoneIssues: func(ctx context.Context, ms github.MilestoneInfo) ([]github.Issue, error) {
				return github.ListIssuesByMilestone(ctx, owner, repo, ms.Number)
			},
			closeMilestone: func(ctx context.Context, n int) error { return github.CloseMilestone(ctx, owner, repo, n) },
			refreshMain: func(ctx context.Context) (string, error) {
				if opts.Worktrees == nil {
					return "", errors.New("archive checks require a worktree manager")
				}
				return opts.Worktrees.RefreshMain(ctx, repoRoot, logger)
			},
			changeExists: func(ctx context.Context, commit, name string) (bool, error) {
				return changeExistsAt(ctx, repoRoot, commit, name)
			},
			listOpenPRs: func(ctx context.Context) ([]github.PullRequest, error) {
				return github.ListOpenPRs(ctx, owner, repo)
			},
			findArchivePR: func(ctx context.Context, n int) (github.ArchivePR, error) {
				return github.FindOpenArchivePR(ctx, owner, repo, n)
			},
			runArchive:   opts.Delivery.RunArchive,
			waitForMerge: opts.Delivery.WaitArchiveMerge,
		},
	}
}

// changeExistsAt reports whether directory openspec/changes/<name>
// exists in the given commit's tree.
func changeExistsAt(ctx context.Context, repoRoot, commit, name string) (bool, error) {
	out, err := hostcmd.Git(ctx, repoRoot, "ls-tree", "-d", "--name-only",
		commit, "openspec/changes/"+name)
	if err != nil {
		return false, fmt.Errorf("git ls-tree: %w", err)
	}
	return out != "", nil
}

// Enabled reports whether any lifecycle automation is turned on.
func (m *Reconciler) Enabled() bool {
	return m.autoCloseFeatures || m.autoCloseMilestone
}

func (m *Reconciler) log() *slog.Logger {
	if m.logger == nil {
		return slog.Default()
	}
	return m.logger
}

func (m *Reconciler) clock() time.Time {
	if m.now == nil {
		return time.Now()
	}
	return m.now()
}

// Reconcile runs one reconciliation pass. It reports whether any GitHub state
// was changed (a Feature or Milestone was closed), in which case the caller
// should re-evaluate work immediately, and whether an operational failure (a
// failed query, archive or write) occurred before the pass stopped.
func (m *Reconciler) Reconcile(ctx context.Context) IdleResult {
	var result IdleResult
	if m.autoCloseFeatures && ctx.Err() == nil {
		result = m.closeCompletedFeatures(ctx)
	}
	if m.autoCloseMilestone && ctx.Err() == nil {
		result = result.combine(m.closeCompletedMilestones(ctx))
	}
	return result
}
