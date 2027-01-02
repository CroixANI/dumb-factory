package factory

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"dumb-factory/internal/github"
	"dumb-factory/internal/scheduling"
)

type IssueSource interface {
	OpenIssues(ctx context.Context) ([]github.Issue, error)
	BlockingIssues(ctx context.Context, issue github.Issue, openNums map[int]bool, logger *slog.Logger) ([]string, string, error)
	DispatchState(ctx context.Context, number int) (reopens int, open bool, err error)
}

type GitHubIssues struct {
	Owner, Repo string
}

func (g GitHubIssues) OpenIssues(ctx context.Context) ([]github.Issue, error) {
	return github.OpenIssues(ctx, g.Owner, g.Repo)
}

func (g GitHubIssues) BlockingIssues(ctx context.Context, issue github.Issue, openNums map[int]bool, logger *slog.Logger) ([]string, string, error) {
	return github.BlockingIssues(ctx, g.Owner, g.Repo, issue, openNums, logger)
}

func (g GitHubIssues) DispatchState(ctx context.Context, number int) (int, bool, error) {
	return github.DispatchState(ctx, g.Owner, g.Repo, number)
}

type CoderReadiness func(github.Issue) (ready bool, retryAt time.Time)

type SelectOptions struct {
	Repo          string
	RequiredLabel string
	Approve       func(context.Context, github.Issue) error
	CoderLabels   func(github.Issue) error
	CoderReady    CoderReadiness
	Logger        *slog.Logger
	Exclude       map[int]bool
	Merged        map[int]int
}

func SelectIssues(ctx context.Context, src IssueSource, opts SelectOptions, limit int) ([]github.Issue, error) {
	if limit < 1 {
		return nil, nil
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}

	issues, err := src.OpenIssues(ctx)
	if err != nil {
		return nil, err
	}
	scheduling.Rank(issues, func(issue github.Issue) int { return issue.Number })

	logger.Debug("fetched open issues", "repo", opts.Repo, "open_count", len(issues))

	openNums := make(map[int]bool, len(issues))
	for _, iss := range issues {
		openNums[iss.Number] = true
	}

	search, _ := ctx.Value(discoveryKey{}).(*discovery)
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
				if search != nil && !errors.Is(err, github.ErrApprovalRefused) {
					search.incomplete = true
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
			if search != nil {
				search.incomplete = true
			}
			logger.Warn("blocker data incomplete; deferring issue",
				"issue", iss.Number,
				"err", err,
			)
			continue
		case scheduling.Blocked:
			if search != nil {
				search.blockers = append(search.blockers, blockers)
			}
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
				if search != nil {
					search.incomplete = true
				}
				logger.Warn("cannot verify issue before dispatch", "issue", iss.Number)
				continue
			case scheduling.ClosedOrMerged:
				logger.Debug("skipping closed or already merged issue", "issue", iss.Number)
				continue
			}
			iss.ReopenCount = count
		}
		if opts.CoderLabels != nil {
			if err := opts.CoderLabels(iss); err != nil {
				logger.Warn("skipping issue with invalid coder labels", "issue", iss.Number, "err", err)
				continue
			}
		}
		if opts.CoderReady != nil {
			if ready, retryAt := opts.CoderReady(iss); !ready {
				if search != nil {
					search.pausedIssues = append(search.pausedIssues, pausedIssue{issue: iss, retryAt: retryAt, ready: opts.CoderReady})
				}
				logger.Info("skipping issue while its coder waits for a provider quota", "issue", iss.Number, "labels", iss.LabelNames())
				continue
			}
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
