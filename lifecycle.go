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
	"dumb-factory/internal/factory"
	"dumb-factory/internal/git"
	"dumb-factory/internal/github"
	"dumb-factory/internal/hostcmd"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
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
	// listOpenPRs identifies Milestones worth checking for an attached archive.
	listOpenPRs func(ctx context.Context) ([]github.PullRequest, error)
	// findArchivePR verifies the existing archive PR for a Milestone, if any.
	findArchivePR func(ctx context.Context, milestoneNumber int) (github.ArchivePR, error)
	// runArchive runs the archive coder for a Milestone and publishes its PR
	// from the host, or returns an existing PR verified after a quota pause.
	runArchive func(ctx context.Context, ms github.MilestoneInfo, changes []string, resume archiveResumeFunc) (github.ArchivePR, error)
	// waitForMerge blocks until the PR is merged, closed, or ctx is canceled.
	waitForMerge func(ctx context.Context, pr github.ArchivePR) runner.PROutcome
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
	// tele records archive runs; nil disables telemetry.
	tele *telemetry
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
// should re-evaluate work immediately, and whether an operational failure (a
// failed query, archive or write) occurred before the pass stopped.
func (m *lifecycleManager) onIdle(ctx context.Context) factory.IdleResult {
	var result factory.IdleResult
	if m.autoCloseFeatures && ctx.Err() == nil {
		result = m.closeCompletedFeatures(ctx)
	}
	if m.autoCloseMilestone && ctx.Err() == nil {
		result = result.Combine(m.closeCompletedMilestones(ctx))
	}
	return result
}

// closeCompletedFeatures closes open type:feature issues whose discovered
// child tasks are all CLOSED. Features without any child task are skipped.
func (m *lifecycleManager) closeCompletedFeatures(ctx context.Context) factory.IdleResult {
	logger := m.log()
	issues, err := m.deps.listAllIssues(ctx)
	if ctx.Err() != nil {
		return factory.IdleResult{}
	}
	if err != nil {
		logger.Error("lifecycle: issue listing failed; skipping feature closure", "err", err)
		return factory.IdleResult{Failed: true}
	}
	byNumber := make(map[int]github.Issue, len(issues))
	for _, iss := range issues {
		byNumber[iss.Number] = iss
	}

	var result factory.IdleResult
	for _, feature := range issues {
		if ctx.Err() != nil {
			return result
		}
		if !isOpen(feature) || !feature.HasLabel(featureLabel) {
			continue
		}
		var native []github.RelatedIssue
		if m.deps.subIssues != nil {
			s, serr := m.deps.subIssues(ctx, feature.Number)
			if ctx.Err() != nil {
				return result
			}
			switch {
			case errors.Is(serr, github.ErrUnsupported):
				logger.Debug("lifecycle: native sub-issues unsupported; using textual children",
					"feature", feature.Number, "err", serr)
			case serr != nil:
				logger.Warn("lifecycle: sub-issue data incomplete; keeping feature open",
					"feature", feature.Number, "err", serr)
				result.Failed = true
				continue
			default:
				native = s
			}
		}
		closure := evaluateFeatureClosure(feature, issues, byNumber, native, m.owner, m.repo)
		if len(closure.children) == 0 {
			switch {
			case len(closure.foreignOpen) > 0:
				logger.Info("lifecycle: feature has sub-issues in other repositories without confirmed closure",
					"feature", feature.Number, "open_children", closure.foreignOpen)
			case len(closure.localOpen) > 0:
				logger.Info("lifecycle: feature has local child tasks without confirmed closure",
					"feature", feature.Number, "open_children", closure.localOpen)
			default:
				logger.Info("lifecycle: feature has no child tasks; skipping", "feature", feature.Number)
			}
			continue
		}
		children := closure.children
		comment := featureCloseComment(children)
		if ctx.Err() != nil {
			return result
		}
		if err := m.deps.closeIssue(ctx, feature.Number, comment); err != nil {
			if ctx.Err() != nil {
				return result
			}
			logger.Error("lifecycle: failed to close feature", "feature", feature.Number, "err", err)
			result.Failed = true
			continue
		}
		logger.Info("lifecycle: closed completed feature", "feature", feature.Number, "children", children)
		result.Changed = true
	}
	return result
}

type featureClosure struct {
	children    []string // child references to report when closure is allowed
	localOpen   []int
	foreignOpen []string
}

func evaluateFeatureClosure(feature github.Issue, issues []github.Issue, byNumber map[int]github.Issue, native []github.RelatedIssue, owner, repo string) featureClosure {
	var local []int
	localBlocked := make(map[int]bool)
	foreignBlocked := make(map[string]bool)
	for _, sub := range native {
		closed := strings.EqualFold(sub.State, "CLOSED")
		if sub.InRepo(owner, repo) {
			local = append(local, sub.Number)
			localBlocked[sub.Number] = localBlocked[sub.Number] || !closed
		} else {
			ref := strings.ToLower(sub.Ref(owner, repo))
			foreignBlocked[ref] = foreignBlocked[ref] || !closed
		}
	}
	var foreignRefs, foreignOpen []string
	for ref, blocked := range foreignBlocked {
		if blocked {
			foreignOpen = append(foreignOpen, ref)
		}
		foreignRefs = append(foreignRefs, ref)
	}
	if len(foreignOpen) > 0 {
		sort.Strings(foreignOpen)
		return featureClosure{foreignOpen: foreignOpen}
	}

	localChildren := github.ExtractFeatureChildTasks(feature, issues, local)
	var localOpen []int
	for _, n := range localChildren {
		if localBlocked[n] || !strings.EqualFold(byNumber[n].State, "CLOSED") {
			localOpen = append(localOpen, n)
		}
	}
	if len(localOpen) > 0 {
		return featureClosure{localOpen: localOpen}
	}
	sort.Strings(foreignRefs)
	children := make([]string, 0, len(localChildren)+len(foreignRefs))
	for _, n := range localChildren {
		children = append(children, "#"+strconv.Itoa(n))
	}
	return featureClosure{children: append(children, foreignRefs...)}
}

// featureCloseComment builds the summary comment posted on a closed Feature.
func featureCloseComment(children []string) string {
	return "All child tasks of this Feature are closed:\n\n" +
		"- " + strings.Join(children, "\n- ") +
		"\n\nClosed automatically by dumb-factory."
}

// isOpen reports whether issue state is OPEN.
func isOpen(iss github.Issue) bool {
	return strings.EqualFold(iss.State, "OPEN")
}

// closeCompletedMilestones closes eligible release/* Milestones, archiving
// their active OpenSpec changes via a PR first when enabled.
func (m *lifecycleManager) closeCompletedMilestones(ctx context.Context) factory.IdleResult {
	logger := m.log()
	milestones, err := m.deps.listMilestones(ctx)
	if ctx.Err() != nil {
		return factory.IdleResult{}
	}
	if err != nil {
		logger.Error("lifecycle: milestone listing failed", "err", err)
		return factory.IdleResult{Failed: true}
	}
	if m.cooldowns == nil {
		m.cooldowns = make(map[int]time.Time)
	}

	var result factory.IdleResult
	var openPRBranches map[string]bool
	for _, ms := range milestones {
		if ctx.Err() != nil {
			return result
		}
		eligibility := milestoneEligibility(ms, ms.Title)
		reuseOnly := eligibility != nil
		if reuseOnly && (!m.autoArchiveOpenSpec || !milestoneMayCountArchive(ms, ms.Title)) {
			logger.Debug("lifecycle: milestone not eligible; skipping", "milestone", ms.Title, "reason", eligibility)
			continue
		}
		if until, ok := m.cooldowns[ms.Number]; ok {
			if m.clock().Before(until) {
				logger.Debug("lifecycle: milestone on cooldown", "milestone", ms.Title, "until", until.Format(time.RFC3339))
				continue
			}
			delete(m.cooldowns, ms.Number)
		}
		if reuseOnly {
			// Share one listing across incomplete Milestones. Only a branch
			// match warrants a fresh Milestone read and targeted PR lookup.
			if openPRBranches == nil {
				openPRBranches = make(map[string]bool)
				prs, err := m.deps.listOpenPRs(ctx)
				if ctx.Err() != nil {
					return result
				}
				if err != nil {
					logger.Warn("lifecycle: could not look for archives on incomplete milestones", "err", err)
					result.Failed = true
				} else {
					for _, pr := range prs {
						openPRBranches[pr.HeadRef] = true
					}
				}
			}
			if !openPRBranches[github.ArchiveBranchName(ms.Number)] {
				continue
			}
		}
		result = result.Combine(m.reconcileMilestone(ctx, ms, reuseOnly))
	}
	return result
}

// errMilestoneIneligible marks a Milestone that must be skipped in this pass.
var errMilestoneIneligible = errors.New("milestone no longer eligible for closure")

// reconcileMilestone refreshes the Milestone and its issues before resolving
// archive work. Before closure it rechecks eligibility and, when archiving is
// enabled, verifies that every previously and newly referenced change is archived.
func (m *lifecycleManager) reconcileMilestone(ctx context.Context, ms github.MilestoneInfo, reuseOnly bool) factory.IdleResult {
	logger := m.log().With("milestone", ms.Title, "milestone_number", ms.Number)

	var referenced []string
	archived := false
	if m.autoArchiveOpenSpec {
		fresh, issues, pr, err := m.refreshArchiveMilestone(ctx, ms, reuseOnly)
		switch {
		case ctx.Err() != nil || errors.Is(err, context.Canceled):
			return factory.IdleResult{}
		case errors.Is(err, errMilestoneIneligible):
			logger.Info("lifecycle: milestone no longer eligible for archive; skipping", "reason", err)
			return factory.IdleResult{}
		case err != nil:
			return m.failMilestone(logger, "lifecycle: failed to refresh milestone before archive", err, ms.Number)
		}

		referenced = milestoneChangeReferences(fresh, issues)
		var active []string
		if pr.Number == 0 && len(referenced) > 0 {
			active, err = m.existingChanges(ctx, referenced)
			if err != nil {
				if errors.Is(err, context.Canceled) {
					return factory.IdleResult{}
				}
				return m.failMilestone(logger, "lifecycle: failed to resolve active OpenSpec changes", err, ms.Number)
			}
		}
		if pr.Number == 0 {
			pr, err = m.deps.findArchivePR(ctx, ms.Number)
			if ctx.Err() != nil {
				return factory.IdleResult{}
			}
			if err != nil {
				return m.failMilestone(logger, "lifecycle: failed to find open archive PR", err, ms.Number)
			}
		}
		if pr.Number != 0 || len(active) > 0 {
			outcome, err := m.archive(ctx, logger, fresh, pr, active, m.archiveResume(logger, fresh, &referenced))
			switch {
			case err == nil:
			case errors.Is(err, context.Canceled):
				return factory.IdleResult{}
			case errors.Is(err, errMilestoneIneligible):
				logger.Info("lifecycle: milestone changed during archive quota pause; leaving it open", "reason", err)
				return factory.IdleResult{}
			case errors.Is(err, errArchiveNotNeeded):
				// Every referenced change left origin/main during the
				// pause. Verify that on a refreshed origin/main below
				// exactly as after an archive merge.
				logger.Info("lifecycle: no active OpenSpec changes remain after quota pause; verifying before closure")
				outcome = runner.PRMerged
			default:
				return m.failMilestone(logger, "lifecycle: OpenSpec archive failed", err, ms.Number)
			}
			switch outcome {
			case runner.PRMerged:
				archived = true
			case runner.PRCanceled:
				logger.Info("lifecycle: archive PR wait canceled; leaving milestone open")
				return factory.IdleResult{}
			default:
				return m.failMilestone(logger, "lifecycle: archive PR not merged; leaving milestone open",
					fmt.Errorf("archive PR outcome %q", outcome), ms.Number)
			}
		} else {
			logger.Info("lifecycle: no active OpenSpec changes remain")
		}
	}

	if ctx.Err() != nil {
		return factory.IdleResult{}
	}
	fresh, issues, err := m.refreshMilestone(ctx, ms)
	if err != nil {
		return m.recheckFailure(ctx, logger, ms, err)
	}
	if m.autoArchiveOpenSpec {
		current := milestoneChangeReferences(fresh, issues)
		// Verify on a refreshed origin/main after an archive merge or when
		// new changes became referenced since the first resolution.
		if names, verify := changesToVerify(referenced, current, archived); verify {
			remaining, err := m.existingChanges(ctx, names)
			if err != nil {
				if ctx.Err() != nil {
					return factory.IdleResult{}
				}
				return m.failMilestone(logger, "lifecycle: failed to verify archived OpenSpec changes; leaving milestone open", err, ms.Number)
			}
			if len(remaining) > 0 {
				return m.failMilestone(logger, "lifecycle: OpenSpec changes remain after archive; leaving milestone open",
					fmt.Errorf("active changes on origin/main: %s", strings.Join(remaining, ", ")), ms.Number)
			}
			// The verification refreshed origin/main; recheck the
			// Milestone so the eligibility check stays adjacent to closure.
			if ctx.Err() != nil {
				return factory.IdleResult{}
			}
			final, finalIssues, err := m.refreshMilestone(ctx, ms)
			if err != nil {
				return m.recheckFailure(ctx, logger, ms, err)
			}
			// A new reference needs its own archive check. Defer to the
			// next pass so concurrent edits cannot cause an unbounded loop.
			latest := milestoneChangeReferences(final, finalIssues)
			if _, verify := changesToVerify(names, latest, false); verify {
				logger.Info("lifecycle: OpenSpec references changed during verification; leaving milestone open")
				return factory.IdleResult{}
			}
		}
	}

	if ctx.Err() != nil {
		return factory.IdleResult{}
	}
	if err := m.deps.closeMilestone(ctx, ms.Number); err != nil {
		if ctx.Err() != nil {
			return factory.IdleResult{}
		}
		return m.failMilestone(logger, "lifecycle: failed to close milestone", err, ms.Number)
	}
	logger.Info("lifecycle: closed completed milestone")
	return factory.IdleResult{Changed: true}
}

// recheckFailure reports operational refresh errors and skips Milestones
// whose eligibility changed during the pass.
func (m *lifecycleManager) recheckFailure(ctx context.Context, logger *slog.Logger, ms github.MilestoneInfo, err error) factory.IdleResult {
	if ctx.Err() != nil {
		return factory.IdleResult{}
	}
	if errors.Is(err, errMilestoneIneligible) {
		logger.Info("lifecycle: milestone changed before closure; leaving it open", "reason", err)
		return factory.IdleResult{}
	}
	return m.failMilestone(logger, "lifecycle: failed to refresh milestone before closure; leaving it open", err, ms.Number)
}

// refreshMilestone fetches the current state of ms and its issues. It returns
// an error wrapping errMilestoneIneligible when ms was closed, renamed, lost
// its release title, gained open issues or has no closed issue.
func (m *lifecycleManager) refreshMilestone(ctx context.Context, ms github.MilestoneInfo) (github.MilestoneInfo, []github.Issue, error) {
	fresh, err := m.readMilestone(ctx, ms.Number)
	if err != nil {
		return fresh, nil, err
	}
	if err := milestoneEligibility(fresh, ms.Title); err != nil {
		return fresh, nil, err
	}
	issues, err := m.readMilestoneIssues(ctx, fresh)
	return fresh, issues, err
}

func (m *lifecycleManager) readMilestone(ctx context.Context, number int) (github.MilestoneInfo, error) {
	if m.deps.getMilestone == nil {
		return github.MilestoneInfo{}, errors.New("milestone refresh unavailable")
	}
	fresh, err := m.deps.getMilestone(ctx, number)
	if err != nil {
		return github.MilestoneInfo{}, fmt.Errorf("refresh milestone: %w", err)
	}
	return fresh, nil
}

// refreshArchiveMilestone admits a new archive only with zero open issues.
// A single open item can be the attached archive PR. In that case require a
// verified PR and separately check that all actual issues are closed. For an
// eligible Milestone the caller looks for an existing PR before starting work.
func (m *lifecycleManager) refreshArchiveMilestone(ctx context.Context, ms github.MilestoneInfo, reuseOnly bool) (github.MilestoneInfo, []github.Issue, github.ArchivePR, error) {
	var pr github.ArchivePR
	fresh, err := m.readMilestone(ctx, ms.Number)
	if err != nil {
		return fresh, nil, pr, err
	}
	eligibility := milestoneEligibility(fresh, ms.Title)
	if eligibility != nil && !milestoneMayCountArchive(fresh, ms.Title) {
		return fresh, nil, pr, eligibility
	}
	reuseOnly = reuseOnly || eligibility != nil
	if reuseOnly {
		pr, err = m.deps.findArchivePR(ctx, ms.Number)
		if err != nil {
			return fresh, nil, pr, fmt.Errorf("find open archive PR: %w", err)
		}
		if pr.Number == 0 {
			return fresh, nil, pr, fmt.Errorf("%w: no verified open archive PR", errMilestoneIneligible)
		}
	}
	issues, err := m.readMilestoneIssues(ctx, fresh)
	if err != nil {
		return fresh, nil, pr, err
	}
	return fresh, issues, pr, nil
}

func (m *lifecycleManager) readMilestoneIssues(ctx context.Context, ms github.MilestoneInfo) ([]github.Issue, error) {
	issues, err := m.deps.listMilestoneIssues(ctx, ms)
	if err != nil {
		return nil, fmt.Errorf("refresh milestone issues: %w", err)
	}
	if err := milestoneIssueEligibility(issues); err != nil {
		return nil, err
	}
	return issues, nil
}

func milestoneEligibility(ms github.MilestoneInfo, originalTitle string) error {
	return checkMilestone(ms, originalTitle, 0)
}

func milestoneMayCountArchive(ms github.MilestoneInfo, originalTitle string) bool {
	return ms.OpenIssues == 1 && checkMilestone(ms, originalTitle, 1) == nil
}

func checkMilestone(ms github.MilestoneInfo, originalTitle string, maxOpen int) error {
	switch {
	case !strings.EqualFold(strings.TrimSpace(ms.State), "open"):
		return fmt.Errorf("%w: state %q", errMilestoneIneligible, ms.State)
	case !strings.HasPrefix(strings.TrimSpace(ms.Title), github.ReleaseMilestonePrefix):
		return fmt.Errorf("%w: title %q is not a release title", errMilestoneIneligible, ms.Title)
	case ms.Title != originalTitle:
		return fmt.Errorf("%w: renamed to %q", errMilestoneIneligible, ms.Title)
	case ms.OpenIssues < 0 || ms.OpenIssues > maxOpen || ms.ClosedIssues <= 0:
		return fmt.Errorf("%w: %d open and %d closed issues", errMilestoneIneligible, ms.OpenIssues, ms.ClosedIssues)
	}
	return nil
}

func milestoneIssueEligibility(issues []github.Issue) error {
	var open []int
	for _, iss := range issues {
		if !strings.EqualFold(iss.State, "CLOSED") {
			open = append(open, iss.Number)
		}
	}
	if len(open) > 0 {
		return fmt.Errorf("%w: open issues %v", errMilestoneIneligible, open)
	}
	if len(issues) == 0 {
		return fmt.Errorf("%w: no closed issues", errMilestoneIneligible)
	}
	return nil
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

// milestoneChangeReferences discovers references in the Milestone description
// and the bodies of its Feature issues.
func milestoneChangeReferences(ms github.MilestoneInfo, issues []github.Issue) []string {
	texts := []string{ms.Description}
	for _, iss := range issues {
		if iss.HasLabel(featureLabel) {
			texts = append(texts, iss.Body)
		}
	}
	return github.ExtractOpenSpecChanges(texts...)
}

// changesToVerify retains earlier references even if they were removed from
// the Milestone. New references and completed archives require verification.
func changesToVerify(referenced, current []string, archived bool) (names []string, verify bool) {
	names = unionStrings(referenced, current)
	return names, archived || len(names) > len(referenced)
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
func (m *lifecycleManager) archive(ctx context.Context, logger *slog.Logger, ms github.MilestoneInfo, pr github.ArchivePR, changes []string, resume archiveResumeFunc) (runner.PROutcome, error) {
	// One run covers the archive coder, its conflict repairs and the merge
	// wait, correlated through ctx.
	tr := m.tele.beginArchive(ms, changes)
	outcome, err := m.archiveRun(withTrace(ctx, tr), logger, ms, pr, changes, resume)
	tr.finishArchive(outcome, err)
	return outcome, err
}

// archiveRun archives changes and waits for the archive PR to merge.
func (m *lifecycleManager) archiveRun(ctx context.Context, logger *slog.Logger, ms github.MilestoneInfo, pr github.ArchivePR, changes []string, resume archiveResumeFunc) (runner.PROutcome, error) {
	tr := traceFrom(ctx)
	if pr.Number != 0 {
		logger.Info("lifecycle: reusing open archive PR", "pr_url", pr.URL)
	} else {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		logger.Info("lifecycle: archiving active OpenSpec changes", "changes", changes)
		published, err := m.deps.runArchive(ctx, ms, changes, resume)
		if err != nil {
			return "", err
		}
		pr = published
		logger.Info("lifecycle: archive PR ready", "pr_url", pr.URL)
	}
	tr.published(pr.URL, pr.Branch)
	endWait := tr.waitMerge()
	outcome := m.deps.waitForMerge(ctx, pr)
	endWait(string(outcome))
	logger.Info("lifecycle: archive PR wait completed", "pr_url", pr.URL, "outcome", outcome)
	return outcome, nil
}

// archiveResumePlan tells the archive runner how to continue after a
// provider quota pause.
type archiveResumePlan struct {
	// openPR is an archive PR for the Milestone opened meanwhile; the runner
	// returns it instead of running the coder again.
	openPR github.ArchivePR
	// changes are the referenced changes still active on refreshed
	// origin/main; empty means nothing is left to archive.
	changes []string
}

// archiveResumeFunc rechecks the Milestone after a provider quota pause.
// Ineligibility stops the archive, and a confirmed PR identity conflict fails
// the attempt so the Milestone enters the normal failure cooldown.
type archiveResumeFunc func(ctx context.Context) (archiveResumePlan, error)

// errArchiveNotNeeded reports that no referenced OpenSpec change remained
// active on origin/main when an archive resumed after a quota pause.
var errArchiveNotNeeded = errors.New("no active OpenSpec changes remain to archive")

// archiveResume returns the post-pause recheck for ms. It refreshes the
// Milestone eligibility, looks for an open archive PR and re-resolves the
// referenced changes on a refreshed origin/main, adding new references to
// *referenced so the final closure checks cover them. Transient failures are
// retried after the poll interval so the retained worktree is not discarded.
func (m *lifecycleManager) archiveResume(logger *slog.Logger, ms github.MilestoneInfo, referenced *[]string) archiveResumeFunc {
	return func(ctx context.Context) (archiveResumePlan, error) {
		for {
			plan, err := m.resumePlan(ctx, ms, referenced)
			switch {
			case err == nil:
				return plan, nil
			case ctx.Err() != nil:
				return archiveResumePlan{}, ctx.Err()
			case errors.Is(err, errMilestoneIneligible), errors.Is(err, github.ErrArchivePRIdentity):
				return archiveResumePlan{}, err
			}
			wait := m.poll
			if wait <= 0 {
				wait = time.Second
			}
			logger.Warn("lifecycle: could not recheck milestone after quota pause; retrying", "err", err, "wait", wait.String())
			if err := sleepCtx(ctx, wait); err != nil {
				return archiveResumePlan{}, err
			}
		}
	}
}

// resumePlan performs one post-pause recheck of ms for archiveResume.
func (m *lifecycleManager) resumePlan(ctx context.Context, ms github.MilestoneInfo, referenced *[]string) (archiveResumePlan, error) {
	fresh, issues, pr, err := m.refreshArchiveMilestone(ctx, ms, false)
	if err != nil {
		return archiveResumePlan{}, err
	}
	*referenced = unionStrings(*referenced, milestoneChangeReferences(fresh, issues))
	if pr.Number == 0 {
		pr, err = m.deps.findArchivePR(ctx, ms.Number)
		if err != nil {
			return archiveResumePlan{}, fmt.Errorf("find open archive PR: %w", err)
		}
	}
	if pr.Number != 0 {
		return archiveResumePlan{openPR: pr}, nil
	}
	active, err := m.existingChanges(ctx, *referenced)
	if err != nil {
		return archiveResumePlan{}, err
	}
	return archiveResumePlan{changes: active}, nil
}

// failMilestone logs err, puts the Milestone on cooldown and returns a failed result.
func (m *lifecycleManager) failMilestone(logger *slog.Logger, msg string, err error, number int) factory.IdleResult {
	until := m.clock().Add(m.poll)
	m.cooldowns[number] = until
	logger.Warn(msg, "err", err, "cooldown_until", until.Format(time.RFC3339))
	return factory.IdleResult{Failed: true}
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
			listOpenPRs: func(ctx context.Context) ([]github.PullRequest, error) {
				return github.ListOpenPRs(ctx, owner, repo)
			},
			findArchivePR: func(ctx context.Context, n int) (github.ArchivePR, error) {
				return github.FindOpenArchivePR(ctx, owner, repo, n)
			},
			runArchive: func(ctx context.Context, ms github.MilestoneInfo, changes []string, resume archiveResumeFunc) (github.ArchivePR, error) {
				a := &archiveRunner{cfg: cfg, repoRoot: repoRoot, logDir: logDir, wm: wm, logger: logger, gate: gate, registry: registry}
				return a.run(ctx, ms, changes, resume)
			},
			waitForMerge: func(ctx context.Context, pr github.ArchivePR) runner.PROutcome {
				return waitForArchiveMerge(ctx, cfg.Repo, pr, poll, logger, registry, repair)
			},
		},
	}
}

// waitForArchiveMerge monitors an archive PR until it is merged or closed.
// Eligible conflicts can be repaired in a fresh worktree. A PR already
// watched elsewhere is observed without attempting a second repair.
func waitForArchiveMerge(ctx context.Context, repo string, pr github.ArchivePR, poll time.Duration, logger *slog.Logger,
	registry *prRegistry, repair *publishedRepair,
) runner.PROutcome {
	prRepo, number, err := runner.ParsePRURL(pr.URL)
	if err != nil || !strings.EqualFold(prRepo, repo) || number != pr.Number ||
		pr.MilestoneNumber <= 0 || pr.Branch != github.ArchiveBranchName(pr.MilestoneNumber) || pr.HeadSHA == "" {
		logger.Warn("lifecycle: cannot monitor unverified archive PR", "pr_number", pr.Number)
		return runner.PRClosed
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
		return runner.PRClosed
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
		snapshot:   runner.FetchPRSnapshot,
		branchHead: fetchBranchHead,
		validateSnapshot: func(snap runner.PRSnapshot) error {
			head := state.expectedHead
			if state.externalHead != "" && !snap.IsMerged() && runner.IsFullCommitSHA(snap.HeadSHA) {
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
		mon.onConflict = func(ctx context.Context, snap runner.PRSnapshot) conflictAction {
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
		mon.report = func(ctx context.Context, head string, reason escalationReason) bool {
			return reportArchiveConflict(ctx, logger, repo, pr, head, recoveredLabels, reason)
		}
	}
	return mon.run(ctx).toPROutcome()
}

// archiveRepairEligible checks write admission after the PR identity is verified.
func archiveRepairEligible(pr github.ArchivePR, snap runner.PRSnapshot) bool {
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
	return reportConflictWithAdmission(ctx, logger, repo, pr.URL, reason, func(snap runner.PRSnapshot) bool {
		return verifyArchiveSnapshot(pr, snap, head) == nil && publication.admit(snap, head) == nil &&
			archiveRepairEligible(pr, snap)
	})
}

func verifyArchiveSnapshot(pr github.ArchivePR, snap runner.PRSnapshot, head string) error {
	switch {
	case !snap.URLVerified || snap.Number != pr.Number:
		return fmt.Errorf("%w: expected PR #%d", github.ErrArchivePRIdentity, pr.Number)
	case !snap.SameRepo || snap.BaseRefName != "main" || snap.HeadRefName != pr.Branch:
		return fmt.Errorf("%w: expected branch %s in the configured repository targeting main", github.ErrArchivePRIdentity, pr.Branch)
	case snap.MilestoneNumber != pr.MilestoneNumber:
		return fmt.Errorf("%w: expected milestone #%d, got #%d", github.ErrArchivePRIdentity, pr.MilestoneNumber, snap.MilestoneNumber)
	case !runner.IsFullCommitSHA(head) || !strings.EqualFold(snap.HeadSHA, head):
		return fmt.Errorf("%w: expected head %s, got %q", github.ErrArchivePRIdentity, head, snap.HeadSHA)
	case !snap.IsMerged() && !snap.IsClosed() && snap.State != "OPEN":
		return fmt.Errorf("%w: unknown PR state %q", github.ErrArchivePRIdentity, snap.State)
	}
	return nil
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
func (a *archiveRunner) run(ctx context.Context, ms github.MilestoneInfo, changes []string, resume archiveResumeFunc) (github.ArchivePR, error) {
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
	resp *runner.CoderResult, coder *runner.SubprocessCoder, resume archiveResumeFunc,
) (_ github.ArchivePR, watched string, _ error) {
	branch := github.ArchiveBranchName(ms.Number)
	name := archiveWorktreeName(ms.Number)

	// Verify the actual checkout is the archive branch, origin is the
	// configured repository and any coder-supplied PR matches before any
	// GitHub write or wait.
	if ctx.Err() != nil {
		return github.ArchivePR{}, "", fmt.Errorf("archive publication: %w", ctx.Err())
	}
	checkout, suppliedPR, err := runner.VerifyPublication(ctx, runner.PublicationRequest{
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
	repairer := newHostRepairer(a.cfg.Repo, dir, checkout.Branch, "OpenSpec archive for "+ms.Title, prompt, logger,
		func(attempt int) runner.Coder {
			return a.gate.gateCoder(a.newCoder(fmt.Sprintf("%s-conflict-%d", name, attempt), logger), roleConflict)
		}).resumeAfterPause(a.gate, archiveRepairRevalidator(resume))
	var supplied github.ArchivePR
	if suppliedPR != nil {
		supplied = github.ArchivePR{
			URL: suppliedPR.URL, Number: suppliedPR.Number, Branch: branch, HeadSHA: checkout.HeadSHA, MilestoneNumber: ms.Number,
		}
		snap, err := runner.FetchPRSnapshot(ctx, a.cfg.Repo, supplied.URL)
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
	resume archiveResumeFunc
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
		if plan.openPR.Number != 0 {
			return archiveCoderResult{openPR: plan.openPR}, nil
		}
		if len(plan.changes) == 0 {
			return archiveCoderResult{}, errArchiveNotNeeded
		}
		if prompt, err = l.build(plan.changes); err != nil {
			return archiveCoderResult{}, err
		}
		// A call skipped before it started changed nothing, but once any
		// attempt was interrupted every later one continues its work.
		resumed = resumed || interrupted
		attemptPrompt = prompt
		if resumed {
			attemptPrompt += archiveResumeNote
		}
		logger.Info("resuming archive after quota pause", "provider", l.provider, "attempt", attempt+1, "changes", plan.changes)
	}
}

// archiveRepairRevalidator adapts the post-pause milestone recheck for an
// archive conflict repair that was interrupted before the archive PR was
// published. An open archive PR or nothing left to archive means the work is
// no longer ours to continue; a failed recheck stops it as well, like an
// interrupted archive coder. A nil resume skips the check.
func archiveRepairRevalidator(resume archiveResumeFunc) func(ctx context.Context) error {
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
		case plan.openPR.Number != 0:
			return fmt.Errorf("%w: archive PR %s is already open", errImplementationStale, plan.openPR.URL)
		case len(plan.changes) == 0:
			return fmt.Errorf("%w: %w", errImplementationStale, errArchiveNotNeeded)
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
	sb.WriteString("**Active OpenSpec changes to archive:**\n\n")
	for _, c := range changes {
		fmt.Fprintf(&sb, "- `openspec/changes/%s/`\n", c)
	}
	if d := strings.TrimSpace(ms.Description); d != "" {
		fmt.Fprintf(&sb, "\n**Description:**\n\n%s\n", d)
	}
	return sb.String(), nil
}
