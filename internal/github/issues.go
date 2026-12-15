// Package github provides functions for fetching and filtering GitHub issues
// via the gh CLI (GraphQL and REST endpoints).
package github

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Issue holds the fields we care about from gh issue list / view.
type Issue struct {
	Number int    `json:"number"`
	Title  string `json:"title"`
	Body   string `json:"body"`
	State  string `json:"state"`
}

// blockedByPattern matches lines like "Blocked by #42" or "blocked by #42".
var blockedByPattern = regexp.MustCompile(`(?i)blocked\s+by\s+#(\d+)`)

// NextWorkableIssue returns the lowest-numbered open issue that is not blocked
// by any other open issue, or nil if none exist.
func NextWorkableIssue(owner, repo string) (*Issue, error) {
	// List all open issues (up to 100; enough for most repos).
	out, err := ghRun("issue", "list",
		"--repo", owner+"/"+repo,
		"--state", "open",
		"--json", "number,title,body,state",
		"--limit", "100",
	)
	if err != nil {
		return nil, fmt.Errorf("gh issue list: %w", err)
	}

	var issues []Issue
	if err := json.Unmarshal([]byte(out), &issues); err != nil {
		return nil, fmt.Errorf("parse issue list: %w", err)
	}

	// Sort ascending by number (gh list returns newest-first by default).
	sortIssues := func(a []Issue) {
		sort.Slice(a, func(i, j int) bool {
			return a[i].Number < a[j].Number
		})
	}
	sortIssues(issues)

	// Build set of open issue numbers for O(1) lookup in blocked checks.
	openNums := make(map[int]bool, len(issues))
	for _, iss := range issues {
		openNums[iss.Number] = true
	}

	for _, iss := range issues {
		blocked, err := IsBlocked(owner, repo, iss.Number, openNums)
		if err != nil {
			// Log and skip; don't crash the whole loop.
			fmt.Fprintf(os.Stderr, "warn: checking blocked status of #%d: %v\n", iss.Number, err)
			continue
		}
		if !blocked {
			// copy: pre-Go-1.22 loop variable capture
			issueCopy := iss
			return &issueCopy, nil
		}
	}
	return nil, nil
}

// IsBlocked reports whether issue `number` is blocked by any currently open issue.
//
// Primary approach: GitHub GraphQL `trackedInIssues` field.
// Fallback: scan the issue body for "Blocked by #NNN" text.
//
// Note: GitHub's native "Blocked by" relationship (shown in the sidebar) is a
// Projects feature and is not exposed via the standard Issues GraphQL API as of
// 2024. The `trackedInIssues` field covers sub-issue/task tracking, not the
// sidebar "blocked by" link. The body-text fallback covers that case.
func IsBlocked(owner, repo string, number int, openNums map[int]bool) (bool, error) {
	blocked, err := isBlockedGraphQL(owner, repo, number, openNums)
	if err == nil {
		return blocked, nil
	}
	// GraphQL failed (field may not exist on this plan); fall back to body text.
	return isBlockedBodyText(owner, repo, number, openNums)
}

// isBlockedGraphQL queries trackedInIssues to find blocking open issues.
func isBlockedGraphQL(owner, repo string, number int, openNums map[int]bool) (bool, error) {
	query := `query($owner: String!, $repo: String!, $number: Int!) {
  repository(owner: $owner, name: $repo) {
    issue(number: $number) {
      trackedInIssues(first: 10) {
        nodes { number state }
      }
    }
  }
}`
	out, err := ghRun("api", "graphql",
		"-f", "query="+query,
		"-F", "owner="+owner,
		"-F", "repo="+repo,
		"-F", fmt.Sprintf("number=%d", number),
	)
	if err != nil {
		return false, fmt.Errorf("graphql: %w", err)
	}

	var result struct {
		Data struct {
			Repository struct {
				Issue struct {
					TrackedInIssues struct {
						Nodes []struct {
							Number int    `json:"number"`
							State  string `json:"state"`
						} `json:"nodes"`
					} `json:"trackedInIssues"`
				} `json:"issue"`
			} `json:"repository"`
		} `json:"data"`
		Errors []struct{ Message string } `json:"errors"`
	}
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		return false, err
	}
	if len(result.Errors) > 0 {
		return false, fmt.Errorf("graphql error: %s", result.Errors[0].Message)
	}

	for _, node := range result.Data.Repository.Issue.TrackedInIssues.Nodes {
		if strings.EqualFold(node.State, "OPEN") && openNums[node.Number] {
			return true, nil
		}
	}
	return false, nil
}

// isBlockedBodyText checks the issue body for "Blocked by #NNN" patterns.
func isBlockedBodyText(owner, repo string, number int, openNums map[int]bool) (bool, error) {
	out, err := ghRun("issue", "view", strconv.Itoa(number),
		"--repo", owner+"/"+repo,
		"--json", "body",
	)
	if err != nil {
		return false, fmt.Errorf("gh issue view: %w", err)
	}

	var v struct{ Body string }
	if err := json.Unmarshal([]byte(out), &v); err != nil {
		return false, err
	}

	for _, m := range blockedByPattern.FindAllStringSubmatch(v.Body, -1) {
		n, _ := strconv.Atoi(m[1])
		if openNums[n] {
			return true, nil
		}
	}
	return false, nil
}

// ghRun runs `gh <args>` and returns stdout trimmed of surrounding whitespace.
func ghRun(args ...string) (string, error) {
	cmd := exec.Command("gh", args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("%w: %s", err, stderr.String())
	}
	return strings.TrimSpace(stdout.String()), nil
}
