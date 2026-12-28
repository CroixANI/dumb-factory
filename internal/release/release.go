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

const featureLabel = "type:feature"

type IdleResult struct {
	Changed bool
	Failed  bool
}

func (r IdleResult) combine(other IdleResult) IdleResult {
	return IdleResult{
		Changed: r.Changed || other.Changed,
		Failed:  r.Failed || other.Failed,
	}
}

type operations struct {
	listAllIssues       func(ctx context.Context) ([]github.Issue, error)
	subIssues           func(ctx context.Context, featureNumber int) ([]github.RelatedIssue, error)
	closeIssue          func(ctx context.Context, number int, comment string) error
	listMilestones      func(ctx context.Context) ([]github.MilestoneInfo, error)
	getMilestone        func(ctx context.Context, number int) (github.MilestoneInfo, error)
	listMilestoneIssues func(ctx context.Context, ms github.MilestoneInfo) ([]github.Issue, error)
	closeMilestone      func(ctx context.Context, number int) error
	refreshMain         func(ctx context.Context) (string, error)
	changeExists        func(ctx context.Context, commit, name string) (bool, error)
	listOpenPRs         func(ctx context.Context) ([]github.PullRequest, error)
	findArchivePR       func(ctx context.Context, milestoneNumber int) (github.ArchivePR, error)
	runArchive          func(ctx context.Context, ms github.MilestoneInfo, changes []string, resume delivery.ArchiveResumeFunc) (github.ArchivePR, error)
	waitForMerge        func(ctx context.Context, pr github.ArchivePR) delivery.PROutcome
}

type Reconciler struct {
	autoCloseFeatures   bool
	autoCloseMilestone  bool
	autoArchiveOpenSpec bool
	poll                time.Duration
	logger              *slog.Logger
	owner, repo         string
	ops                 operations
	tele                *delivery.Telemetry
	now                 func() time.Time
	cooldowns           map[int]time.Time
	failures            map[int]int
}

type Options struct {
	Config      *config.Config
	Owner, Repo string
	RepoRoot    string
	Worktrees   *git.WorktreeManager
	Poll        time.Duration
	Logger      *slog.Logger
	Delivery    *delivery.Delivery
	Telemetry   *delivery.Telemetry
}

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

func changeExistsAt(ctx context.Context, repoRoot, commit, name string) (bool, error) {
	out, err := hostcmd.Git(ctx, repoRoot, "ls-tree", "-d", "--name-only",
		commit, "openspec/changes/"+name)
	if err != nil {
		return false, fmt.Errorf("git ls-tree: %w", err)
	}
	return out != "", nil
}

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

func (m *Reconciler) Reconcile(ctx context.Context) IdleResult {
	var result IdleResult
	if m.autoCloseFeatures && !idleStopped(ctx) {
		result = m.closeCompletedFeatures(ctx)
	}
	if m.autoCloseMilestone && !idleStopped(ctx) {
		result = result.combine(m.closeCompletedMilestones(ctx))
	}
	return result
}
