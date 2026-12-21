package release

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"time"

	"dumb-factory/internal/delivery"
	"dumb-factory/internal/github"
)

// closeCompletedMilestones closes eligible release/* Milestones, archiving
// their active OpenSpec changes via a PR first when enabled.
func (m *Reconciler) closeCompletedMilestones(ctx context.Context) IdleResult {
	logger := m.log()
	milestones, err := m.ops.listMilestones(ctx)
	if ctx.Err() != nil {
		return IdleResult{}
	}
	if err != nil {
		logger.Error("lifecycle: milestone listing failed", "err", err)
		return IdleResult{Failed: true}
	}
	if m.cooldowns == nil {
		m.cooldowns = make(map[int]time.Time)
	}

	var result IdleResult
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
				prs, err := m.ops.listOpenPRs(ctx)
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
		result = result.combine(m.reconcileMilestone(ctx, ms, reuseOnly))
	}
	return result
}

// errMilestoneIneligible marks a Milestone that must be skipped in this pass.
var errMilestoneIneligible = errors.New("milestone no longer eligible for closure")

// reconcileMilestone refreshes the Milestone and its issues before resolving
// archive work. Before closure it rechecks eligibility and, when archiving is
// enabled, verifies that every previously and newly referenced change is archived.
func (m *Reconciler) reconcileMilestone(ctx context.Context, ms github.MilestoneInfo, reuseOnly bool) IdleResult {
	logger := m.log().With("milestone", ms.Title, "milestone_number", ms.Number)

	var referenced []string
	archived := false
	if m.autoArchiveOpenSpec {
		fresh, issues, pr, err := m.refreshArchiveMilestone(ctx, ms, reuseOnly)
		switch {
		case ctx.Err() != nil || errors.Is(err, context.Canceled):
			return IdleResult{}
		case errors.Is(err, errMilestoneIneligible):
			logger.Info("lifecycle: milestone no longer eligible for archive; skipping", "reason", err)
			return IdleResult{}
		case err != nil:
			return m.failMilestone(logger, "lifecycle: failed to refresh milestone before archive", err, ms.Number)
		}

		referenced = milestoneChangeReferences(fresh, issues)
		var active []string
		if pr.Number == 0 && len(referenced) > 0 {
			active, err = m.existingChanges(ctx, referenced)
			if err != nil {
				if errors.Is(err, context.Canceled) {
					return IdleResult{}
				}
				return m.failMilestone(logger, "lifecycle: failed to resolve active OpenSpec changes", err, ms.Number)
			}
		}
		if pr.Number == 0 {
			pr, err = m.ops.findArchivePR(ctx, ms.Number)
			if ctx.Err() != nil {
				return IdleResult{}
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
				return IdleResult{}
			case errors.Is(err, errMilestoneIneligible):
				logger.Info("lifecycle: milestone changed during archive quota pause; leaving it open", "reason", err)
				return IdleResult{}
			case errors.Is(err, delivery.ErrArchiveNotNeeded):
				// Every referenced change left origin/main during the
				// pause. Verify that on a refreshed origin/main below
				// exactly as after an archive merge.
				logger.Info("lifecycle: no active OpenSpec changes remain after quota pause; verifying before closure")
				outcome = delivery.PRMerged
			default:
				return m.failMilestone(logger, "lifecycle: OpenSpec archive failed", err, ms.Number)
			}
			switch outcome {
			case delivery.PRMerged:
				archived = true
			case delivery.PRCanceled:
				logger.Info("lifecycle: archive PR wait canceled; leaving milestone open")
				return IdleResult{}
			default:
				return m.failMilestone(logger, "lifecycle: archive PR not merged; leaving milestone open",
					fmt.Errorf("archive PR outcome %q", outcome), ms.Number)
			}
		} else {
			logger.Info("lifecycle: no active OpenSpec changes remain")
		}
	}

	if ctx.Err() != nil {
		return IdleResult{}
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
					return IdleResult{}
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
				return IdleResult{}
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
				return IdleResult{}
			}
		}
	}

	if ctx.Err() != nil {
		return IdleResult{}
	}
	if err := m.ops.closeMilestone(ctx, ms.Number); err != nil {
		if ctx.Err() != nil {
			return IdleResult{}
		}
		// The PATCH may have been applied before its response was lost.
		// One fresh read decides; the write itself is never repeated.
		confirmed := m.milestoneClosed(ctx, logger, ms)
		if ctx.Err() != nil {
			return IdleResult{}
		}
		if !confirmed {
			return m.failMilestone(logger, "lifecycle: failed to close milestone", err, ms.Number)
		}
		logger.Info("lifecycle: close request returned an error, but GitHub confirms the milestone is closed", "err", err)
		return IdleResult{Changed: true}
	}
	logger.Info("lifecycle: closed completed milestone")
	return IdleResult{Changed: true}
}

// milestoneClosed reads ms once and reports whether GitHub shows exactly this
// Milestone as closed. A failed read, another number or title (the Milestone
// was replaced or renamed) and any state other than closed are not
// confirmation, so the caller keeps its failure.
func (m *Reconciler) milestoneClosed(ctx context.Context, logger *slog.Logger, ms github.MilestoneInfo) bool {
	fresh, err := m.readMilestone(ctx, ms.Number)
	switch {
	case err != nil:
		logger.Debug("lifecycle: could not confirm milestone closure", "err", err)
	case fresh.Number != ms.Number || fresh.Title != ms.Title:
		logger.Debug("lifecycle: milestone identity changed; closure not confirmed", "number", fresh.Number, "title", fresh.Title)
	case !strings.EqualFold(strings.TrimSpace(fresh.State), "closed"):
		logger.Debug("lifecycle: milestone not closed; closure not confirmed", "state", fresh.State)
	default:
		return true
	}
	return false
}

// recheckFailure reports operational refresh errors and skips Milestones
// whose eligibility changed during the pass.
func (m *Reconciler) recheckFailure(ctx context.Context, logger *slog.Logger, ms github.MilestoneInfo, err error) IdleResult {
	if ctx.Err() != nil {
		return IdleResult{}
	}
	if errors.Is(err, errMilestoneIneligible) {
		logger.Info("lifecycle: milestone changed before closure; leaving it open", "reason", err)
		return IdleResult{}
	}
	return m.failMilestone(logger, "lifecycle: failed to refresh milestone before closure; leaving it open", err, ms.Number)
}

// refreshMilestone fetches the current state of ms and its issues. It returns
// an error wrapping errMilestoneIneligible when ms was closed, renamed, lost
// its release title, gained open issues or has no closed issue.
func (m *Reconciler) refreshMilestone(ctx context.Context, ms github.MilestoneInfo) (github.MilestoneInfo, []github.Issue, error) {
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

func (m *Reconciler) readMilestone(ctx context.Context, number int) (github.MilestoneInfo, error) {
	if m.ops.getMilestone == nil {
		return github.MilestoneInfo{}, errors.New("milestone refresh unavailable")
	}
	fresh, err := m.ops.getMilestone(ctx, number)
	if err != nil {
		return github.MilestoneInfo{}, fmt.Errorf("refresh milestone: %w", err)
	}
	return fresh, nil
}

// refreshArchiveMilestone admits a new archive only with zero open issues.
// A single open item can be the attached archive PR. In that case require a
// verified PR and separately check that all actual issues are closed. For an
// eligible Milestone the caller looks for an existing PR before starting work.
func (m *Reconciler) refreshArchiveMilestone(ctx context.Context, ms github.MilestoneInfo, reuseOnly bool) (github.MilestoneInfo, []github.Issue, github.ArchivePR, error) {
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
		pr, err = m.ops.findArchivePR(ctx, ms.Number)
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

func (m *Reconciler) readMilestoneIssues(ctx context.Context, ms github.MilestoneInfo) ([]github.Issue, error) {
	issues, err := m.ops.listMilestoneIssues(ctx, ms)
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
func (m *Reconciler) existingChanges(ctx context.Context, names []string) ([]string, error) {
	base, err := m.ops.refreshMain(ctx)
	if err != nil {
		return nil, fmt.Errorf("refresh origin/main: %w", err)
	}
	var active []string
	for _, name := range names {
		ok, err := m.ops.changeExists(ctx, base, name)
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

// failMilestone logs err, puts the Milestone on cooldown and returns a failed result.
func (m *Reconciler) failMilestone(logger *slog.Logger, msg string, err error, number int) IdleResult {
	until := m.clock().Add(m.poll)
	m.cooldowns[number] = until
	logger.Warn(msg, "err", err, "cooldown_until", until.Format(time.RFC3339))
	return IdleResult{Failed: true}
}
