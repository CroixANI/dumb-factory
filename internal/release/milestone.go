package release

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"sort"
	"strings"
	"time"

	"dumb-factory/internal/delivery"
	"dumb-factory/internal/github"
	"dumb-factory/internal/store"
)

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
	m.forgetClosedMilestones(milestones)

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

var errMilestoneIneligible = errors.New("milestone no longer eligible for closure")

func (m *Reconciler) reconcileMilestone(ctx context.Context, ms github.MilestoneInfo, reuseOnly bool) IdleResult {
	logger := m.log().With("milestone", ms.Title, "milestone_number", ms.Number)

	var referenced []string
	archived := false
	var notNeeded *delivery.ArchiveTrace
	if m.autoArchiveOpenSpec {
		fresh, issues, pr, err := m.refreshArchiveMilestone(ctx, ms, reuseOnly)
		switch {
		case ctx.Err() != nil || errors.Is(err, context.Canceled):
			return IdleResult{}
		case errors.Is(err, errMilestoneIneligible):
			logger.Info("lifecycle: milestone no longer eligible for archive; skipping", "reason", err)
			return IdleResult{}
		case err != nil:
			return m.failMilestone(logger, "lifecycle: failed to refresh milestone before archive", err, ms)
		}

		referenced = milestoneChangeReferences(fresh, issues)
		var active []string
		if pr.Number == 0 && len(referenced) > 0 {
			active, err = m.existingChanges(ctx, referenced)
			if err != nil {
				if errors.Is(err, context.Canceled) {
					return IdleResult{}
				}
				return m.failMilestone(logger, "lifecycle: failed to resolve active OpenSpec changes", err, ms)
			}
		}
		if pr.Number == 0 {
			pr, err = m.ops.findArchivePR(ctx, ms.Number)
			if ctx.Err() != nil {
				return IdleResult{}
			}
			if err != nil {
				return m.failMilestone(logger, "lifecycle: failed to find open archive PR", err, ms)
			}
		}
		if pr.Number != 0 || len(active) > 0 {
			trace, outcome, err := m.archive(ctx, logger, fresh, pr, active, m.archiveResume(logger, fresh, &referenced))
			switch {
			case err == nil:
			case errors.Is(err, context.Canceled):
				return IdleResult{}
			case errors.Is(err, errMilestoneIneligible):
				logger.Info("lifecycle: milestone changed during archive quota pause; leaving it open", "reason", err)
				return IdleResult{}
			case errors.Is(err, delivery.ErrArchiveNotNeeded):
				logger.Info("lifecycle: no active OpenSpec changes remain after quota pause; verifying before closure")
				outcome, notNeeded = delivery.PRMerged, trace
			default:
				return m.failMilestone(logger, "lifecycle: OpenSpec archive failed", err, ms)
			}
			switch outcome {
			case delivery.PRMerged:
				archived = true
			case delivery.PRCanceled:
				logger.Info("lifecycle: archive PR wait canceled; leaving milestone open")
				return IdleResult{}
			default:
				return m.failMilestone(logger, "lifecycle: archive PR not merged; leaving milestone open",
					fmt.Errorf("archive PR outcome %q", outcome), ms)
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
		if names, verify := changesToVerify(referenced, current, archived); verify {
			remaining, err := m.existingChanges(ctx, names)
			if err != nil {
				if ctx.Err() != nil {
					return IdleResult{}
				}
				return m.failMilestone(logger, "lifecycle: failed to verify archived OpenSpec changes; leaving milestone open", err, ms)
			}
			if len(remaining) > 0 {
				return m.failMilestone(logger, "lifecycle: OpenSpec changes remain after archive; leaving milestone open",
					fmt.Errorf("active changes on origin/main: %s", strings.Join(remaining, ", ")), ms)
			}
			if ctx.Err() != nil {
				return IdleResult{}
			}
			final, finalIssues, err := m.refreshMilestone(ctx, ms)
			if err != nil {
				return m.recheckFailure(ctx, logger, ms, err)
			}
			latest := milestoneChangeReferences(final, finalIssues)
			if _, verify := changesToVerify(names, latest, false); verify {
				logger.Info("lifecycle: OpenSpec references changed during verification; leaving milestone open")
				return IdleResult{}
			}
			notNeeded.ConfirmNoWork()
		}
	}

	if ctx.Err() != nil {
		return IdleResult{}
	}
	if err := m.ops.closeMilestone(ctx, ms.Number); err != nil {
		if ctx.Err() != nil {
			return IdleResult{}
		}
		confirmed := m.milestoneClosed(ctx, logger, ms)
		if ctx.Err() != nil {
			return IdleResult{}
		}
		if !confirmed {
			return m.failMilestone(logger, "lifecycle: failed to close milestone", err, ms)
		}
		logger.Info("lifecycle: close request returned an error, but GitHub confirms the milestone is closed", "err", err)
		m.forgetMilestone(ms.Number)
		m.tele.MilestoneClosed(ms)
		return IdleResult{Changed: true}
	}
	logger.Info("lifecycle: closed completed milestone")
	m.forgetMilestone(ms.Number)
	m.tele.MilestoneClosed(ms)
	return IdleResult{Changed: true}
}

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

func (m *Reconciler) recheckFailure(ctx context.Context, logger *slog.Logger, ms github.MilestoneInfo, err error) IdleResult {
	if ctx.Err() != nil {
		return IdleResult{}
	}
	if errors.Is(err, errMilestoneIneligible) {
		logger.Info("lifecycle: milestone changed before closure; leaving it open", "reason", err)
		return IdleResult{}
	}
	return m.failMilestone(logger, "lifecycle: failed to refresh milestone before closure; leaving it open", err, ms)
}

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

func milestoneChangeReferences(ms github.MilestoneInfo, issues []github.Issue) []string {
	texts := []string{ms.Description}
	for _, iss := range issues {
		if iss.HasLabel(featureLabel) {
			texts = append(texts, iss.Body)
		}
	}
	return github.ExtractOpenSpecChanges(texts...)
}

func changesToVerify(referenced, current []string, archived bool) (names []string, verify bool) {
	names = unionStrings(referenced, current)
	return names, archived || len(names) > len(referenced)
}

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

const maxMilestoneRetryDelay = time.Hour

func (m *Reconciler) failMilestone(logger *slog.Logger, msg string, err error, ms github.MilestoneInfo) IdleResult {
	if m.cooldowns == nil {
		m.cooldowns = make(map[int]time.Time)
	}
	if m.failures == nil {
		m.failures = make(map[int]int)
	}
	failures := m.failures[ms.Number]
	if failures < math.MaxInt {
		failures++
	}
	m.failures[ms.Number] = failures
	failedAt := m.clock()
	until := failedAt.Add(milestoneRetryDelay(m.poll, failures))
	m.cooldowns[ms.Number] = until
	if failures >= store.StalledMilestoneFailures {
		m.tele.MilestoneStalled(ms, failedAt)
	}
	logger.Warn(msg, "err", err, "consecutive_failures", failures, "cooldown_until", until.Format(time.RFC3339))
	return IdleResult{Failed: true}
}

func milestoneRetryDelay(poll time.Duration, failures int) time.Duration {
	if poll <= 0 || poll >= maxMilestoneRetryDelay {
		return poll
	}
	delay := poll
	for doublings := 1; doublings < failures && delay < maxMilestoneRetryDelay; doublings++ {
		delay *= 2
	}
	return min(delay, maxMilestoneRetryDelay)
}

func (m *Reconciler) forgetClosedMilestones(open []github.MilestoneInfo) {
	listed := make(map[int]bool, len(open))
	for _, ms := range open {
		listed[ms.Number] = true
	}
	for number := range m.failures {
		if !listed[number] {
			m.forgetMilestone(number)
		}
	}
	for number := range m.cooldowns {
		if !listed[number] {
			m.forgetMilestone(number)
		}
	}
}

func (m *Reconciler) forgetMilestone(number int) {
	delete(m.failures, number)
	delete(m.cooldowns, number)
}
