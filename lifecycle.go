package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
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
	// getMilestone returns the current state of a Milestone by number.
	getMilestone func(ctx context.Context, number int) (github.MilestoneInfo, error)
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
	// passFailed records an operational failure in the current onIdle pass.
	passFailed bool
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
// should re-evaluate work immediately, and whether an operational failure (a
// failed query, archive or write) occurred. Cancellation is not a failure.
func (m *lifecycleManager) onIdle(ctx context.Context) idleResult {
	m.passFailed = false
	changed := m.reconcile(ctx)
	return idleResult{changed: changed, failed: m.passFailed && ctx.Err() == nil}
}

// reconcile runs the enabled reconciliation steps and reports whether any
// GitHub state was changed.
func (m *lifecycleManager) reconcile(ctx context.Context) bool {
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
		m.passFailed = true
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
				m.passFailed = true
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
			m.passFailed = true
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
		m.passFailed = true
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

// errMilestoneIneligible marks a refreshed Milestone that must not be closed
// in this pass (closed, renamed or no longer complete).
var errMilestoneIneligible = errors.New("milestone no longer eligible for closure")

// reconcileMilestone archives active OpenSpec changes (when enabled) and
// closes ms. Immediately before closure it refreshes the Milestone and its
// issues and, when archiving is enabled, verifies on a refreshed origin/main
// that every originally and newly referenced change is archived. It reports
// whether ms was closed.
func (m *lifecycleManager) reconcileMilestone(ctx context.Context, ms github.MilestoneInfo) bool {
	logger := m.log().With("milestone", ms.Title, "milestone_number", ms.Number)

	var referenced []string
	archived := false
	if m.autoArchiveOpenSpec {
		refs, active, err := m.activeChanges(ctx, ms)
		referenced = refs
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
				archived = true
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

	fresh, issues, ok := m.recheck(ctx, logger, ms)
	if !ok {
		return false
	}
	if m.autoArchiveOpenSpec {
		current := github.ExtractOpenSpecChanges(changeTexts(fresh, issues)...)
		names := unionStrings(referenced, current)
		// Verify on a refreshed origin/main after an archive merge or when
		// new changes became referenced since the first resolution.
		if archived || len(names) > len(referenced) {
			remaining, err := m.existingChanges(ctx, names)
			if err != nil {
				if ctx.Err() != nil {
					return false
				}
				m.fail(logger, "lifecycle: failed to verify archived OpenSpec changes; leaving milestone open", err, ms.Number)
				return false
			}
			if len(remaining) > 0 {
				m.fail(logger, "lifecycle: OpenSpec changes remain after archive; leaving milestone open",
					fmt.Errorf("active changes on origin/main: %s", strings.Join(remaining, ", ")), ms.Number)
				return false
			}
			// The verification refreshed origin/main; recheck the
			// Milestone so the eligibility check stays adjacent to closure.
			final, finalIssues, ok := m.recheck(ctx, logger, ms)
			if !ok {
				return false
			}
			// A new reference needs its own archive check. Defer to the
			// next pass so concurrent edits cannot cause an unbounded loop.
			latest := github.ExtractOpenSpecChanges(changeTexts(final, finalIssues)...)
			if len(unionStrings(names, latest)) > len(names) {
				logger.Info("lifecycle: OpenSpec references changed during verification; leaving milestone open")
				return false
			}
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

// recheck refreshes ms and its issues and reports whether ms is still
// eligible for closure. Refresh failures place ms on cooldown; a Milestone
// that changed state is skipped and re-evaluated in a later pass.
func (m *lifecycleManager) recheck(ctx context.Context, logger *slog.Logger, ms github.MilestoneInfo) (github.MilestoneInfo, []github.Issue, bool) {
	if ctx.Err() != nil {
		return github.MilestoneInfo{}, nil, false
	}
	fresh, issues, err := m.refreshMilestone(ctx, ms)
	if err == nil {
		return fresh, issues, true
	}
	if ctx.Err() != nil {
		return github.MilestoneInfo{}, nil, false
	}
	if errors.Is(err, errMilestoneIneligible) {
		logger.Info("lifecycle: milestone changed before closure; leaving it open", "reason", err)
		return github.MilestoneInfo{}, nil, false
	}
	m.fail(logger, "lifecycle: failed to refresh milestone before closure; leaving it open", err, ms.Number)
	return github.MilestoneInfo{}, nil, false
}

// refreshMilestone fetches the current state of ms and its issues. It returns
// an error wrapping errMilestoneIneligible when ms was closed, renamed, lost
// its release title, gained open issues or has no closed issue.
func (m *lifecycleManager) refreshMilestone(ctx context.Context, ms github.MilestoneInfo) (github.MilestoneInfo, []github.Issue, error) {
	if m.deps.getMilestone == nil {
		return github.MilestoneInfo{}, nil, errors.New("milestone refresh unavailable")
	}
	fresh, err := m.deps.getMilestone(ctx, ms.Number)
	if err != nil {
		return github.MilestoneInfo{}, nil, fmt.Errorf("refresh milestone: %w", err)
	}
	switch {
	case !strings.EqualFold(strings.TrimSpace(fresh.State), "open"):
		return fresh, nil, fmt.Errorf("%w: state %q", errMilestoneIneligible, fresh.State)
	case !strings.HasPrefix(strings.TrimSpace(fresh.Title), github.ReleaseMilestonePrefix):
		return fresh, nil, fmt.Errorf("%w: title %q is not a release title", errMilestoneIneligible, fresh.Title)
	case fresh.Title != ms.Title:
		return fresh, nil, fmt.Errorf("%w: renamed to %q", errMilestoneIneligible, fresh.Title)
	case fresh.OpenIssues > 0 || fresh.ClosedIssues == 0:
		return fresh, nil, fmt.Errorf("%w: %d open and %d closed issues",
			errMilestoneIneligible, fresh.OpenIssues, fresh.ClosedIssues)
	}
	issues, err := m.deps.listMilestoneIssues(ctx, fresh)
	if err != nil {
		return github.MilestoneInfo{}, nil, fmt.Errorf("refresh milestone issues: %w", err)
	}
	var open []int
	closed := 0
	for _, iss := range issues {
		if strings.EqualFold(iss.State, "CLOSED") {
			closed++
		} else {
			open = append(open, iss.Number)
		}
	}
	if len(open) > 0 {
		return fresh, nil, fmt.Errorf("%w: open issues %v", errMilestoneIneligible, open)
	}
	if closed == 0 {
		return fresh, nil, fmt.Errorf("%w: no closed issues", errMilestoneIneligible)
	}
	return fresh, issues, nil
}

// activeChanges returns the OpenSpec changes referenced by ms (description and
// Feature bodies) and the subset that still exists under openspec/changes/ on
// origin/main.
func (m *lifecycleManager) activeChanges(ctx context.Context, ms github.MilestoneInfo) (referenced, active []string, err error) {
	issues, err := m.deps.listMilestoneIssues(ctx, ms)
	if err != nil {
		return nil, nil, fmt.Errorf("list milestone issues: %w", err)
	}
	referenced = github.ExtractOpenSpecChanges(changeTexts(ms, issues)...)
	if len(referenced) == 0 {
		return nil, nil, nil
	}
	active, err = m.existingChanges(ctx, referenced)
	if err != nil {
		return referenced, nil, err
	}
	return referenced, active, nil
}

// existingChanges refreshes origin/main and returns the names whose
// openspec/changes/<name> directory still exists there.
func (m *lifecycleManager) existingChanges(ctx context.Context, names []string) ([]string, error) {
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

// changeTexts returns the texts that may reference OpenSpec changes for ms:
// its description and the bodies of its Feature issues.
func changeTexts(ms github.MilestoneInfo, issues []github.Issue) []string {
	texts := []string{ms.Description}
	for _, iss := range issues {
		if iss.HasLabel(featureLabel) {
			texts = append(texts, iss.Body)
		}
	}
	return texts
}

// unionStrings returns the sorted unique union of a and b.
func unionStrings(a, b []string) []string {
	seen := make(map[string]bool, len(a)+len(b))
	var out []string
	for _, list := range [][]string{a, b} {
		for _, s := range list {
			if !seen[s] {
				seen[s] = true
				out = append(out, s)
			}
		}
	}
	sort.Strings(out)
	return out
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

// fail logs err, marks the pass as failed and places Milestone number on
// cooldown for poll.
func (m *lifecycleManager) fail(logger *slog.Logger, msg string, err error, number int) {
	m.passFailed = true
	until := m.clock().Add(m.poll)
	m.cooldowns[number] = until
	logger.Warn(msg, "err", err, "cooldown_until", until.Format(time.RFC3339))
}

// newLifecycleManager wires a lifecycleManager to GitHub, git, and the coder.
func newLifecycleManager(cfg *config.Config, owner, repo, repoRoot, logDir string, poll time.Duration, wm *git.WorktreeManager,
	logger *slog.Logger, registry *prRegistry, repair *publishedRepair, gate *providerGate,
) *lifecycleManager {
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
			getMilestone: func(ctx context.Context, n int) (github.MilestoneInfo, error) {
				return github.GetMilestone(ctx, owner, repo, n)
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
				a := &archiveRunner{cfg: cfg, repoRoot: repoRoot, logDir: logDir, wm: wm, logger: logger, gate: gate}
				return a.run(ctx, ms, changes)
			},
			waitForMerge: func(ctx context.Context, prURL string) runner.PROutcome {
				return waitForArchiveMerge(ctx, cfg.Repo, prURL, poll, logger, registry, repair)
			},
		},
	}
}

// waitForArchiveMerge monitors an archive PR until it is merged or closed.
// A confirmed conflict is repaired in a fresh worktree of the archive branch
// and pushed without force; unsafe or exhausted repairs are reported on the
// PR and end the wait without merge. A PR already watched elsewhere is only
// waited on, never repaired twice.
func waitForArchiveMerge(ctx context.Context, repo, prURL string, poll time.Duration, logger *slog.Logger,
	registry *prRegistry, repair *publishedRepair,
) runner.PROutcome {
	if !registry.acquire(prURL) {
		return runner.WaitForMerge(ctx, prURL, poll, logger)
	}
	defer registry.release(prURL)
	branch := ""
	mon := &mergeMonitor{
		repo:     repo,
		prURL:    prURL,
		poll:     poll,
		logger:   logger,
		snapshot: runner.FetchPRSnapshot,
		onConflict: func(ctx context.Context, snap runner.PRSnapshot) conflictAction {
			action, err := repair.repair(ctx, snap)
			if err != nil && ctx.Err() == nil {
				logger.Warn("lifecycle: archive conflict repair deferred", "pr_url", prURL, "err", err)
			}
			return action
		},
		report: func(ctx context.Context, reason escalationReason) {
			escalateConflict(ctx, logger, repo, prURL, reason, runner.CommentPR, runner.AddPRLabel)
		},
	}
	// The archive branch name is deterministic but the PR may have been
	// reused; bind the monitor to the head branch GitHub reports first.
	mon.snapshot = func(ctx context.Context, repo, prURL string) (runner.PRSnapshot, error) {
		snap, err := runner.FetchPRSnapshot(ctx, repo, prURL)
		if err == nil && branch == "" && isArchiveBranch(snap.HeadRefName) {
			branch = snap.HeadRefName
			mon.branch = branch
		}
		return snap, err
	}
	return mon.run(ctx).toPROutcome()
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
	// gate applies harness quota pauses; nil disables them.
	gate *providerGate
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
	resp, err := a.gate.gateCoder(coder, roleArchive).Run(ctx, prompt, dir)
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
	// Publish only a head that merges cleanly with refreshed main; a
	// confirmed conflict goes back to the archive coder first.
	repairer := newHostRepairer(a.cfg.Repo, dir, checkout.Branch, "OpenSpec archive for "+ms.Title, prompt, logger,
		func(attempt int) runner.Coder {
			return a.gate.gateCoder(a.newCoder(fmt.Sprintf("%s-conflict-%d", name, attempt), logger), roleConflict)
		})
	if suppliedPR != nil {
		repairer.prURL = suppliedPR.URL
	}
	switch gate := repairer.ensureClean(ctx, nil); gate {
	case gateClean, gateRepaired:
	case gateCanceled:
		return "", fmt.Errorf("archive publication: %w", context.Canceled)
	default:
		if suppliedPR != nil {
			escalateConflict(ctx, logger, a.cfg.Repo, suppliedPR.URL, repairer.failure, runner.CommentPR, runner.AddPRLabel)
		}
		return "", fmt.Errorf("archive branch does not merge cleanly with main: %s", repairer.failure)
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
