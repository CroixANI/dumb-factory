package delivery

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
	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
)

// ArchiveResumePlan tells the archive runner how to continue after a
// provider quota pause.
type ArchiveResumePlan struct {
	// OpenPR is an archive PR for the Milestone opened meanwhile; the runner
	// returns it instead of running the coder again.
	OpenPR github.ArchivePR
	// Changes are the referenced changes still active on refreshed
	// origin/main; empty means nothing is left to archive.
	Changes []string
}

// ArchiveResumeFunc rechecks the Milestone after a provider quota pause.
// Ineligibility stops the archive, and a confirmed PR identity conflict fails
// the attempt so the Milestone enters the normal failure cooldown.
type ArchiveResumeFunc func(ctx context.Context) (ArchiveResumePlan, error)

// ErrArchiveNotNeeded reports that no referenced OpenSpec change remained
// active on origin/main when an archive resumed after a quota pause.
var ErrArchiveNotNeeded = errors.New("no active OpenSpec changes remain to archive")

// waitForArchiveMerge monitors an archive PR until it is merged or closed.
// Eligible conflicts can be repaired in a fresh worktree. A PR already
// watched elsewhere is observed without attempting a second repair.
func waitForArchiveMerge(ctx context.Context, repo string, pr github.ArchivePR, poll time.Duration, logger *slog.Logger,
	registry *prRegistry, repair *publishedRepair,
) PROutcome {
	prRepo, number, err := github.ParsePRURL(pr.URL)
	if err != nil || !strings.EqualFold(prRepo, repo) || number != pr.Number ||
		pr.MilestoneNumber <= 0 || pr.Branch != github.ArchiveBranchName(pr.MilestoneNumber) || pr.HeadSHA == "" {
		logger.Warn("lifecycle: cannot monitor unverified archive PR", "pr_number", pr.Number)
		return PRClosed
	}
	state := registry.acquire(pr.URL)
	ownsPR := state != nil
	if ownsPR {
		defer registry.release(pr.URL)
	} else {
		state = &prRepairState{}
	}
	if state.externalHead == "" && state.expectedHead != "" && !state.isExpectedHead(pr.HeadSHA) {
		logger.Warn("lifecycle: discovered archive head differs from the tracked head", "pr_url", pr.URL,
			"expected", state.expectedHead, "discovered", pr.HeadSHA)
		return PRClosed
	}
	if state.externalHead == "" {
		state.expectedHead = pr.HeadSHA
	}
	mon := &mergeMonitor{
		repo:       repo,
		prURL:      pr.URL,
		branch:     pr.Branch,
		poll:       poll,
		logger:     logger,
		state:      state,
		snapshot:   github.FetchPRSnapshot,
		branchHead: fetchBranchHead,
		validateSnapshot: func(snap github.PRSnapshot) error {
			head := state.expectedHead
			if state.externalHead != "" && !snap.IsMerged() && git.IsFullCommitSHA(snap.HeadSHA) {
				// Observe the changed branch without adopting its head for repair or merge.
				head = snap.HeadSHA
			}
			return verifyArchiveSnapshot(pr, snap, head)
		},
	}
	if ownsPR {
		var archiveRepair publishedRepair
		if repair != nil {
			archiveRepair = *repair
		}
		archiveRepair.attributed = !pr.PublishedByHost
		var recoveredLabels map[string]struct{}
		if repair != nil {
			mon.onCI = func(ctx context.Context, s github.PRSnapshot, state *prRepairState) (conflictAction, error) {
				if !archiveRepairEligible(pr, s) {
					return conflictAction{}, nil
				}
				if archiveRepair.attributed {
					recoveredLabels, _ = idleRepairLabels(s.Labels)
				}
				ciRepair := archiveRepair
				ciRepair.report = newConflictReporter(logger, hostPRWrites())
				return ciRepair.checkCI(ctx, s, state)
			}
		}
		mon.onConflict = func(ctx context.Context, snap github.PRSnapshot) conflictAction {
			if !archiveRepairEligible(pr, snap) {
				logger.Debug("lifecycle: archive PR is not eligible for conflict repair", "pr_url", pr.URL)
				return conflictAction{}
			}
			if archiveRepair.attributed {
				recoveredLabels, _ = idleRepairLabels(snap.Labels)
			}
			action, err := archiveRepair.repair(ctx, snap, state)
			if err != nil && ctx.Err() == nil {
				logger.Warn("lifecycle: archive conflict repair deferred", "pr_url", pr.URL, "err", err)
			}
			if action.escalate == conflictUnsafe {
				action.escalate = ""
			}
			// A repair moves the run to archiving; once merge monitoring
			// resumes it is waiting for the merge again.
			if !action.stop && ctx.Err() == nil {
				traceFrom(ctx).stage(store.StageWaitingMerge)
			}
			return action
		}
		mon.report = func(ctx context.Context, _ github.PRSnapshot, head string, reason escalationReason) bool {
			return reportArchiveConflict(ctx, logger, repo, pr, head, recoveredLabels, reason)
		}
	}
	return mon.run(ctx).toPROutcome()
}

// archiveRepairEligible checks write admission after the PR identity is verified.
func archiveRepairEligible(pr github.ArchivePR, snap github.PRSnapshot) bool {
	if snap.State != "OPEN" || snap.IsMerged() || !snap.DraftKnown || snap.IsDraft ||
		!snap.LabelsComplete || automationHeld(snap) {
		return false
	}
	labels, attributed := idleRepairLabels(snap.Labels)
	// Host publication proves ownership even if applying the attribution label failed.
	return labels != nil && (pr.PublishedByHost || attributed)
}

// reportArchiveConflict rechecks admission separately for each escalation write.
func reportArchiveConflict(ctx context.Context, logger *slog.Logger, repo string, pr github.ArchivePR, head string, recoveredLabels map[string]struct{}, reason escalationReason) bool {
	// A recovered PR needs agent attribution on every fresh read; one repaired
	// earlier also keeps the labels that proved it.
	publication := publishedPR{repo: repo, url: pr.URL, branch: pr.Branch, recoveredLabels: recoveredLabels}
	return hostPRWrites().reportConflictWithAdmission(ctx, logger, repo, pr.URL, reason, func(snap github.PRSnapshot) bool {
		return verifyArchiveSnapshot(pr, snap, head) == nil && publication.admit(snap, head) == nil &&
			archiveRepairEligible(pr, snap)
	})
}

func verifyArchiveSnapshot(pr github.ArchivePR, snap github.PRSnapshot, head string) error {
	switch {
	case !snap.URLVerified || snap.Number != pr.Number:
		return fmt.Errorf("%w: expected PR #%d", github.ErrArchivePRIdentity, pr.Number)
	case !snap.SameRepo || snap.BaseRefName != "main" || snap.HeadRefName != pr.Branch:
		return fmt.Errorf("%w: expected branch %s in the configured repository targeting main", github.ErrArchivePRIdentity, pr.Branch)
	case snap.MilestoneNumber != pr.MilestoneNumber:
		return fmt.Errorf("%w: expected milestone #%d, got #%d", github.ErrArchivePRIdentity, pr.MilestoneNumber, snap.MilestoneNumber)
	case !git.IsFullCommitSHA(head) || !strings.EqualFold(snap.HeadSHA, head):
		return fmt.Errorf("%w: expected head %s, got %q", github.ErrArchivePRIdentity, head, snap.HeadSHA)
	case !snap.IsMerged() && !snap.IsClosed() && snap.State != "OPEN":
		return fmt.Errorf("%w: unknown PR state %q", github.ErrArchivePRIdentity, snap.State)
	}
	return nil
}

// archiveRunner runs the archive coder in a named worktree and publishes the
// resulting PR from the host.
type archiveRunner struct {
	cfg      *config.Config
	repoRoot string
	logDir   string
	wm       *git.WorktreeManager
	logger   *slog.Logger
	registry *prRegistry
	// gate applies harness quota pauses; nil disables them.
	gate *providerGate
}

// archiveWorktreeName returns the named worktree used to archive Milestone n.
func archiveWorktreeName(milestoneNumber int) string {
	return "archive-milestone-" + strconv.Itoa(milestoneNumber)
}

// run prepares worktree archive-milestone-<M>, runs the archive coder,
// publishes its branch spec/archive-milestone-<M> as a PR attached to the
// Milestone, and returns the PR identity. A quota pause keeps the worktree until
// the archive resumes (see archiveCoderLoop); an archive PR found open after
// the pause is returned without running the coder again. The worktree is
// always removed when run returns.
func (a *archiveRunner) run(ctx context.Context, ms github.MilestoneInfo, changes []string, resume ArchiveResumeFunc) (github.ArchivePR, error) {
	logger := a.logger
	if logger == nil {
		logger = slog.Default()
	}
	branch := github.ArchiveBranchName(ms.Number)
	name := archiveWorktreeName(ms.Number)
	logger = logger.With("milestone", ms.Title, "worktree_name", name)

	build := func(changes []string) (string, error) {
		return buildArchivePrompt(a.cfg, a.repoRoot, ms, changes)
	}
	if _, err := build(changes); err != nil {
		return github.ArchivePR{}, err
	}

	dir, err := a.wm.PrepareNamed(ctx, name)
	var watchedPR string
	defer func() {
		if watchedPR != "" {
			a.registry.release(watchedPR)
		}
	}()
	defer func() {
		if cerr := a.wm.CleanupNamed(name); cerr != nil {
			logger.Warn("failed to clean up archive worktree", "err", cerr)
		}
	}()
	if err != nil {
		return github.ArchivePR{}, fmt.Errorf("prepare worktree %s: %w", name, err)
	}
	logger.Info("prepared archive worktree", "worktree", dir)

	coder := a.newCoder(name, logger)
	configureEdits(coder, a.cfg, a.wm, branch)
	loop := archiveCoderLoop{
		gate:     a.gate,
		coder:    a.gate.gateCoder(coder, roleArchive),
		provider: coder.EffectiveProvider(),
		dir:      dir,
		logger:   logger,
		build:    build,
		resume:   resume,
	}
	res, err := loop.run(ctx, changes)
	if err != nil {
		return github.ArchivePR{}, err
	}
	if res.openPR.Number != 0 {
		logger.Info("reusing archive PR opened during quota pause; not resuming the archive coder", "pr_url", res.openPR.URL)
		return res.openPR, nil
	}
	resp, prompt := res.resp, res.prompt
	logger.Info("archive coder finished",
		"status", resp.Status,
		"branch", deref(resp.Branch),
		"log_file", resp.LogFile,
		"summary", resp.Summary,
	)
	if resp.Status != "success" {
		return github.ArchivePR{}, fmt.Errorf("archive coder status %q: %s", resp.Status, resp.Summary)
	}
	if got := strings.TrimSpace(deref(resp.Branch)); got != "" && got != branch {
		return github.ArchivePR{}, fmt.Errorf("archive coder used branch %q, want %q", got, branch)
	}
	pr, watched, err := a.publishArchive(ctx, logger, ms, dir, prompt, resp, coder, resume)
	watchedPR = watched
	return pr, err
}

// publishArchive verifies the archive coder's result, gates the branch against
// main and returns the supplied or host-created archive PR through publish. Archive-specific policy stays here: PR identity and attribution
// of a supplied PR are admitted before anything is tracked, the PR is never a
// Draft and is never reviewed, the host-created PR has no closing keyword, and
// every outcome maps to an error. watched is the PR acquired in the registry;
// the caller releases it, also when publication stopped after the acquisition.
func (a *archiveRunner) publishArchive(ctx context.Context, logger *slog.Logger, ms github.MilestoneInfo, dir, prompt string,
	resp *runner.CoderResult, coder *runner.SubprocessCoder, resume ArchiveResumeFunc,
) (_ github.ArchivePR, watched string, _ error) {
	branch := github.ArchiveBranchName(ms.Number)
	name := archiveWorktreeName(ms.Number)

	// Verify the actual checkout is the archive branch, origin is the
	// configured repository and any coder-supplied PR matches before any
	// GitHub write or wait.
	if ctx.Err() != nil {
		return github.ArchivePR{}, "", fmt.Errorf("archive publication: %w", ctx.Err())
	}
	checkout, suppliedPR, err := productionPublisher().verifyPublication(ctx, publicationRequest{
		Repo:    a.cfg.Repo,
		WorkDir: dir,
		Branch:  branch,
		PRURL:   deref(resp.PRUrl),
	})
	if err != nil {
		return github.ArchivePR{}, "", fmt.Errorf("refusing archive publication: %w", err)
	}
	// Publish only a head that merges cleanly with refreshed main; a
	// confirmed conflict goes back to the archive coder first.
	repairer := newHostRepairer(a.wm, a.cfg.Repo, dir, checkout.Branch, "OpenSpec archive for "+ms.Title, prompt, logger,
		func(attempt int) runner.Coder {
			return a.gate.gateCoder(a.newCoder(fmt.Sprintf("%s-conflict-%d", name, attempt), logger), roleConflict)
		}).resumeAfterPause(a.gate, archiveRepairRevalidator(resume))
	var supplied github.ArchivePR
	if suppliedPR != nil {
		supplied = github.ArchivePR{
			URL: suppliedPR.URL, Number: suppliedPR.Number, Branch: branch, HeadSHA: checkout.HeadSHA, MilestoneNumber: ms.Number,
		}
		snap, err := github.FetchPRSnapshot(ctx, a.cfg.Repo, supplied.URL)
		if err != nil {
			return github.ArchivePR{}, "", err
		}
		if err := verifyArchiveSnapshot(supplied, snap, checkout.HeadSHA); err != nil {
			return github.ArchivePR{}, "", err
		}
		if !archiveRepairEligible(supplied, snap) {
			return supplied, "", nil
		}
		repairer.recoveredLabels, _ = idleRepairLabels(snap.Labels)
		// The fresh snapshot decides the stage: the PR may have left Draft
		// since it was verified, and the gate must expect the stage it admitted.
		suppliedPR.IsDraft = snap.IsDraft
	}

	published := publish(ctx, publishRequest{
		repo: a.cfg.Repo, workDir: dir, registry: a.registry,
		checkout: checkout, supplied: suppliedPR,
		create: archivePROptions(ms, resp, coder),
	}, repairer)
	watched = published.watched
	switch {
	case published.gateStopped():
		return github.ArchivePR{}, watched, a.archiveGateError(ctx, logger, published, repairer, supplied)
	case errors.Is(published.err, errPRWatched) && published.supplied:
		return github.ArchivePR{}, watched, fmt.Errorf("cannot acquire verified archive PR %s for conflict checks", published.url)
	case errors.Is(published.err, errPRWatched):
		return github.ArchivePR{}, watched, fmt.Errorf("cannot acquire published archive PR %s for monitoring", published.url)
	case published.err != nil:
		return github.ArchivePR{}, watched, fmt.Errorf("publish archive PR: %w", published.err)
	case published.supplied:
		logger.Info("verified archive PR reported by coder", "pr_url", published.url, "head", checkout.HeadSHA)
		supplied.HeadSHA = published.head
		return supplied, watched, nil
	}
	return github.ArchivePR{
		URL: published.url, Number: published.number, Branch: branch, HeadSHA: published.head, MilestoneNumber: ms.Number, PublishedByHost: true,
	}, watched, nil
}

// archiveGateError maps a conflict gate that stopped archive publication to
// the error that fails the attempt, so the Milestone stays open. A supplied PR
// with an unresolved conflict is also reported to humans.
func (a *archiveRunner) archiveGateError(ctx context.Context, logger *slog.Logger, published publication, repairer *conflictRepairer, supplied github.ArchivePR) error {
	switch published.gate {
	case gateCanceled:
		return fmt.Errorf("archive publication: %w", context.Canceled)
	case gatePaused:
		return fmt.Errorf("archive conflict repair stopped by provider quota; milestone stays open: %w", errProviderPaused)
	case gateHeadUnconfirmed:
		return fmt.Errorf("archive publication: %w", errPreviousPRHead)
	case gateBlocked:
		// The PR is not eligible for writes: read and write nothing more.
		return fmt.Errorf("archive publication: %w", errPRWriteBlocked)
	case gateEnded:
		return fmt.Errorf("archive PR %s reached a terminal state: %s", published.url, repairer.ended)
	}
	if repairer.failure == conflictIneligible && repairer.staleErr != nil {
		// The milestone changed while the repair was paused: nothing is
		// reported and the cause keeps its closure semantics.
		return fmt.Errorf("archive conflict repair stopped after quota pause: %w", repairer.staleErr)
	}
	if published.supplied {
		reportArchiveConflict(ctx, logger, a.cfg.Repo, supplied, repairer.expectedHead, repairer.recoveredLabels, repairer.failure)
	}
	return fmt.Errorf("archive branch does not merge cleanly with main: %s", repairer.failure)
}

// newCoder returns the archive coder subprocess using the configured coder
// provider, binary, model and effort.
func (a *archiveRunner) newCoder(runLabel string, logger *slog.Logger) *runner.SubprocessCoder {
	return runner.NewSubprocessCoder(a.cfg.Coder, runner.SubprocessOptions{
		LogDir:   a.logDir,
		RunLabel: runLabel,
		Logger:   logger,
	})
}

// archiveResumeNote is appended to the archive prompt when an archive
// interrupted by a provider quota resumes in the retained worktree.
const archiveResumeNote = `

---

## Resuming after a provider quota pause

A previous run of this archive was interrupted because the coding harness reached its usage limit. The worktree was kept as it was, including any archive branch, commits and uncommitted edits. The list of changes above was refreshed from origin/main after the pause.

Before editing anything:
- Inspect ` + "`git status`" + `, ` + "`git branch --show-current`" + ` and ` + "`git log --oneline origin/main..HEAD`" + `.
- If the archive branch already exists, stay on it; do not recreate it from origin/main.
- Continue from the existing changes. Never reset, stash, clean or discard them.
- Archive only the changes listed above, rerun every required check and commit, then return the structured JSON response.
`

// archiveCoderLoop runs the archive coder in a retained worktree. In
// continuous mode a quota pause (a verified quota failure, or a call skipped
// while the provider is paused) keeps the worktree and its partial edits,
// waits for the shared pause to end and calls resume before running again:
// an ineligible Milestone or a recheck error stops the archive, an open
// archive PR is reused instead of resuming, and the prompt is rebuilt for the
// refreshed active changes. Under --once, without a gate or without resume
// the first outcome is returned.
type archiveCoderLoop struct {
	gate     *providerGate
	coder    runner.Coder
	provider string
	dir      string
	logger   *slog.Logger
	// build returns the archive prompt for changes.
	build  func(changes []string) (string, error)
	resume ArchiveResumeFunc
}

// archiveCoderResult is the outcome of archiveCoderLoop.run: either the
// final coder response with the prompt it ran on, or an open archive PR to
// reuse.
type archiveCoderResult struct {
	resp   *runner.CoderResult
	prompt string
	openPR github.ArchivePR
}

func (l archiveCoderLoop) run(ctx context.Context, changes []string) (archiveCoderResult, error) {
	logger := l.logger
	if logger == nil {
		logger = slog.Default()
	}
	prompt, err := l.build(changes)
	if err != nil {
		return archiveCoderResult{}, err
	}
	attemptPrompt := prompt
	resumed := false
	for attempt := 1; ; attempt++ {
		resp, err := l.coder.Run(ctx, attemptPrompt, l.dir)
		if err == nil {
			return archiveCoderResult{resp: resp, prompt: prompt}, nil
		}
		if !isQuotaPause(err) || l.gate == nil || l.gate.once || l.resume == nil {
			return archiveCoderResult{}, fmt.Errorf("archive coder run: %w", err)
		}
		if err := ctx.Err(); err != nil {
			return archiveCoderResult{}, fmt.Errorf("archive quota pause: %w", err)
		}
		_, interrupted := runner.AsQuotaError(err)
		logger.Warn("archive paused by provider quota; keeping worktree and leaving milestone open",
			"provider", l.provider, "attempt", attempt, "interrupted", interrupted, "worktree", l.dir)
		if err := l.gate.waitAvailable(ctx, l.provider); err != nil {
			return archiveCoderResult{}, fmt.Errorf("archive quota pause: %w", err)
		}
		if _, err := os.Stat(l.dir); err != nil {
			return archiveCoderResult{}, fmt.Errorf("archive worktree lost during quota pause: %w", err)
		}
		plan, err := l.resume(ctx)
		if err != nil {
			return archiveCoderResult{}, fmt.Errorf("recheck milestone after quota pause: %w", err)
		}
		if plan.OpenPR.Number != 0 {
			return archiveCoderResult{openPR: plan.OpenPR}, nil
		}
		if len(plan.Changes) == 0 {
			return archiveCoderResult{}, ErrArchiveNotNeeded
		}
		if prompt, err = l.build(plan.Changes); err != nil {
			return archiveCoderResult{}, err
		}
		// A call skipped before it started changed nothing, but once any
		// attempt was interrupted every later one continues its work.
		resumed = resumed || interrupted
		attemptPrompt = prompt
		if resumed {
			attemptPrompt += archiveResumeNote
		}
		logger.Info("resuming archive after quota pause", "provider", l.provider, "attempt", attempt+1, "changes", plan.Changes)
	}
}

// archiveRepairRevalidator adapts the post-pause milestone recheck for an
// archive conflict repair that was interrupted before the archive PR was
// published. An open archive PR or nothing left to archive means the work is
// no longer ours to continue; a failed recheck stops it as well, like an
// interrupted archive coder. A nil resume skips the check.
func archiveRepairRevalidator(resume ArchiveResumeFunc) func(ctx context.Context) error {
	if resume == nil {
		return nil
	}
	return func(ctx context.Context) error {
		plan, err := resume(ctx)
		switch {
		case ctx.Err() != nil:
			return ctx.Err()
		case err != nil:
			return fmt.Errorf("%w: recheck milestone: %w", errImplementationStale, err)
		case plan.OpenPR.Number != 0:
			return fmt.Errorf("%w: archive PR %s is already open", errImplementationStale, plan.OpenPR.URL)
		case len(plan.Changes) == 0:
			return fmt.Errorf("%w: %w", errImplementationStale, ErrArchiveNotNeeded)
		}
		return nil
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
	sb.WriteString("Use the supplied date for archive paths and native file reads to check the specs.\n\n")
	sb.WriteString("**Active OpenSpec changes to archive:**\n\n")
	for _, c := range changes {
		fmt.Fprintf(&sb, "- `openspec/changes/%s/`\n", c)
	}
	if d := strings.TrimSpace(ms.Description); d != "" {
		fmt.Fprintf(&sb, "\n**Description:**\n\n%s\n", d)
	}
	return sb.String(), nil
}
