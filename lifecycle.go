package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/git"
	"dumb-factory/internal/github"
	"dumb-factory/internal/hostcmd"
	"dumb-factory/internal/runner"
)

// featureLabel is the label identifying parent Feature issues.
const featureLabel = "type:feature"

// lifecycleDeps abstracts every side effect of the lifecycle manager so the
// reconciliation logic can be unit tested without GitHub, git, or a coder.
type lifecycleDeps struct {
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
	// listMilestoneIssues returns open and closed issues of a Milestone.
	listMilestoneIssues func(ctx context.Context, ms github.MilestoneInfo) ([]github.Issue, error)
	// closeMilestone closes a Milestone by number.
	closeMilestone func(ctx context.Context, number int) error
	// syncOriginMain refreshes origin/main on the host.
	syncOriginMain func(ctx context.Context) error
	// changeExists reports whether openspec/changes/<name> exists on origin/main.
	changeExists func(ctx context.Context, name string) (bool, error)
	// findArchivePR returns the URL of an open archive PR for a Milestone, or "".
	findArchivePR func(ctx context.Context, milestoneNumber int) (string, error)
	// runArchive runs the archive coder for a Milestone and publishes its PR
	// from the host, returning the PR URL.
	runArchive func(ctx context.Context, ms github.MilestoneInfo, changes []string) (string, error)
	// waitForMerge blocks until the PR is merged, closed, or ctx is canceled.
	waitForMerge func(ctx context.Context, prURL string) runner.PROutcome
}

// lifecycleManager performs opt-in idle-time reconciliation: closing
// completed Features, archiving OpenSpec changes, and closing completed
// release/* Milestones. It is driven only from the pool coordinator goroutine
// and is therefore not safe for concurrent use.
type lifecycleManager struct {
	autoCloseFeatures   bool
	autoCloseMilestone  bool
	autoArchiveOpenSpec bool
	poll                time.Duration
	logger              *slog.Logger
	// owner and repo identify the configured repository so native
	// sub-issues of other repositories are not confused with local issues.
	owner, repo string
	deps        lifecycleDeps
	// now returns the current time; defaults to time.Now.
	now func() time.Time
	// cooldowns maps Milestone number to the time before which it is skipped.
	cooldowns map[int]time.Time
}

// enabled reports whether any lifecycle automation is turned on.
func (m *lifecycleManager) enabled() bool {
	return m.autoCloseFeatures || m.autoCloseMilestone
}

func (m *lifecycleManager) log() *slog.Logger {
	if m.logger == nil {
		return slog.Default()
	}
	return m.logger
}

func (m *lifecycleManager) clock() time.Time {
	if m.now == nil {
		return time.Now()
	}
	return m.now()
}

// onIdle runs one reconciliation pass. It reports whether any GitHub state
// was changed (a Feature or Milestone was closed), in which case the caller
// should re-evaluate work immediately.
func (m *lifecycleManager) onIdle(ctx context.Context) bool {
	changed := false
	if m.autoCloseFeatures && ctx.Err() == nil {
		if m.closeCompletedFeatures(ctx) {
			changed = true
		}
	}
	if m.autoCloseMilestone && ctx.Err() == nil {
		if m.closeCompletedMilestones(ctx) {
			changed = true
		}
	}
	return changed
}

// closeCompletedFeatures closes open type:feature issues whose discovered
// child tasks are all CLOSED. Features without any child task are skipped.
func (m *lifecycleManager) closeCompletedFeatures(ctx context.Context) bool {
	logger := m.log()
	issues, err := m.deps.listAllIssues(ctx)
	if ctx.Err() != nil {
		return false
	}
	if err != nil {
		logger.Error("lifecycle: issue listing failed; skipping feature closure", "err", err)
		return false
	}
	byNumber := make(map[int]github.Issue, len(issues))
	for _, iss := range issues {
		byNumber[iss.Number] = iss
	}

	changed := false
	for _, feature := range issues {
		if ctx.Err() != nil {
			return changed
		}
		if !isOpen(feature) || !feature.HasLabel(featureLabel) {
			continue
		}
		var subs []int
		var foreignOpen []string
		if m.deps.subIssues != nil {
			s, serr := m.deps.subIssues(ctx, feature.Number)
			if ctx.Err() != nil {
				return changed
			}
			switch {
			case errors.Is(serr, github.ErrUnsupported):
				logger.Debug("lifecycle: native sub-issues unsupported; using textual children",
					"feature", feature.Number, "err", serr)
			case serr != nil:
				logger.Warn("lifecycle: sub-issue data incomplete; keeping feature open",
					"feature", feature.Number, "err", serr)
				continue
			default:
				for _, sub := range s {
					if sub.InRepo(m.owner, m.repo) {
						subs = append(subs, sub.Number)
					} else if !strings.EqualFold(sub.State, "CLOSED") {
						foreignOpen = append(foreignOpen, sub.Ref(m.owner, m.repo))
					}
				}
			}
		}
		children := github.ExtractFeatureChildTasks(feature, issues, subs)
		if len(children) == 0 {
			logger.Info("lifecycle: feature has no child tasks; skipping", "feature", feature.Number)
			continue
		}
		var open []int
		for _, n := range children {
			child, ok := byNumber[n]
			if !ok || !strings.EqualFold(child.State, "CLOSED") {
				open = append(open, n)
			}
		}
		if len(foreignOpen) > 0 {
			logger.Info("lifecycle: feature still has open sub-issues in other repositories",
				"feature", feature.Number, "open_children", foreignOpen)
			continue
		}
		if len(open) > 0 {
			logger.Info("lifecycle: feature still has open child tasks",
				"feature", feature.Number, "open_children", open)
			continue
		}
		comment := featureCloseComment(children)
		if ctx.Err() != nil {
			return changed
		}
		if err := m.deps.closeIssue(ctx, feature.Number, comment); err != nil {
			logger.Error("lifecycle: failed to close feature", "feature", feature.Number, "err", err)
			continue
		}
		logger.Info("lifecycle: closed completed feature", "feature", feature.Number, "children", children)
		changed = true
	}
	return changed
}

// featureCloseComment builds the summary comment posted on a closed Feature.
func featureCloseComment(children []int) string {
	refs := make([]string, len(children))
	for i, n := range children {
		refs[i] = "- #" + strconv.Itoa(n)
	}
	return "All child tasks of this Feature are closed:\n\n" +
		strings.Join(refs, "\n") +
		"\n\nClosed automatically by dumb-factory."
}

// isOpen reports whether issue state is OPEN.
func isOpen(iss github.Issue) bool {
	return strings.EqualFold(iss.State, "OPEN")
}

// closeCompletedMilestones closes eligible release/* Milestones, archiving
// their active OpenSpec changes via a PR first when enabled.
func (m *lifecycleManager) closeCompletedMilestones(ctx context.Context) bool {
	logger := m.log()
	milestones, err := m.deps.listMilestones(ctx)
	if ctx.Err() != nil {
		return false
	}
	if err != nil {
		logger.Error("lifecycle: milestone listing failed", "err", err)
		return false
	}
	if m.cooldowns == nil {
		m.cooldowns = make(map[int]time.Time)
	}

	changed := false
	for _, ms := range milestones {
		if ctx.Err() != nil {
			return changed
		}
		if !strings.HasPrefix(strings.TrimSpace(ms.Title), github.ReleaseMilestonePrefix) {
			continue
		}
		if ms.OpenIssues > 0 || ms.ClosedIssues == 0 {
			logger.Debug("lifecycle: milestone not complete; skipping",
				"milestone", ms.Title, "open_issues", ms.OpenIssues, "closed_issues", ms.ClosedIssues)
			continue
		}
		if until, ok := m.cooldowns[ms.Number]; ok {
			if m.clock().Before(until) {
				logger.Debug("lifecycle: milestone on cooldown", "milestone", ms.Title, "until", until.Format(time.RFC3339))
				continue
			}
			delete(m.cooldowns, ms.Number)
		}
		if m.reconcileMilestone(ctx, ms) {
			changed = true
		}
	}
	return changed
}

// reconcileMilestone archives active OpenSpec changes (when enabled) and
// closes ms. It reports whether ms was closed.
func (m *lifecycleManager) reconcileMilestone(ctx context.Context, ms github.MilestoneInfo) bool {
	logger := m.log().With("milestone", ms.Title, "milestone_number", ms.Number)

	if m.autoArchiveOpenSpec {
		active, err := m.activeChanges(ctx, ms)
		if err != nil {
			if ctx.Err() != nil {
				return false
			}
			m.fail(logger, "lifecycle: failed to resolve active OpenSpec changes", err, ms.Number)
			return false
		}
		if len(active) > 0 {
			outcome, err := m.archive(ctx, logger, ms, active)
			if err != nil {
				if ctx.Err() != nil {
					return false
				}
				m.fail(logger, "lifecycle: OpenSpec archive failed", err, ms.Number)
				return false
			}
			switch outcome {
			case runner.PRMerged:
			case runner.PRCanceled:
				logger.Info("lifecycle: archive PR wait canceled; leaving milestone open")
				return false
			default:
				m.fail(logger, "lifecycle: archive PR not merged; leaving milestone open",
					fmt.Errorf("archive PR outcome %q", outcome), ms.Number)
				return false
			}
		} else {
			logger.Info("lifecycle: no active OpenSpec changes remain")
		}
	}

	if ctx.Err() != nil {
		return false
	}
	if err := m.deps.closeMilestone(ctx, ms.Number); err != nil {
		m.fail(logger, "lifecycle: failed to close milestone", err, ms.Number)
		return false
	}
	logger.Info("lifecycle: closed completed milestone")
	return true
}

// activeChanges returns the OpenSpec changes referenced by ms (description and
// Feature bodies) that still exist under openspec/changes/ on origin/main.
func (m *lifecycleManager) activeChanges(ctx context.Context, ms github.MilestoneInfo) ([]string, error) {
	issues, err := m.deps.listMilestoneIssues(ctx, ms)
	if err != nil {
		return nil, fmt.Errorf("list milestone issues: %w", err)
	}
	texts := []string{ms.Description}
	for _, iss := range issues {
		if iss.HasLabel(featureLabel) {
			texts = append(texts, iss.Body)
		}
	}
	names := github.ExtractOpenSpecChanges(texts...)
	if len(names) == 0 {
		return nil, nil
	}
	if err := m.deps.syncOriginMain(ctx); err != nil {
		return nil, fmt.Errorf("refresh origin/main: %w", err)
	}
	var active []string
	for _, name := range names {
		ok, err := m.deps.changeExists(ctx, name)
		if err != nil {
			return nil, fmt.Errorf("check openspec/changes/%s: %w", name, err)
		}
		if ok {
			active = append(active, name)
		}
	}
	return active, nil
}

// archive reuses an open archive PR for ms or creates one via the archive
// coder, then waits for it to merge or close.
func (m *lifecycleManager) archive(ctx context.Context, logger *slog.Logger, ms github.MilestoneInfo, changes []string) (runner.PROutcome, error) {
	prURL, err := m.deps.findArchivePR(ctx, ms.Number)
	if err != nil {
		return "", fmt.Errorf("find open archive PR: %w", err)
	}
	if prURL != "" {
		logger.Info("lifecycle: reusing open archive PR", "pr_url", prURL)
	} else {
		logger.Info("lifecycle: archiving active OpenSpec changes", "changes", changes)
		prURL, err = m.deps.runArchive(ctx, ms, changes)
		if err != nil {
			return "", err
		}
		logger.Info("lifecycle: archive PR published", "pr_url", prURL)
	}
	outcome := m.deps.waitForMerge(ctx, prURL)
	logger.Info("lifecycle: archive PR wait completed", "pr_url", prURL, "outcome", outcome)
	return outcome, nil
}

// fail logs err and places Milestone number on cooldown for poll.
func (m *lifecycleManager) fail(logger *slog.Logger, msg string, err error, number int) {
	until := m.clock().Add(m.poll)
	m.cooldowns[number] = until
	logger.Warn(msg, "err", err, "cooldown_until", until.Format(time.RFC3339))
}

// newLifecycleManager wires a lifecycleManager to GitHub, git, and the coder.
func newLifecycleManager(cfg *config.Config, owner, repo, repoRoot, logDir string, poll time.Duration, wm *git.WorktreeManager, logger *slog.Logger) *lifecycleManager {
	return &lifecycleManager{
		autoCloseFeatures:   cfg.AutoCloseFeatures,
		autoCloseMilestone:  cfg.AutoCloseMilestone,
		autoArchiveOpenSpec: cfg.AutoArchiveOpenSpec,
		poll:                poll,
		logger:              logger,
		owner:               owner,
		repo:                repo,
		deps: lifecycleDeps{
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
			listMilestoneIssues: func(ctx context.Context, ms github.MilestoneInfo) ([]github.Issue, error) {
				return github.ListIssuesByMilestone(ctx, owner, repo, ms.Number)
			},
			closeMilestone: func(ctx context.Context, n int) error { return github.CloseMilestone(ctx, owner, repo, n) },
			syncOriginMain: func(ctx context.Context) error { return runner.SyncOriginMain(ctx, repoRoot, logger) },
			changeExists: func(ctx context.Context, name string) (bool, error) {
				return changeExistsOnOriginMain(ctx, repoRoot, name)
			},
			findArchivePR: func(ctx context.Context, n int) (string, error) {
				return github.FindOpenArchivePR(ctx, owner, repo, n)
			},
			runArchive: func(ctx context.Context, ms github.MilestoneInfo, changes []string) (string, error) {
				a := &archiveRunner{cfg: cfg, repoRoot: repoRoot, logDir: logDir, wm: wm, logger: logger}
				return a.run(ctx, ms, changes)
			},
			waitForMerge: func(ctx context.Context, prURL string) runner.PROutcome {
				return runner.WaitForMerge(ctx, prURL, poll, logger)
			},
		},
	}
}

// changeExistsOnOriginMain reports whether directory openspec/changes/<name>
// exists in the origin/main tree of repoRoot.
func changeExistsOnOriginMain(ctx context.Context, repoRoot, name string) (bool, error) {
	out, err := hostcmd.Git(ctx, repoRoot, "ls-tree", "-d", "--name-only",
		"origin/main", "openspec/changes/"+name)
	if err != nil {
		return false, fmt.Errorf("git ls-tree: %w", err)
	}
	return out != "", nil
}

// archiveRunner runs the archive coder in a named worktree and publishes the
// resulting PR from the host.
type archiveRunner struct {
	cfg      *config.Config
	repoRoot string
	logDir   string
	wm       *git.WorktreeManager
	logger   *slog.Logger
}

// archiveWorktreeName returns the named worktree used to archive Milestone n.
func archiveWorktreeName(milestoneNumber int) string {
	return "archive-milestone-" + strconv.Itoa(milestoneNumber)
}

// run prepares worktree archive-milestone-<M>, runs the archive coder,
// publishes its branch spec/archive-milestone-<M> as a PR attached to the
// Milestone, and returns the PR URL. The worktree is always removed.
func (a *archiveRunner) run(ctx context.Context, ms github.MilestoneInfo, changes []string) (string, error) {
	logger := a.logger
	if logger == nil {
		logger = slog.Default()
	}
	branch := github.ArchiveBranchName(ms.Number)
	name := archiveWorktreeName(ms.Number)
	logger = logger.With("milestone", ms.Title, "worktree_name", name)

	prompt, err := buildArchivePrompt(a.cfg, a.repoRoot, ms, changes)
	if err != nil {
		return "", err
	}

	dir, err := a.wm.PrepareNamed(ctx, name)
	defer func() {
		if cerr := a.wm.CleanupNamed(name); cerr != nil {
			logger.Warn("failed to clean up archive worktree", "err", cerr)
		}
	}()
	if err != nil {
		return "", fmt.Errorf("prepare worktree %s: %w", name, err)
	}
	logger.Info("prepared archive worktree", "worktree", dir)

	coder := a.newCoder(name, logger)
	resp, err := coder.Run(ctx, prompt, dir)
	if err != nil {
		return "", fmt.Errorf("archive coder run: %w", err)
	}
	logger.Info("archive coder finished",
		"status", resp.Status,
		"branch", deref(resp.Branch),
		"log_file", resp.LogFile,
		"summary", resp.Summary,
	)
	if resp.Status != "success" {
		return "", fmt.Errorf("archive coder status %q: %s", resp.Status, resp.Summary)
	}
	if got := strings.TrimSpace(deref(resp.Branch)); got != "" && got != branch {
		return "", fmt.Errorf("archive coder used branch %q, want %q", got, branch)
	}
	// Verify the actual checkout is the archive branch, origin is the
	// configured repository and any coder-supplied PR matches before any
	// GitHub write or wait.
	if ctx.Err() != nil {
		return "", fmt.Errorf("archive publication: %w", ctx.Err())
	}
	checkout, suppliedPR, err := runner.VerifyPublication(ctx, runner.PublicationRequest{
		Repo:    a.cfg.Repo,
		WorkDir: dir,
		Branch:  branch,
		PRURL:   deref(resp.PRUrl),
	})
	if err != nil {
		return "", fmt.Errorf("refusing archive publication: %w", err)
	}
	if suppliedPR != nil {
		logger.Info("verified archive PR reported by coder", "pr_url", suppliedPR.URL, "head", checkout.HeadSHA)
		return suppliedPR.URL, nil
	}

	prURL, err := runner.PublishPR(ctx, runner.PublishOptions{
		Repo:          a.cfg.Repo,
		WorkDir:       dir,
		Branch:        checkout.Branch,
		IssueNumber:   0,
		IssueTitle:    "spec: archive OpenSpec changes for " + ms.Title,
		Milestone:     ms.Title,
		Title:         deref(resp.PRTitle),
		Body:          deref(resp.PRBody),
		Summary:       resp.Summary,
		CoderProvider: coder.EffectiveProvider(),
		Logger:        logger,
	})
	if err != nil {
		return "", fmt.Errorf("publish archive PR: %w", err)
	}
	return prURL, nil
}

// newCoder returns the archive coder subprocess using the configured coder
// provider, binary, model and effort.
func (a *archiveRunner) newCoder(runLabel string, logger *slog.Logger) *runner.SubprocessCoder {
	return &runner.SubprocessCoder{
		Provider: a.cfg.Coder.EffectiveProvider(),
		Binary:   a.cfg.Coder.EffectiveBinary(),
		Model:    a.cfg.Coder.Model,
		Effort:   a.cfg.Coder.Effort,
		LogDir:   a.logDir,
		RunLabel: runLabel,
		Logger:   logger,
	}
}

// buildArchivePrompt reads the archive skill from repoRoot and appends the
// Milestone details and the active OpenSpec changes to archive.
func buildArchivePrompt(cfg *config.Config, repoRoot string, ms github.MilestoneInfo, changes []string) (string, error) {
	if cfg == nil {
		return "", errors.New("build archive prompt: nil config")
	}
	skillPath := filepath.Join(repoRoot, cfg.EffectiveArchiveSkill())
	skill, err := os.ReadFile(skillPath)
	if err != nil {
		return "", fmt.Errorf("read archive skill file %s: %w", skillPath, err)
	}

	var sb strings.Builder
	sb.Write(skill)
	sb.WriteString("\n\n---\n\n")
	fmt.Fprintf(&sb, "## Milestone #%d\n\n", ms.Number)
	fmt.Fprintf(&sb, "**Title:** %s\n\n", ms.Title)
	fmt.Fprintf(&sb, "**Archive branch:** %s\n\n", github.ArchiveBranchName(ms.Number))
	fmt.Fprintf(&sb, "**Date:** %s\n\n", time.Now().Format("2006-01-02"))
	sb.WriteString("**Active OpenSpec changes to archive:**\n\n")
	for _, c := range changes {
		fmt.Fprintf(&sb, "- `openspec/changes/%s/`\n", c)
	}
	if d := strings.TrimSpace(ms.Description); d != "" {
		fmt.Fprintf(&sb, "\n**Description:**\n\n%s\n", d)
	}
	return sb.String(), nil
}
