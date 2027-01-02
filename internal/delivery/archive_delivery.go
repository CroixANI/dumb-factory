package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/git"
	"dumb-factory/internal/github"
	"dumb-factory/internal/prompts"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/shutdown"
	"dumb-factory/internal/store"
)

type ArchiveResumePlan struct {
	OpenPR  github.ArchivePR
	Changes []string
}

type ArchiveResumeFunc func(ctx context.Context) (ArchiveResumePlan, error)

var ErrArchiveNotNeeded = errors.New("no active OpenSpec changes remain to archive")

func (d *Delivery) WaitArchiveMerge(ctx context.Context, pr github.ArchivePR) PROutcome {
	repo, logger, registry := d.cfg.Repo, d.logger, d.registry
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
	updating := state.update.pending(state.expectedHead)
	if state.externalHead == "" && state.expectedHead != "" && !state.isExpectedHead(pr.HeadSHA) && !updating {
		logger.Warn("lifecycle: discovered archive head differs from the tracked head", "pr_url", pr.URL,
			"expected", state.expectedHead, "discovered", pr.HeadSHA)
		return PRClosed
	}
	if state.externalHead == "" && !updating {
		state.expectedHead = pr.HeadSHA
	}
	return d.archiveMonitor(pr, state, ownsPR).run(ctx).toPROutcome()
}

func (d *Delivery) archiveMonitor(pr github.ArchivePR, state *prRepairState, ownsPR bool) *mergeMonitor {
	repo, logger, repair := d.cfg.Repo, d.logger, d.repair
	mon := &mergeMonitor{
		mergeObserver: mergeObserver{
			repo: repo, prURL: pr.URL, branch: pr.Branch, poll: d.worker.poll, minRetry: d.worker.minRetry,
			state: state, snapshot: github.FetchPRSnapshot,
			validateSnapshot: func(snap github.PRSnapshot) error {
				head := state.expectedHead
				if state.externalHead != "" && !snap.IsMerged() && git.IsFullCommitSHA(snap.HeadSHA) {
					head = snap.HeadSHA
				}
				return verifyArchiveSnapshot(pr, snap, head)
			},
		},
		logger: logger, branchHead: fetchBranchHead,
	}
	if ownsPR {
		var archiveRepair publishedRepair
		if repair != nil {
			archiveRepair = *repair
			mon.updates = repair.updates
			mon.updatable = func(snap github.PRSnapshot) bool { return archiveRepairEligible(pr, snap) }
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
			if !action.stop && ctx.Err() == nil {
				traceFrom(ctx).stage(store.StageWaitingMerge)
			}
			return action
		}
		mon.report = func(ctx context.Context, _ github.PRSnapshot, head string, reason escalationReason) bool {
			return reportArchiveConflict(ctx, logger, repo, pr, head, recoveredLabels, reason)
		}
	}
	return mon
}

func archiveRepairEligible(pr github.ArchivePR, snap github.PRSnapshot) bool {
	if snap.State != "OPEN" || snap.IsMerged() || !snap.DraftKnown || snap.IsDraft ||
		!snap.LabelsComplete || AutomationHeld(snap) {
		return false
	}
	labels, attributed := idleRepairLabels(snap.Labels)
	return labels != nil && (pr.PublishedByHost || attributed)
}

func reportArchiveConflict(ctx context.Context, logger *slog.Logger, repo string, pr github.ArchivePR, head string, recoveredLabels map[string]struct{}, reason escalationReason) bool {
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

type archiveRunner struct {
	cfg      *config.Config
	repoRoot string
	logDir   string
	wm       *git.WorktreeManager
	logger   *slog.Logger
	registry *prRegistry
	gate     *providerGate
	now      func() time.Time
	comparer *archivePlanComparer
}

func archiveWorktreeName(milestoneNumber int) string {
	return "archive-milestone-" + strconv.Itoa(milestoneNumber)
}

func (a *archiveRunner) run(ctx context.Context, ms github.MilestoneInfo, changes []string, resume ArchiveResumeFunc) (github.ArchivePR, error) {
	logger := a.logger
	if logger == nil {
		logger = slog.Default()
	}
	branch := github.ArchiveBranchName(ms.Number)
	name := archiveWorktreeName(ms.Number)
	logger = logger.With("milestone", ms.Title, "worktree_name", name)

	now := a.now
	if now == nil {
		now = time.Now
	}
	build := func(changes []string) (archiveRender, error) {
		return buildArchivePrompt(logger, a.cfg, a.repoRoot, ms, changes, now())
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
	base, err := git.NewChecker(nil).ResolveCommit(ctx, dir, "HEAD")
	if err != nil {
		return github.ArchivePR{}, fmt.Errorf("read the base of worktree %s: %w", name, err)
	}
	logger.Info("prepared archive worktree", "worktree", dir, "base", base)

	coder := a.newCoder(name, logger)
	edits := configureEdits(coder, a.cfg, a.wm, branch)
	edits.Expect("", base)
	loop := archiveCoderLoop{
		gate:     a.gate,
		coder:    a.gate.gateCoder(coder, roleArchive),
		provider: coder.EffectiveProvider(),
		dir:      dir,
		logger:   logger,
		build:    build,
		resume:   resume,
		collect:  edits.ImplementationSnapshot,
		evidence: edits,
		verifyFresh: func() error {
			return keepMovedCheckout(a.wm, logger, a.cfg.Repo, dir, edits.Branch(), base)
		},
	}
	res, err := loop.run(context.WithValue(ctx, launchArchiveKey{}, ms), changes)
	if errors.Is(err, git.ErrCheckoutMoved) || errors.Is(err, errCheckoutUnsafe) {
		err = refuseCheckout(a.wm, logger, dir, err)
	}
	if err != nil {
		return github.ArchivePR{}, err
	}
	if res.openPR.Number != 0 {
		logger.Info("reusing archive PR opened during quota pause; not resuming the archive coder", "pr_url", res.openPR.URL)
		return res.openPR, nil
	}
	if res.coder != nil {
		coder = coder.WithAgent(*res.coder)
	}
	resp, prompt := res.resp, res.prompt
	logger.Info("archive coder finished",
		"status", resp.Status,
		"branch", deref(resp.Branch),
		"log_file", resp.LogFile,
		"summary", resp.Summary,
		"archive_date", res.attempt.assignment.date,
		"changes", res.attempt.assignment.changes,
		"resumed", res.attempt.resumed,
		"base", res.attempt.baseSHA,
		"committed", res.attempt.committedSHA,
		"commit_evidence", res.attempt.hasCommit(),
	)
	if resp.Status != "success" {
		return github.ArchivePR{}, fmt.Errorf("archive coder status %q: %s", resp.Status, resp.Summary)
	}
	if got := strings.TrimSpace(deref(resp.Branch)); got != "" && got != branch {
		return github.ArchivePR{}, fmt.Errorf("archive coder used branch %q, want %q", got, branch)
	}
	pr, watched, err := a.publishArchive(ctx, logger, ms, dir, prompt, resp, res.attempt, coder, resume)
	watchedPR = watched
	return pr, err
}

func (a *archiveRunner) publishArchive(ctx context.Context, logger *slog.Logger, ms github.MilestoneInfo, dir, prompt string,
	resp *runner.CoderResult, attempt archiveAttempt, coder *runner.SubprocessCoder, resume ArchiveResumeFunc,
) (_ github.ArchivePR, watched string, _ error) {
	branch := github.ArchiveBranchName(ms.Number)
	name := archiveWorktreeName(ms.Number)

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
	a.observeArchivePlan(ctx, logger, comparisonTarget{milestone: ms.Number}, attempt, checkout.HeadSHA)
	repairer := newHostRepairer(a.wm, a.cfg.Repo, dir, checkout.Branch, "OpenSpec archive for "+ms.Title, archiveTaskPrompts(prompt), logger,
		func(attempt int) runner.Coder {
			return a.gate.gateCoder(a.newCoder(fmt.Sprintf("%s-conflict-%d", name, attempt), logger), roleConflict)
		}).resumeAfterPause(a.gate, archiveRepairRevalidator(resume))
	repairer.provider = coder.EffectiveProvider()
	repairer.handoff = &issueWorker{cfg: a.cfg, wm: a.wm}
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

func (a *archiveRunner) archiveGateError(ctx context.Context, logger *slog.Logger, published publication, repairer *conflictRepairer, supplied github.ArchivePR) error {
	switch published.gate {
	case gateCanceled:
		return fmt.Errorf("archive publication: %w", context.Canceled)
	case gatePaused:
		return fmt.Errorf("archive conflict repair stopped by provider quota; milestone stays open: %w", errProviderPaused)
	case gateHeadUnconfirmed:
		return fmt.Errorf("archive publication: %w", errPreviousPRHead)
	case gateBlocked:
		return fmt.Errorf("archive publication: %w", errPRWriteBlocked)
	case gateEnded:
		return fmt.Errorf("archive PR %s reached a terminal state: %s", published.url, repairer.ended)
	}
	if repairer.failure == conflictIneligible && repairer.staleErr != nil {
		return fmt.Errorf("archive conflict repair stopped after quota pause: %w", repairer.staleErr)
	}
	if published.supplied {
		reportArchiveConflict(ctx, logger, a.cfg.Repo, supplied, repairer.expectedHead, repairer.recoveredLabels, repairer.failure)
	}
	return fmt.Errorf("archive branch does not merge cleanly with main: %s", repairer.failure)
}

func (a *archiveRunner) newCoder(runLabel string, logger *slog.Logger) *runner.SubprocessCoder {
	coder := a.gate.newSubprocessCoder(a.cfg.Coder, runner.SubprocessOptions{
		LogDir:        a.logDir,
		RunLabel:      runLabel,
		Logger:        logger,
		CheckPrograms: a.cfg.Repository.CheckPrograms(),
	})
	coder.Timeout = a.cfg.EffectiveCoderTimeout()
	return coder
}

type archiveCoderLoop struct {
	gate     *providerGate
	coder    runner.Coder
	provider string
	dir      string
	logger   *slog.Logger
	build    func(changes []string) (archiveRender, error)
	resume   ArchiveResumeFunc
	collect  implementationSnapshot
	evidence archiveCommitEvidence

	verifyFresh func() error
}

type archiveAssignment struct {
	date    string
	changes []string
}

type archiveRender struct {
	prompt     string
	assignment archiveAssignment
}

type archiveCommitEvidence interface {
	BaseHead() string
	CommittedHead() string
}

type archiveAttempt struct {
	assignment   archiveAssignment
	resumed      bool
	baseSHA      string
	committedSHA string
}

func (a archiveAttempt) hasCommit() bool {
	return a.baseSHA != "" && a.committedSHA != "" && a.baseSHA != a.committedSHA
}

type archiveCoderResult struct {
	resp    *runner.CoderResult
	prompt  string
	openPR  github.ArchivePR
	attempt archiveAttempt
	coder   *config.AgentConfig
}

func (l archiveCoderLoop) bindAttempt(assignment archiveAssignment, resumed bool) archiveAttempt {
	return bindArchiveAttempt(l.evidence, assignment, resumed)
}

func bindArchiveAttempt(evidence archiveCommitEvidence, assignment archiveAssignment, resumed bool) archiveAttempt {
	attempt := archiveAttempt{assignment: assignment, resumed: resumed}
	if evidence == nil {
		return attempt
	}
	base, committed := evidence.BaseHead(), evidence.CommittedHead()
	if git.IsFullCommitSHA(base) {
		attempt.baseSHA = strings.ToLower(base)
	}
	if git.IsFullCommitSHA(committed) {
		attempt.committedSHA = strings.ToLower(committed)
	}
	return attempt
}

func (l archiveCoderLoop) run(ctx context.Context, changes []string) (archiveCoderResult, error) {
	logger := l.logger
	if logger == nil {
		logger = slog.Default()
	}
	render, err := l.build(changes)
	if err != nil {
		return archiveCoderResult{}, err
	}
	prompt := render.prompt
	attemptPrompt := prompt
	resumed, waitedFresh := false, false
	defer func() {
		if waitedFresh && l.verifyFresh != nil {
			_ = l.verifyFresh()
		}
	}()
	turn := l.gate.headlessCoderTurn(ctx)
	for attempt := 1; ; attempt++ {
		if turn.refresh() {
			logCoderChange(logger, turn.agent, l.dir)
		}
		provider := turn.provider(l.provider)
		resp, err := l.coder.Run(turn.enter(ctx), attemptPrompt, l.dir)
		waitedFresh = false
		if err == nil {
			result := archiveCoderResult{resp: resp, prompt: prompt, attempt: l.bindAttempt(render.assignment, resumed)}
			if turn != nil {
				result.coder = &turn.agent
			}
			return result, nil
		}
		if writersMayRun(err) {
			return archiveCoderResult{}, fmt.Errorf("archive coder run: %w: %w: %w", errCheckoutUnsafe, errWritersMayRun, err)
		}
		changed := errors.Is(err, errCoderChanged)
		if (!changed && !isQuotaPause(err)) || l.gate == nil || l.gate.once || l.resume == nil {
			return archiveCoderResult{}, fmt.Errorf("archive coder run: %w", err)
		}
		_, interrupted := runner.AsQuotaError(err)
		resumed = resumed || interrupted
		waitedFresh = !resumed
		if err := ctx.Err(); err != nil {
			return archiveCoderResult{}, fmt.Errorf("archive quota pause: %w", err)
		}
		if changed {
			logger.Info("coder settings changed before launch; rechecking the archive", "attempt", attempt, "worktree", l.dir)
		} else {
			logger.Warn("archive paused by provider quota; keeping worktree and leaving milestone open",
				"provider", provider, "attempt", attempt, "interrupted", interrupted, "worktree", l.dir)
			if err := l.gate.waitAvailable(turn.enter(ctx), provider); err != nil {
				return archiveCoderResult{}, fmt.Errorf("archive quota pause: %w", err)
			}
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
		if render, err = l.build(plan.Changes); err != nil {
			return archiveCoderResult{}, err
		}
		prompt = render.prompt
		traceFrom(ctx).archiveChanges(plan.Changes)
		if waitedFresh && l.verifyFresh != nil {
			if err := l.verifyFresh(); err != nil {
				waitedFresh = false
				return archiveCoderResult{}, err
			}
		}
		attemptPrompt = prompt
		if resumed {
			snapshot, err := collectEditSnapshot(ctx, l.dir, l.collect, "archive")
			if shutdown.IsStopped(err) || ctx.Err() != nil {
				return archiveCoderResult{}, errors.Join(err, ctx.Err())
			}
			if err != nil {
				return archiveCoderResult{}, fmt.Errorf("%w: %w", errCheckoutUnsafe, err)
			}
			attemptPrompt += prompts.ResumeArchive(snapshot)
		}
		logger.Info("resuming archive after quota pause", "provider", turn.provider(l.provider), "attempt", attempt+1, "changes", plan.Changes)
	}
}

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

func buildArchivePrompt(logger *slog.Logger, cfg *config.Config, repoRoot string, ms github.MilestoneInfo, changes []string, now time.Time) (archiveRender, error) {
	if cfg == nil {
		return archiveRender{}, errors.New("build archive prompt: nil config")
	}
	skill, err := resolveProcedure(logger, cfg, repoRoot, config.RoleArchive)
	if err != nil {
		return archiveRender{}, fmt.Errorf("read archive skill file: %w", err)
	}
	assignment := archiveAssignment{date: now.Format("2006-01-02"), changes: slices.Clone(changes)}
	slices.Sort(assignment.changes)
	prompt := prompts.Archive{Skill: skill, Number: ms.Number, Title: ms.Title, Branch: github.ArchiveBranchName(ms.Number),
		Date: assignment.date, Changes: assignment.changes, Description: strings.TrimSpace(ms.Description)}.Render()
	return archiveRender{prompt: prompt, assignment: assignment}, nil
}
