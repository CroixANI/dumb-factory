package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os/exec"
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
		state, merged := prState(prURL, logger)
		if merged || strings.EqualFold(state, "MERGED") {
			logger.Info("PR merged", "pr_url", prURL)
			return PRMerged
		}
		if strings.EqualFold(state, "CLOSED") {
			logger.Warn("PR closed without merging", "pr_url", prURL)
			return PRClosed
		}

		// --- v2: Reviewer role ---
		// Once a PR is open, optionally run a reviewer agent (e.g. agy -p) in a loop:
		//   reviewer.RunReviewCycle(prURL, cfg.Reviewer, cfg.ReviewerSkill, repoRoot)
		// RunReviewCycle posts review comments via gh, waits for the coder to address them,
		// and repeats until the PR has no open review requests, then signals merge-ready.
		// A separate internal/runner/reviewer.go will implement this.

		logger.Info("waiting for PR merge", "pr_url", prURL, "state", state, "poll", poll.String())

		select {
		case <-ctx.Done():
			logger.Info("stopped waiting for PR merge", "pr_url", prURL, "reason", ctx.Err())
			return PRCanceled
		case <-time.After(poll):
		}
	}
}

// prState fetches the current state and mergedAt of a PR via the gh CLI.
// It returns the state string and whether the PR is considered merged.
func prState(prURL string, logger *slog.Logger) (state string, merged bool) {
	out, err := ghRunPR("pr", "view", prURL, "--json", "state,mergedAt")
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

// ghRunPR runs `gh <args>` and returns stdout trimmed of surrounding whitespace.
// Duplicated from internal/github to keep runner self-contained and avoid a
// circular import. shortcut: share via a common internal/ghcli package if a
// third package needs it.
func ghRunPR(args ...string) (string, error) {
	cmd := exec.Command("gh", args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(stdout.String()), nil
}
