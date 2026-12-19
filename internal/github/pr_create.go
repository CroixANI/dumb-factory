package github

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// CreatePRRequest holds the explicit parameters of one gh pr create call.
// The caller owns every value: this package neither trims nor defaults them.
type CreatePRRequest struct {
	// Repo is the "owner/repo" repository.
	Repo string
	// Head is the branch to open the pull request from.
	Head string
	// Base is the branch to merge into.
	Base string
	// Title and Body are the pull request title and body.
	Title string
	Body  string
	// Milestone is the Milestone title; empty omits --milestone.
	Milestone string
	// Draft appends --draft.
	Draft bool
}

// maxCreateOutputSnippet bounds the gh output quoted in an error.
const maxCreateOutputSnippet = 200

// CreatePR runs gh pr create once for req and returns the first http(s) URL
// line of its output. It never retries, so a lost response is reported as an
// error and the caller decides what to do. Output without a URL is an error
// quoting the first 200 bytes of that output.
func (c *Client) CreatePR(ctx context.Context, req CreatePRRequest) (string, error) {
	args := []string{
		"pr", "create",
		"--repo", req.Repo,
		"--head", req.Head,
		"--base", req.Base,
		"--title", req.Title,
		"--body", req.Body,
	}
	if req.Milestone != "" {
		args = append(args, "--milestone", req.Milestone)
	}
	if req.Draft {
		args = append(args, "--draft")
	}
	out, err := c.run(ctx, args...)
	if err != nil {
		return "", fmt.Errorf("gh pr create: %w", err)
	}
	prURL := extractCreatedPRURL(out)
	if prURL == "" {
		return "", fmt.Errorf("gh pr create returned unexpected output: %q", truncateOutput(out, maxCreateOutputSnippet))
	}
	return prURL, nil
}

// IssueMilestone returns the trimmed Milestone title of issue number in repo
// through gh issue view, or "" when the issue has no Milestone. gh and
// decoding errors are returned unwrapped.
func (c *Client) IssueMilestone(ctx context.Context, repo string, number int) (string, error) {
	out, err := c.run(ctx, "issue", "view", strconv.Itoa(number),
		"--repo", repo,
		"--json", "milestone",
	)
	if err != nil {
		return "", err
	}
	var v struct {
		Milestone *struct {
			Title string `json:"title"`
		} `json:"milestone"`
	}
	if err := json.Unmarshal([]byte(out), &v); err != nil {
		return "", err
	}
	if v.Milestone == nil {
		return "", nil
	}
	return strings.TrimSpace(v.Milestone.Title), nil
}

// extractCreatedPRURL returns the first line of out that starts with
// http:// or https:// after trimming, or "" when there is none.
func extractCreatedPRURL(out string) string {
	for _, line := range strings.Split(out, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "https://") || strings.HasPrefix(trimmed, "http://") {
			return trimmed
		}
	}
	return ""
}

// truncateOutput shortens s to at most maxLen bytes and marks a cut with an
// ellipsis. It cuts on bytes, not runes.
func truncateOutput(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen] + "…"
}
