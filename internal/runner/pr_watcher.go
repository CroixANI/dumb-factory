package runner

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"time"
)

// PROutcome describes how WaitForMerge terminated.
type PROutcome string

const (
	// PRMerged indicates the pull request was merged.
	PRMerged PROutcome = "merged"
	// PRClosed indicates the pull request was closed without merging.
	PRClosed PROutcome = "closed"
	// PRCanceled indicates waiting was canceled via context.
	PRCanceled PROutcome = "canceled"
)

// WaitForMerge polls prURL until the PR is merged, closed, or ctx is canceled,
// sleeping poll between checks.
func WaitForMerge(ctx context.Context, prURL string, poll time.Duration, logger *slog.Logger) PROutcome {
	if logger == nil {
		logger = slog.Default()
	}

	for {
		state, merged := prState(ctx, prURL, logger)
		if merged || strings.EqualFold(state, "MERGED") {
			logger.Info("PR merged", "pr_url", prURL)
			return PRMerged
		}
		if strings.EqualFold(state, "CLOSED") {
			logger.Warn("PR closed without merging", "pr_url", prURL)
			return PRClosed
		}

		if ctx.Err() != nil {
			logger.Info("stopped waiting for PR merge", "pr_url", prURL, "reason", ctx.Err())
			return PRCanceled
		}
		logger.Info("waiting for PR merge", "pr_url", prURL, "state", state, "poll", poll.String())

		timer := time.NewTimer(poll)
		select {
		case <-ctx.Done():
			timer.Stop()
			logger.Info("stopped waiting for PR merge", "pr_url", prURL, "reason", ctx.Err())
			return PRCanceled
		case <-timer.C:
		}
	}
}

// prState fetches the current state and mergedAt of a PR via the gh CLI.
// It returns the state string and whether the PR is considered merged.
func prState(ctx context.Context, prURL string, logger *slog.Logger) (state string, merged bool) {
	out, err := ghRunner(ctx, "pr", "view", prURL, "--json", "state,mergedAt")
	if err != nil {
		logger.Warn("failed to fetch PR state", "pr_url", prURL, "err", err)
		return "UNKNOWN", false
	}
	return parsePRState(out, prURL, logger)
}

func parsePRState(raw string, prURL string, logger *slog.Logger) (state string, merged bool) {
	var v struct {
		State    string `json:"state"`
		MergedAt string `json:"mergedAt"`
	}
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		logger.Warn("failed to parse PR state JSON", "pr_url", prURL, "err", err, "raw", truncate(raw, 200))
		return "UNKNOWN", false
	}
	// v.MergedAt != "" is sufficient; a non-empty timestamp means merged.
	return v.State, v.MergedAt != ""
}
