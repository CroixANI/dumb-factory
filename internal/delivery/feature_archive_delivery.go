package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/git"
	"dumb-factory/internal/github"
	"dumb-factory/internal/gitobject"
	"dumb-factory/internal/openspec"
	"dumb-factory/internal/prompts"
	"dumb-factory/internal/runner"
)

var (
	ErrFeatureArchiveQuota    = errors.New("feature archive stopped by provider quota")
	ErrFeatureArchiveConflict = errors.New("feature archive branch does not merge cleanly with main")
	ErrFeatureArchiveScope    = errors.New("feature archive commit changes paths outside the archive scope")
	errFeatureArchiveLaunch   = errors.New("feature archive authorization is limited to the archive coder")
)

const maxReportedScopePaths = 10

type FeatureArchiveAssignment struct {
	Feature       int
	Changes       []string
	Authorize     func(ctx context.Context) error
	BeforePublish func(ctx context.Context, head string) error
}

type FeatureArchivePublication struct {
	URL    string
	Number int
	Head   string
}

func (a FeatureArchiveAssignment) validate() ([]string, error) {
	if a.Feature <= 0 {
		return nil, fmt.Errorf("feature archive: invalid feature number %d", a.Feature)
	}
	if a.Authorize == nil || a.BeforePublish == nil {
		return nil, errors.New("feature archive: assignment lacks authorization checks")
	}
	changes := slices.Clone(a.Changes)
	slices.Sort(changes)
	changes = slices.Compact(changes)
	if len(changes) == 0 {
		return nil, errors.New("feature archive: no changes to archive")
	}
	for _, name := range changes {
		if !openspec.ValidChangeName(name) {
			return nil, fmt.Errorf("feature archive: invalid change name %q", name)
		}
	}
	return changes, nil
}

func featureArchiveWorktreeName(feature int) string {
	return "archive-feature-" + strconv.Itoa(feature)
}

func (d *Delivery) RunFeatureArchive(ctx context.Context, assignment FeatureArchiveAssignment) (FeatureArchivePublication, error) {
	return d.archive.runFeature(ctx, assignment)
}

func (a *archiveRunner) runFeature(ctx context.Context, assignment FeatureArchiveAssignment) (FeatureArchivePublication, error) {
	changes, err := assignment.validate()
	if err != nil {
		return FeatureArchivePublication{}, err
	}
	if a.gate == nil {
		return FeatureArchivePublication{}, errors.New("feature archive requires the provider gate")
	}
	branch := github.FeatureArchiveBranchName(assignment.Feature)
	name := featureArchiveWorktreeName(assignment.Feature)
	logger := a.logger
	if logger == nil {
		logger = slog.Default()
	}
	logger = logger.With("feature", assignment.Feature, "worktree_name", name)
	now := a.now
	if now == nil {
		now = time.Now
	}
	render, err := buildFeatureArchivePrompt(logger, a.cfg, a.repoRoot, assignment.Feature, changes, now())
	if err != nil {
		return FeatureArchivePublication{}, err
	}

	dir, err := a.wm.PrepareNamed(ctx, name)
	var watched string
	defer func() {
		if watched != "" {
			a.registry.release(watched)
		}
	}()
	defer func() {
		if cerr := a.wm.CleanupNamed(name); cerr != nil {
			logger.Warn("failed to clean up feature archive worktree", "err", cerr)
		}
	}()
	if err != nil {
		return FeatureArchivePublication{}, fmt.Errorf("prepare worktree %s: %w", name, err)
	}
	logger.Info("prepared feature archive worktree", "worktree", dir)

	coder := a.newCoder(name, logger)
	edits := configureEdits(coder, a.cfg, a.wm, branch)
	run := featureArchiveRun{
		coder:    a.gate.gateCoder(coder, roleFeatureArchive),
		dir:      dir,
		branch:   branch,
		logger:   logger,
		render:   render,
		evidence: edits,
		verify: func(ctx context.Context) (git.VerifiedCheckout, error) {
			checkout, _, err := productionPublisher().verifyPublication(ctx, publicationRequest{Repo: a.cfg.Repo, WorkDir: dir, Branch: branch})
			return checkout, err
		},
		observe: a.featureArchiveObserver(assignment.Feature, logger),
		scope: func(ctx context.Context, request gitobject.ArchiveScopeRequest) (gitobject.ArchiveScope, error) {
			return gitobject.CheckArchiveScope(ctx, a.repoRoot, request)
		},
		publish: func(ctx context.Context, checkout git.VerifiedCheckout, resp *runner.CoderResult, beforeCreate func(context.Context, string) error) (publication, escalationReason) {
			subject := "OpenSpec archive for Feature #" + strconv.Itoa(assignment.Feature)
			repairer := newHostRepairer(a.wm, a.cfg.Repo, dir, checkout.Branch, subject, archiveTaskPrompts(render.prompt), logger, func(attempt int) runner.Coder {
				return a.gate.gateCoder(a.newCoder(fmt.Sprintf("%s-conflict-%d", name, attempt), logger), roleConflict)
			})
			published := publish(ctx, publishRequest{
				repo: a.cfg.Repo, workDir: dir, registry: a.registry, checkout: checkout,
				create:       featureArchivePROptions(assignment.Feature, resp, coder),
				beforeRepair: refuseFeatureArchiveRepair,
				beforeCreate: beforeCreate,
			}, repairer)
			return published, repairer.failure
		},
	}
	pub, tracked, err := run.run(ctx, assignment, changes)
	watched = tracked
	if writersMayRun(err) {
		err = errors.Join(refuseCheckout(a.wm, logger, dir, errWritersMayRun), err)
	}
	return pub, err
}

func (a *archiveRunner) featureArchiveObserver(feature int, logger *slog.Logger) func(context.Context, archiveAttempt, string) {
	return func(ctx context.Context, attempt archiveAttempt, checkoutHead string) {
		a.observeArchivePlan(ctx, logger, comparisonTarget{feature: feature}, attempt, checkoutHead)
	}
}

func refuseFeatureArchiveRepair(context.Context) escalationReason {
	return featureArchiveNoRepair
}

type featureArchiveRun struct {
	coder    runner.Coder
	dir      string
	branch   string
	logger   *slog.Logger
	render   archiveRender
	evidence archiveCommitEvidence
	verify   func(ctx context.Context) (git.VerifiedCheckout, error)
	observe  func(ctx context.Context, attempt archiveAttempt, checkoutHead string)
	scope    func(ctx context.Context, request gitobject.ArchiveScopeRequest) (gitobject.ArchiveScope, error)
	publish  func(ctx context.Context, checkout git.VerifiedCheckout, resp *runner.CoderResult, beforeCreate func(context.Context, string) error) (publication, escalationReason)
}

func (r featureArchiveRun) run(ctx context.Context, assignment FeatureArchiveAssignment, changes []string) (FeatureArchivePublication, string, error) {
	if !slices.Equal(r.render.assignment.changes, changes) {
		return FeatureArchivePublication{}, "", errors.New("feature archive prompt does not match the assignment")
	}
	launch := context.WithValue(ctx, launchFeatureArchiveKey{}, assignment.Authorize)
	resp, err := r.coder.Run(launch, r.render.prompt, r.dir)
	switch {
	case err != nil && isQuotaPause(err):
		r.logger.Warn("feature archive stopped by provider quota; retaining edits for recovery", "err", err)
		return FeatureArchivePublication{}, "", fmt.Errorf("%w: %w", ErrFeatureArchiveQuota, err)
	case err != nil:
		return FeatureArchivePublication{}, "", fmt.Errorf("feature archive coder run: %w", err)
	}
	attempt := bindArchiveAttempt(r.evidence, r.render.assignment, false)
	r.logger.Info("feature archive coder finished",
		"status", resp.Status,
		"branch", deref(resp.Branch),
		"log_file", resp.LogFile,
		"summary", resp.Summary,
		"archive_date", attempt.assignment.date,
		"changes", attempt.assignment.changes,
		"base", attempt.baseSHA,
		"committed", attempt.committedSHA,
	)
	if resp.Status != "success" {
		return FeatureArchivePublication{}, "", fmt.Errorf("feature archive coder status %q: %s", resp.Status, resp.Summary)
	}
	if got := strings.TrimSpace(deref(resp.Branch)); got != "" && got != r.branch {
		return FeatureArchivePublication{}, "", fmt.Errorf("feature archive coder used branch %q, want %q", got, r.branch)
	}
	if strings.TrimSpace(deref(resp.PRUrl)) != "" {
		return FeatureArchivePublication{}, "", errors.New("feature archive coder reported a pull request; only the host publishes it")
	}
	if !attempt.hasCommit() {
		return FeatureArchivePublication{}, "", errors.New("feature archive has no verified host commit")
	}
	if err := ctx.Err(); err != nil {
		return FeatureArchivePublication{}, "", fmt.Errorf("feature archive publication: %w", err)
	}
	checkout, err := r.verify(ctx)
	if err != nil {
		return FeatureArchivePublication{}, "", fmt.Errorf("refusing feature archive publication: %w", err)
	}
	if !strings.EqualFold(checkout.HeadSHA, attempt.committedSHA) || checkout.Branch != r.branch {
		return FeatureArchivePublication{}, "", fmt.Errorf("refusing feature archive publication: checkout %s at %s is not the host commit %s",
			checkout.Branch, checkout.HeadSHA, attempt.committedSHA)
	}
	if r.observe != nil {
		r.observe(ctx, attempt, checkout.HeadSHA)
	}
	scope, err := r.scope(ctx, gitobject.ArchiveScopeRequest{
		Base: attempt.baseSHA, Commit: attempt.committedSHA, Date: attempt.assignment.date, Changes: attempt.assignment.changes,
	})
	if err != nil {
		return FeatureArchivePublication{}, "", fmt.Errorf("%w: %w", ErrFeatureArchiveScope, err)
	}
	if !scope.Allowed() {
		return FeatureArchivePublication{}, "", fmt.Errorf("%w: %s", ErrFeatureArchiveScope, describeArchiveScope(scope))
	}
	published, failure := r.publish(launch, checkout, resp, func(ctx context.Context, head string) error {
		if !strings.EqualFold(head, attempt.committedSHA) {
			return fmt.Errorf("feature archive head moved from %s to %s before publication", attempt.committedSHA, head)
		}
		return assignment.BeforePublish(ctx, strings.ToLower(head))
	})
	if published.gateStopped() {
		return FeatureArchivePublication{}, published.watched, featureArchiveGateError(published, failure)
	}
	if published.err != nil {
		return FeatureArchivePublication{}, published.watched, fmt.Errorf("publish feature archive PR: %w", published.err)
	}
	r.logger.Info("published feature archive PR", "pr_url", published.url, "head", published.head)
	return FeatureArchivePublication{URL: published.url, Number: published.number, Head: strings.ToLower(published.head)}, published.watched, nil
}

func featureArchiveGateError(published publication, failure escalationReason) error {
	switch {
	case published.gate == gateCanceled:
		return fmt.Errorf("feature archive publication: %w", context.Canceled)
	case published.gate == gatePaused:
		return fmt.Errorf("%w: %w", ErrFeatureArchiveQuota, errProviderPaused)
	case published.gate == gateFailed && failure == featureArchiveNoRepair:
		return fmt.Errorf("%w; resolve it manually and request the archive again", ErrFeatureArchiveConflict)
	case published.gate == gateFailed:
		return fmt.Errorf("feature archive publication stopped: %s", failure)
	}
	return fmt.Errorf("feature archive publication stopped: %s", published.gate)
}

func describeArchiveScope(scope gitobject.ArchiveScope) string {
	paths := scope.Unexpected
	extra := 0
	if len(paths) > maxReportedScopePaths {
		paths, extra = paths[:maxReportedScopePaths], len(paths)-maxReportedScopePaths
	}
	parts := slices.Clone(paths)
	if extra > 0 {
		parts = append(parts, fmt.Sprintf("%d more", extra))
	}
	if scope.Unsafe > 0 {
		parts = append(parts, fmt.Sprintf("%d unsafe names", scope.Unsafe))
	}
	return strings.Join(parts, ", ")
}

func featureArchivePROptions(feature int, resp *runner.CoderResult, coder *runner.SubprocessCoder) publishOptions {
	return publishOptions{
		IssueTitle:    "spec: archive OpenSpec changes for Feature #" + strconv.Itoa(feature),
		Title:         deref(resp.PRTitle),
		Body:          deref(resp.PRBody),
		Summary:       resp.Summary,
		CoderProvider: coder.EffectiveProvider(),
		CoderModel:    coder.Model,
		CoderEffort:   coder.Effort,
	}
}

func buildFeatureArchivePrompt(logger *slog.Logger, cfg *config.Config, repoRoot string, feature int, changes []string, now time.Time) (archiveRender, error) {
	if cfg == nil {
		return archiveRender{}, errors.New("build feature archive prompt: nil config")
	}
	skill, err := resolveProcedure(logger, cfg, repoRoot, config.RoleArchive)
	if err != nil {
		return archiveRender{}, fmt.Errorf("read archive skill file: %w", err)
	}
	assignment := archiveAssignment{date: now.Format("2006-01-02"), changes: slices.Clone(changes)}
	slices.Sort(assignment.changes)
	prompt := prompts.FeatureArchive{
		Skill: skill, Number: feature, Branch: github.FeatureArchiveBranchName(feature),
		Date: assignment.date, Changes: assignment.changes,
	}.Render()
	return archiveRender{prompt: prompt, assignment: assignment}, nil
}
