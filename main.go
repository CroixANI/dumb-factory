// dumb-factory: a terminal agent that finds unblocked GitHub issues,
// runs a coder (e.g. claude) on each one, then waits for the PR to merge.
//
// Wiring, signal handling, and the worker pool coordinator live here.
// All domain logic is in internal/: config, git, github, runner.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/git"
	"dumb-factory/internal/github"
	"dumb-factory/internal/hostcmd"
	"dumb-factory/internal/runner"
)

func main() {
	os.Exit(run())
}

// run wires configuration, the worktree manager and the worker pool, and
// returns the process exit code. Keeping it separate from main lets deferred
// cleanup (worktree manager Close, signal stop) run before os.Exit.
func run() int {
	configFlag := flag.String("config", config.DefaultConfigPath, "path to config file")
	debugFlag := flag.Bool("debug", false, "enable debug logging")
	onceFlag := flag.Bool("once", false, "process a single batch of up to slots workable issues and exit")
	slotsFlag := flag.Int("slots", 0, "number of concurrent worker slots (overrides config slots; must be >= 1)")
	flag.Parse()

	level := slog.LevelInfo
	if *debugFlag {
		level = slog.LevelDebug
	}
	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: level}))
	slog.SetDefault(logger)

	slotsSet := false
	flag.Visit(func(f *flag.Flag) {
		if f.Name == "slots" {
			slotsSet = true
		}
	})
	if slotsSet && *slotsFlag <= 0 {
		logger.Error("invalid --slots value; must be >= 1", "slots", *slotsFlag)
		return 2
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	cfgPath := config.ExpandHome(*configFlag)

	cfg, err := config.Load(cfgPath)
	if err != nil {
		logger.Error("failed to load config", "path", cfgPath, "err", err)
		return 1
	}
	if cfg == nil {
		cfg, err = config.RunSetup(cfgPath)
		if err != nil {
			logger.Error("setup failed", "path", cfgPath, "err", err)
			return 1
		}
	}

	slots, err := resolveSlots(*slotsFlag, slotsSet, cfg)
	if err != nil {
		logger.Error("invalid slot count", "err", err)
		return 2
	}

	repoRoot := gitRepoRoot(ctx)

	owner, repo, found := strings.Cut(cfg.Repo, "/")
	if !found || owner == "" || repo == "" {
		logger.Error("invalid repo format; expected owner/repo", "repo", cfg.Repo)
		return 1
	}

	poll := time.Duration(cfg.EffectivePollInterval()) * time.Second
	logDir := cfg.EffectiveLogDir()

	wm, err := git.NewWorktreeManager(repoRoot, owner, repo)
	if err != nil {
		logger.Error("failed to create runtime directory", "repo_root", repoRoot, "err", err)
		return 1
	}
	defer func() {
		if err := wm.Close(); err != nil {
			logger.Warn("failed to remove runtime directory", "runtime_dir", wm.RuntimeRoot(), "err", err)
		} else {
			logger.Info("removed runtime directory", "runtime_dir", wm.RuntimeRoot())
		}
	}()
	if err := wm.Prune(); err != nil {
		logger.Warn("startup git worktree prune failed", "repo_root", repoRoot, "err", err)
	}

	logger.Info("dumb-factory started",
		"repo", cfg.Repo,
		"coder", cfg.Coder.EffectiveBinary(),
		"coder_provider", cfg.Coder.EffectiveProvider(),
		"coder_model", cfg.Coder.Model,
		"coder_effort", cfg.Coder.Effort,
		"reviewer_enabled", cfg.Reviewer.Enabled(),
		"workflow_skill", cfg.WorkflowSkill,
		"repo_root", repoRoot,
		"runtime_dir", wm.RuntimeRoot(),
		"poll_interval", poll.String(),
		"issue_label", cfg.IssueLabel,
		"log_dir", logDir,
		"slots", slots,
		"once", *onceFlag,
		"auto_close_features", cfg.AutoCloseFeatures,
		"auto_close_milestone", cfg.AutoCloseMilestone,
		"auto_archive_openspec", cfg.AutoArchiveOpenSpec,
		"archive_skill", cfg.EffectiveArchiveSkill(),
		"debug", *debugFlag,
	)
	if cfg.Reviewer.Enabled() {
		logger.Info("automated PR review enabled",
			"reviewer", cfg.Reviewer.EffectiveBinary(),
			"reviewer_provider", cfg.Reviewer.EffectiveProvider(),
			"reviewer_model", cfg.Reviewer.Model,
			"reviewer_effort", cfg.Reviewer.Effort,
			"review_skill", cfg.Reviewer.EffectiveSkill(),
			"max_rounds", cfg.Reviewer.EffectiveMaxRounds(),
		)
	}

	w := &issueWorker{
		cfg:      cfg,
		repoRoot: repoRoot,
		logDir:   logDir,
		poll:     poll,
		slots:    slots,
		wm:       wm,
		logger:   logger,
	}

	p := &pool{
		slots:  slots,
		poll:   poll,
		once:   *onceFlag,
		logger: logger,
		fetchClaims: func(ctx context.Context) (map[int]string, error) {
			return github.OpenPRClaimedIssues(ctx, owner, repo)
		},
		fetchIssues: func(ctx context.Context, exclude map[int]bool, limit int) ([]github.Issue, error) {
			return github.NextWorkableIssues(ctx, owner, repo, github.FilterOptions{
				RequiredLabel: cfg.IssueLabel,
				Logger:        logger,
				Exclude:       exclude,
			}, limit)
		},
		work: w.run,
	}
	if lm := newLifecycleManager(cfg, owner, repo, repoRoot, logDir, poll, wm, logger); lm.enabled() {
		p.onIdle = lm.onIdle
	}
	if !p.run(ctx) {
		logger.Info("shutting down")
	}
	return 0
}

// resolveSlots returns the effective slot count: the --slots flag when it was
// explicitly set (it must be >= 1), otherwise cfg.EffectiveSlots().
func resolveSlots(flagValue int, flagSet bool, cfg *config.Config) (int, error) {
	if flagSet {
		if flagValue <= 0 {
			return 0, fmt.Errorf("--slots must be >= 1, got %d", flagValue)
		}
		return flagValue, nil
	}
	if cfg == nil {
		return 1, nil
	}
	return cfg.EffectiveSlots(), nil
}

// workFunc processes one issue in the given slot and reports whether it ended
// successfully (PR merged). It must return promptly once ctx is canceled and
// must release all per-issue resources (worktree) before returning.
type workFunc func(ctx context.Context, slot int, issue github.Issue) bool

// workerDone is sent by a worker goroutine to the coordinator when it exits.
type workerDone struct {
	slot   int
	issue  int
	failed bool
}

// pool is a coordinator-driven bounded worker pool. All scheduling state
// (active issues, slot occupancy, cooldowns) is owned by the coordinator
// goroutine in run; workers communicate back only through doneCh.
type pool struct {
	slots  int
	poll   time.Duration
	once   bool
	logger *slog.Logger
	// fetchClaims and fetchIssues query GitHub. They receive the pool
	// context so shutdown cancels a pending query.
	fetchClaims func(ctx context.Context) (map[int]string, error)
	fetchIssues func(ctx context.Context, exclude map[int]bool, limit int) ([]github.Issue, error)
	work        workFunc
	// onIdle, when non-nil, runs idle-time reconciliation while no worker is
	// active and no new issue was dispatched. It reports whether it changed
	// GitHub state, in which case the coordinator re-evaluates immediately.
	onIdle func(ctx context.Context) bool
	// now returns the current time; defaults to time.Now.
	now func() time.Time
}

// onceExitMessage is logged exactly once when a --once run finishes, after
// all workers drained and idle reconciliation completed.
const onceExitMessage = "completed single-batch run (--once); exiting"

// run executes the coordinator loop until ctx is canceled (or, under once,
// until the single batch finishes). It always waits for every dispatched
// worker to return before returning itself. It reports whether it already
// logged the final --once exit message, which happens only after idle
// reconciliation so the exit log is always the last pool message.
func (p *pool) run(ctx context.Context) bool {
	logger := p.logger
	if logger == nil {
		logger = slog.Default()
	}
	now := p.now
	if now == nil {
		now = time.Now
	}
	slots := p.slots
	if slots < 1 {
		slots = 1
	}

	active := make(map[int]int) // issue number -> slot
	busy := make([]bool, slots+1)
	cooldowns := make(map[int]time.Time)
	doneCh := make(chan workerDone, slots)

	batchDone := false // under once: the single batch was already attempted
	ctxDone := ctx.Done()

	finish := func(d workerDone) {
		delete(active, d.issue)
		busy[d.slot] = false
		// Under once a failed issue is never retried, so no cooldown applies.
		if d.failed && ctx.Err() == nil && !p.once {
			until := now().Add(p.poll)
			cooldowns[d.issue] = until
			logger.Warn("issue placed on cooldown after failure",
				"slot", d.slot, "issue", d.issue, "until", until.Format(time.RFC3339))
		}
		logger.Info("slot released", "slot", d.slot, "issue", d.issue, "failed", d.failed, "active", len(active))
	}

	for {
		stopping := ctx.Err() != nil
		if stopping && len(active) == 0 {
			return false
		}
		if p.once && batchDone && len(active) == 0 {
			// The dispatched batch drained: reconcile once before exiting.
			p.idle(ctx)
			return p.logOnceExit(ctx, logger)
		}

		// waitPoll reports whether to wake up after poll to try dispatching.
		waitPoll := false
		if !stopping && !batchDone && len(active) < slots {
			dispatched, ok := p.dispatch(ctx, logger, now(), active, busy, cooldowns, doneCh)
			if p.once {
				batchDone = true
				if dispatched == 0 {
					if ok {
						logger.Info("no workable open issues (--once)")
						p.idle(ctx)
					}
					return p.logOnceExit(ctx, logger)
				}
				continue
			}
			// Retry immediately if slots are still free and work was found;
			// otherwise wait for the next poll tick or a finished worker.
			if dispatched > 0 && len(active) < slots {
				continue
			}
			waitPoll = len(active) < slots
			if dispatched == 0 && ok {
				logger.Info("no workable open issues", "active", len(active), "wait", p.poll.String())
				if len(active) == 0 && p.idle(ctx) {
					// Lifecycle work changed GitHub state: re-evaluate now.
					continue
				}
			}
		}

		var tick <-chan time.Time
		var timer *time.Timer
		if waitPoll {
			timer = time.NewTimer(p.poll)
			tick = timer.C
		}
		select {
		case d := <-doneCh:
			finish(d)
		case <-tick:
		case <-ctxDone:
			logger.Info("shutdown requested; waiting for active workers", "active", len(active))
			// Workers share ctx and are already canceled; stop selecting on
			// the closed channel and keep draining doneCh until all exit.
			ctxDone = nil
		}
		if timer != nil {
			timer.Stop()
		}
	}
}

// logOnceExit logs the final --once exit message unless ctx was canceled (the
// caller then logs a shutdown instead) and reports whether it logged.
func (p *pool) logOnceExit(ctx context.Context, logger *slog.Logger) bool {
	if ctx.Err() != nil {
		return false
	}
	logger.Info(onceExitMessage)
	return true
}

// idle invokes onIdle when set and ctx is still live, reporting whether it
// changed GitHub state. It must only be called with zero active workers.
func (p *pool) idle(ctx context.Context) bool {
	if p.onIdle == nil || ctx.Err() != nil {
		return false
	}
	return p.onIdle(ctx)
}

// dispatch fetches open-PR claims and workable issues once and starts up to
// the number of free slots workers. It returns how many workers were started
// and whether the GitHub fetches succeeded. Once ctx is canceled (including
// during a fetch) it starts no worker and reports no successful discovery.
func (p *pool) dispatch(
	ctx context.Context,
	logger *slog.Logger,
	now time.Time,
	active map[int]int,
	busy []bool,
	cooldowns map[int]time.Time,
	doneCh chan<- workerDone,
) (int, bool) {
	free := len(busy) - 1 - len(active)
	if free <= 0 {
		return 0, true
	}

	claims, err := p.fetchClaims(ctx)
	if ctx.Err() != nil {
		logger.Info("discovery canceled; dispatching no work")
		return 0, false
	}
	if err != nil {
		// Never dispatch without claim info: it could duplicate an open PR.
		p.logFetchFailure(logger, "open PR claim fetch failed", err)
		return 0, false
	}

	exclude := make(map[int]bool, len(active)+len(cooldowns)+len(claims))
	for n := range active {
		exclude[n] = true
	}
	for n, until := range cooldowns {
		if now.Before(until) {
			exclude[n] = true
		} else {
			delete(cooldowns, n)
		}
	}
	claimed := make([]int, 0, len(claims))
	for n := range claims {
		if !exclude[n] {
			claimed = append(claimed, n)
		}
		exclude[n] = true
	}
	sort.Ints(claimed)
	for _, n := range claimed {
		logger.Debug("issue already has an open PR; skipping", "issue", n, "pr_url", claims[n])
	}

	issues, err := p.fetchIssues(ctx, exclude, free)
	if ctx.Err() != nil {
		logger.Info("discovery canceled; dispatching no work")
		return 0, false
	}
	if err != nil {
		p.logFetchFailure(logger, "issue fetch failed", err)
		return 0, false
	}

	started := 0
	for _, issue := range issues {
		if started >= free || ctx.Err() != nil {
			break
		}
		if exclude[issue.Number] {
			continue
		}
		slot := 0
		for s := 1; s < len(busy); s++ {
			if !busy[s] {
				slot = s
				break
			}
		}
		if slot == 0 {
			break
		}
		busy[slot] = true
		active[issue.Number] = slot
		exclude[issue.Number] = true
		started++

		logger.Info("picked issue",
			"slot", slot,
			"issue", issue.Number,
			"title", issue.Title,
			"labels", issue.LabelNames(),
			"milestone", issue.MilestoneTitle(),
		)
		go func(slot int, issue github.Issue) {
			ok := p.work(ctx, slot, issue)
			doneCh <- workerDone{slot: slot, issue: issue.Number, failed: !ok}
		}(slot, issue)
	}
	return started, true
}

// logFetchFailure logs a failed discovery fetch. Only continuous mode schedules
// a retry after the poll interval, so only it announces a backoff; --once
// never retries and must not promise one.
func (p *pool) logFetchFailure(logger *slog.Logger, msg string, err error) {
	if p.once {
		logger.Error(msg+" (--once); not retrying", "err", err)
		return
	}
	logger.Error(msg+"; backing off", "err", err, "wait", p.poll.String())
}

// issueWorker holds the dependencies used to process a single issue inside an
// isolated worktree.
type issueWorker struct {
	cfg      *config.Config
	repoRoot string
	logDir   string
	poll     time.Duration
	slots    int
	wm       *git.WorktreeManager
	logger   *slog.Logger
}

// run prepares the issue's worktree, runs the coder in it, publishes the PR
// from the host if needed, optionally runs the Draft PR review/fix loop, and
// waits for the PR to merge or close. The worktree is always removed before
// run returns. It reports true when the PR was merged or when review was
// escalated to a human (the open Draft PR prevents duplicate pickup, so no
// failure cooldown is needed).
func (w *issueWorker) run(ctx context.Context, slot int, issue github.Issue) bool {
	base := w.logger
	if base == nil {
		base = slog.Default()
	}
	logger := base.With("slot", slot, "issue", issue.Number)

	prompt, err := buildPrompt(w.cfg, w.repoRoot, &issue)
	if err != nil {
		logger.Error("failed to build prompt", "err", err)
		return false
	}

	dir, err := w.wm.Prepare(ctx, issue.Number)
	if err != nil {
		logger.Error("failed to prepare worktree", "err", err)
		// Prepare may have partially created the worktree. Cleanup uses its
		// own bounded context, so it also runs after shutdown.
		if cerr := w.wm.Cleanup(issue.Number); cerr != nil {
			logger.Warn("failed to clean up worktree", "err", cerr)
		}
		return false
	}
	defer func() {
		if err := w.wm.Cleanup(issue.Number); err != nil {
			logger.Warn("failed to clean up worktree", "worktree", dir, "err", err)
		} else {
			logger.Info("removed worktree", "worktree", dir)
		}
	}()
	logger.Info("prepared worktree", "worktree", dir)

	coder := w.newCoder(fmt.Sprintf("issue-%d", issue.Number), logger)
	resp, err := coder.Run(ctx, prompt, dir)
	if err != nil {
		logger.Error("coder run failed", "err", err)
		return false
	}

	prURL := deref(resp.PRUrl)
	branch := deref(resp.Branch)

	logger.Info("coder finished",
		"status", resp.Status,
		"pr_url", prURL,
		"branch", branch,
		"turns", resp.NumTurns,
		"cost_usd", resp.CostUSD,
		"duration_ms", resp.DurationMS,
		"session_id", resp.SessionID,
		"log_file", resp.LogFile,
		"summary", resp.Summary,
	)

	if resp.Status != "success" {
		logger.Warn("coder did not produce a mergeable PR", "status", resp.Status)
		return false
	}

	// Verify the actual checkout, origin and any coder-supplied PR before
	// any GitHub write. The verified branch replaces the reported one, so an
	// omitted branch is carried consistently into publication and fixes.
	if ctx.Err() != nil {
		logger.Info("shutdown requested; skipping publication")
		return false
	}
	checkout, suppliedPR, err := runner.VerifyPublication(ctx, runner.PublicationRequest{
		Repo:         w.cfg.Repo,
		WorkDir:      dir,
		Branch:       branch,
		PRURL:        prURL,
		RequireDraft: reviewEnabled(w.cfg),
	})
	if err != nil {
		logger.Error("refusing publication: verification failed", "branch", branch, "pr_url", prURL, "err", err)
		return false
	}
	branch = checkout.Branch

	if suppliedPR != nil {
		prURL = suppliedPR.URL
		logger.Info("verified PR reported by coder", "pr_url", prURL, "branch", branch, "head", checkout.HeadSHA)
	} else {
		publishedURL, pubErr := runner.PublishPR(ctx, runner.PublishOptions{
			Repo:          w.cfg.Repo,
			WorkDir:       dir,
			Branch:        branch,
			IssueNumber:   issue.Number,
			IssueTitle:    issue.Title,
			Milestone:     issue.MilestoneTitle(),
			Title:         deref(resp.PRTitle),
			Body:          deref(resp.PRBody),
			Summary:       resp.Summary,
			Draft:         reviewEnabled(w.cfg),
			CoderProvider: coder.EffectiveProvider(),
			Logger:        logger,
		})
		if pubErr != nil {
			logger.Error("failed to publish PR from host", "branch", branch, "err", pubErr)
			return false
		}
		prURL = publishedURL
		logger.Info("PR published by host", "pr_url", prURL, "branch", branch)
	}

	if loop := w.newReviewLoop(&issue, prompt, dir, branch, prURL, logger); loop != nil {
		switch outcome := loop.run(ctx); outcome {
		case reviewApproved:
			// Proceed to WaitForMerge below.
		case reviewEscalated:
			// The open Draft PR claims the issue, so it is not picked up
			// again; release the slot without a failure cooldown.
			logger.Info("review escalated to human; releasing slot", "pr_url", prURL)
			return true
		default:
			logger.Info("review loop stopped", "pr_url", prURL, "outcome", outcome)
			return false
		}
	}

	outcome := runner.WaitForMerge(ctx, prURL, w.poll, logger)
	logger.Info("PR wait completed", "pr_url", prURL, "outcome", outcome)
	return outcome == runner.PRMerged
}

// reviewEnabled reports whether the automated Draft PR review loop is
// configured.
func reviewEnabled(cfg *config.Config) bool {
	return cfg != nil && cfg.Reviewer.Enabled()
}

// newCoder returns the configured coder subprocess for one run. It is used
// for both the initial implementation and review fixes, so both run on the
// configured coder provider.
func (w *issueWorker) newCoder(runLabel string, logger *slog.Logger) *runner.SubprocessCoder {
	return &runner.SubprocessCoder{
		Provider:       w.cfg.Coder.EffectiveProvider(),
		Binary:         w.cfg.Coder.EffectiveBinary(),
		Model:          w.cfg.Coder.Model,
		Effort:         w.cfg.Coder.Effort,
		LogDir:         w.logDir,
		RunLabel:       runLabel,
		Logger:         logger,
		SuppressStderr: w.slots > 1,
	}
}

// newReviewLoop returns the Draft PR review/fix loop for the published PR,
// or nil when no reviewer is configured (the PR then goes straight to
// WaitForMerge).
func (w *issueWorker) newReviewLoop(issue *github.Issue, workflowPrompt, dir, branch, prURL string, logger *slog.Logger) *reviewLoop {
	if !reviewEnabled(w.cfg) {
		return nil
	}
	rc := w.cfg.Reviewer
	return &reviewLoop{
		repo:           w.cfg.Repo,
		repoRoot:       w.repoRoot,
		reviewerCfg:    rc,
		issue:          issue,
		prURL:          prURL,
		branch:         branch,
		workDir:        dir,
		workflowPrompt: workflowPrompt,
		logger:         logger,
		newReviewer: func(round int) runner.Reviewer {
			return &runner.SubprocessReviewer{
				Provider:       rc.EffectiveProvider(),
				Binary:         rc.EffectiveBinary(),
				Model:          rc.Model,
				Effort:         rc.Effort,
				LogDir:         w.logDir,
				RunLabel:       fmt.Sprintf("review-issue-%d-round-%d", issue.Number, round),
				Logger:         logger,
				SuppressStderr: w.slots > 1,
			}
		},
		newCoder: func(round int) runner.Coder {
			return w.newCoder(fmt.Sprintf("issue-%d-review-fix-%d", issue.Number, round), logger)
		},
		comment:    runner.CommentPR,
		ready:      runner.ReadyPR,
		addLabel:   runner.AddPRLabel,
		push:       runner.PushBranch,
		verifyHead: runner.VerifyReviewHead,
	}
}

// deref returns *s, or "" when s is nil.
func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// buildPrompt reads the skill file from the repo and appends issue details,
// including the issue's Milestone when one is assigned.
func buildPrompt(cfg *config.Config, repoRoot string, issue *github.Issue) (string, error) {
	if cfg == nil || issue == nil {
		return "", errors.New("build prompt: nil config or issue")
	}
	skillPath := filepath.Join(repoRoot, cfg.WorkflowSkill)
	skill, err := os.ReadFile(skillPath)
	if err != nil {
		return "", fmt.Errorf("read skill file %s: %w", skillPath, err)
	}

	var sb strings.Builder
	sb.Write(skill)
	sb.WriteString("\n\n---\n\n")
	writeIssueDetails(&sb, issue)
	return sb.String(), nil
}

// gitRepoRoot returns the git repo root from the current directory.
// Falls back to cwd if git is not available or the directory is not a repo.
func gitRepoRoot(ctx context.Context) string {
	out, err := hostcmd.Git(ctx, "", "rev-parse", "--show-toplevel")
	if err != nil {
		cwd, _ := os.Getwd()
		return cwd
	}
	return out
}
