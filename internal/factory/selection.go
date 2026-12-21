package factory

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"dumb-factory/internal/github"
	"dumb-factory/internal/scheduling"
)

// IssueSource is the set of GitHub reads issue selection depends on. The
// production implementation is GitHubIssues; tests supply offline fakes.
type IssueSource interface {
	// OpenIssues lists every open issue of the repository.
	OpenIssues(ctx context.Context) ([]github.Issue, error)
	// BlockingIssues returns the open blockers of issue and their source.
	// openNums holds every open issue number of the repository.
	BlockingIssues(ctx context.Context, issue github.Issue, openNums map[int]bool, logger *slog.Logger) ([]string, string, error)
	// DispatchState returns the fresh reopen count and open state of an issue.
	DispatchState(ctx context.Context, number int) (reopens int, open bool, err error)
}

// GitHubIssues reads issues of one repository through the github package.
type GitHubIssues struct {
	Owner, Repo string
}

// OpenIssues implements IssueSource.
func (g GitHubIssues) OpenIssues(ctx context.Context) ([]github.Issue, error) {
	return github.OpenIssues(ctx, g.Owner, g.Repo)
}

// BlockingIssues implements IssueSource.
func (g GitHubIssues) BlockingIssues(ctx context.Context, issue github.Issue, openNums map[int]bool, logger *slog.Logger) ([]string, string, error) {
	return github.BlockingIssues(ctx, g.Owner, g.Repo, issue, openNums, logger)
}

// DispatchState implements IssueSource.
func (g GitHubIssues) DispatchState(ctx context.Context, number int) (int, bool, error) {
	return github.DispatchState(ctx, g.Owner, g.Repo, number)
}

// SelectOptions controls which open issues are eligible for work.
type SelectOptions struct {
	// Repo names the repository ("owner/repo") in logs.
	Repo string
	// RequiredLabel, when non-empty, requires issues to carry this label.
	RequiredLabel string
	// Approve verifies public issues before allocating a slot.
	Approve func(context.Context, github.Issue) error
	// Logger receives selection and skip logs. Uses slog.Default() when nil.
	Logger *slog.Logger
	// Exclude lists issue numbers that must not be selected (for example,
	// issues already claimed by a running slot or linked to an open PR).
	Exclude map[int]bool
	// A non-nil Merged enables fresh dispatch checks. Each entry records the
	// reopen count when the worker that observed a merge was dispatched.
	Merged map[int]int
}

// SelectIssues returns up to limit lowest-numbered open issues that are
// eligible under opts, not listed in opts.Exclude, and not blocked by any
// other open issue. It returns nil when none exist or limit < 1.
// Blockers and fresh state are read lazily, only for candidates that passed
// the cheaper checks, and reading stops once limit issues are selected.
// Blocker checks stop as soon as ctx is canceled and the cancellation is
// returned instead of a partial selection.
func SelectIssues(ctx context.Context, src IssueSource, opts SelectOptions, limit int) ([]github.Issue, error) {
	if limit < 1 {
		return nil, nil
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}

	// List every page of open issues: a partial listing could hide a lower
	// eligible issue or an open textual blocker.
	issues, err := src.OpenIssues(ctx)
	if err != nil {
		return nil, err
	}
	scheduling.Rank(issues, func(issue github.Issue) int { return issue.Number })

	logger.Debug("fetched open issues", "repo", opts.Repo, "open_count", len(issues))

	// Build set of open issue numbers for O(1) lookup in blocked checks.
	openNums := make(map[int]bool, len(issues))
	for _, iss := range issues {
		openNums[iss.Number] = true
	}

	var selected []github.Issue
	requiredLabel := strings.TrimSpace(opts.RequiredLabel)
	for _, iss := range issues {
		if len(selected) >= limit {
			break
		}
		decision := scheduling.BeforeBlockers(
			opts.Exclude[iss.Number],
			iss.HasLabel(scheduling.FeatureLabel),
			requiredLabel == "" || iss.HasLabel(requiredLabel),
		)
		switch decision {
		case scheduling.Excluded:
			logger.Debug("skipping excluded issue",
				"issue", iss.Number,
				"title", iss.Title,
			)
			continue
		case scheduling.ParentFeature, scheduling.MissingRequiredLabel:
			reason := "parent feature (" + scheduling.FeatureLabel + ")"
			if decision == scheduling.MissingRequiredLabel {
				reason = "missing required label " + requiredLabel
			}
			logger.Debug("skipping issue",
				"issue", iss.Number,
				"title", iss.Title,
				"labels", iss.LabelNames(),
				"reason", reason,
			)
			continue
		}

		if opts.Approve != nil {
			iss.PublicApprovalRequired = true
			if !iss.HasLabel(github.ApprovalLabel) {
				continue
			}
			if err := opts.Approve(ctx, iss); err != nil {
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				logger.Warn("deferring issue without verified approval", "issue", iss.Number, "err", err)
				continue
			}
		}
		blockers, source, err := src.BlockingIssues(ctx, iss, openNums, logger)
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, fmt.Errorf("check blockers of issue #%d: %w", iss.Number, ctxErr)
		}
		switch scheduling.AfterBlockers(err == nil, len(blockers) > 0) {
		case scheduling.IncompleteBlockers:
			logger.Warn("blocker data incomplete; deferring issue",
				"issue", iss.Number,
				"err", err,
			)
			continue
		case scheduling.Blocked:
			logger.Info("skipping blocked issue",
				"issue", iss.Number,
				"title", iss.Title,
				"blocked_by", blockers,
				"source", source,
			)
			continue
		}

		if opts.Merged != nil {
			count, open, err := src.DispatchState(ctx, iss.Number)
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			previous, merged := opts.Merged[iss.Number]
			switch scheduling.AfterVerification(err == nil, open, count, previous, merged) {
			case scheduling.Unverified:
				logger.Warn("cannot verify issue before dispatch", "issue", iss.Number)
				continue
			case scheduling.ClosedOrMerged:
				logger.Debug("skipping closed or already merged issue", "issue", iss.Number)
				continue
			}
			iss.ReopenCount = count
		}
		logger.Debug("selected workable issue",
			"issue", iss.Number,
			"title", iss.Title,
			"labels", iss.LabelNames(),
		)
		selected = append(selected, iss)
	}
	return selected, nil
}
