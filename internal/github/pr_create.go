package github

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

type CreatePRRequest struct {
	Repo      string
	Head      string
	Base      string
	Title     string
	Body      string
	Milestone string
	Draft     bool
}

const maxCreateOutputSnippet = 200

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

func extractCreatedPRURL(out string) string {
	for _, line := range strings.Split(out, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "https://") || strings.HasPrefix(trimmed, "http://") {
			return trimmed
		}
	}
	return ""
}

func truncateOutput(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen] + "…"
}
