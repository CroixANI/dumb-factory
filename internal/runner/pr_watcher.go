package runner

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// WaitForMerge polls prURL until the PR is merged or closed, sleeping poll
// between checks. It prints status to stdout and returns when done.
func WaitForMerge(prURL string, poll time.Duration) {
	for {
		state, merged := prState(prURL)
		if merged || strings.EqualFold(state, "MERGED") {
			return
		}
		if strings.EqualFold(state, "CLOSED") {
			fmt.Printf("[%s] PR was closed without merging.\n", timestamp())
			return
		}

		// --- v2: Reviewer role ---
		// Once a PR is open, optionally run a reviewer agent (e.g. agy -p) in a loop:
		//   reviewer.RunReviewCycle(prURL, cfg.Reviewer, cfg.ReviewerSkill, repoRoot)
		// RunReviewCycle posts review comments via gh, waits for the coder to address them,
		// and repeats until the PR has no open review requests, then signals merge-ready.
		// A separate internal/runner/reviewer.go will implement this.

		fmt.Printf("[%s] PR state=%s. Waiting %s…\n", timestamp(), state, poll)
		time.Sleep(poll)
	}
}

// prState fetches the current state and mergedAt of a PR via the gh CLI.
// It returns the state string and whether the PR is considered merged.
func prState(prURL string) (state string, merged bool) {
	out, err := ghRunPR("pr", "view", prURL, "--json", "state,mergedAt")
	if err != nil {
		fmt.Printf("warn: pr view error: %v\n", err)
		return "UNKNOWN", false
	}
	var v struct {
		State    string `json:"state"`
		MergedAt string `json:"mergedAt"`
	}
	if err := json.Unmarshal([]byte(out), &v); err != nil {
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
		return "", fmt.Errorf("%w: %s", err, stderr.String())
	}
	return strings.TrimSpace(stdout.String()), nil
}

// timestamp returns a short HH:MM:SS string.
func timestamp() string {
	return time.Now().Format("15:04:05")
}
