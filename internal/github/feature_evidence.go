package github

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

type FeatureIssue struct {
	Issue
	StateReason   string
	IsPullRequest bool
}

var featureIssueFields = []string{"number", "title", "body", "state", "state_reason", "labels", "milestone"}

func (c *Client) GetFeatureIssue(ctx context.Context, owner, repo string, number int) (FeatureIssue, error) {
	if number <= 0 {
		return FeatureIssue{}, fmt.Errorf("invalid issue number %d", number)
	}
	out, err := c.run(ctx, "api", fmt.Sprintf("repos/%s/%s/issues/%d", owner, repo, number))
	if err != nil {
		return FeatureIssue{}, fmt.Errorf("gh api issue %d: %w", number, classifyAPIError(err))
	}
	return ParseFeatureIssue([]byte(out), number)
}

func ParseFeatureIssue(raw []byte, number int) (FeatureIssue, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return FeatureIssue{}, fmt.Errorf("parse issue %d: %w", number, ErrIncomplete)
	}
	for _, key := range featureIssueFields {
		if _, ok := fields[key]; !ok {
			return FeatureIssue{}, fmt.Errorf("parse issue %d: missing %s: %w", number, key, ErrIncomplete)
		}
	}
	var item struct {
		Issue
		StateReason *string `json:"state_reason"`
	}
	if err := json.Unmarshal(raw, &item); err != nil {
		return FeatureIssue{}, fmt.Errorf("parse issue %d: %w: %w", number, ErrIncomplete, err)
	}
	state := strings.ToUpper(strings.TrimSpace(item.State))
	switch {
	case item.Number != number:
		return FeatureIssue{}, fmt.Errorf("parse issue %d: response describes issue %d: %w", number, item.Number, ErrIncomplete)
	case state != "OPEN" && state != "CLOSED":
		return FeatureIssue{}, fmt.Errorf("parse issue %d: invalid state %q: %w", number, item.State, ErrIncomplete)
	case string(fields["labels"]) == "null" || string(fields["title"]) == "null":
		return FeatureIssue{}, fmt.Errorf("parse issue %d: missing labels or title: %w", number, ErrIncomplete)
	}
	issue := FeatureIssue{Issue: item.Issue}
	issue.State = state
	if item.StateReason != nil {
		issue.StateReason = strings.ToLower(strings.TrimSpace(*item.StateReason))
	}
	if pr, ok := fields["pull_request"]; ok && string(pr) != "null" {
		issue.IsPullRequest = true
	}
	return issue, nil
}

type releaseMilestoneEvidence struct {
	Number       int     `json:"number"`
	Title        string  `json:"title"`
	Description  *string `json:"description"`
	State        string  `json:"state"`
	OpenIssues   *int    `json:"open_issues"`
	ClosedIssues *int    `json:"closed_issues"`
}

func (c *Client) ListOpenReleaseMilestonesVerified(ctx context.Context, owner, repo string) ([]MilestoneInfo, error) {
	items, err := restList[releaseMilestoneEvidence](ctx, c, fmt.Sprintf("repos/%s/%s/milestones?state=open", owner, repo))
	if err != nil {
		return nil, fmt.Errorf("list open milestones: %w", err)
	}
	seen := make(map[int]bool, len(items))
	out := []MilestoneInfo{}
	for _, m := range items {
		if m.Number <= 0 || strings.TrimSpace(m.Title) == "" || m.State != "open" ||
			m.OpenIssues == nil || *m.OpenIssues < 0 || m.ClosedIssues == nil || *m.ClosedIssues < 0 {
			return nil, fmt.Errorf("open milestones of %s/%s: invalid milestone %d: %w", owner, repo, m.Number, ErrIncomplete)
		}
		if seen[m.Number] || !strings.HasPrefix(strings.TrimSpace(m.Title), ReleaseMilestonePrefix) {
			continue
		}
		seen[m.Number] = true
		ms := MilestoneInfo{Number: m.Number, Title: m.Title, State: m.State, OpenIssues: *m.OpenIssues, ClosedIssues: *m.ClosedIssues}
		if m.Description != nil {
			ms.Description = *m.Description
		}
		out = append(out, ms)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Number < out[j].Number })
	return out, nil
}

func (c *Client) ListMilestoneIssuesVerified(ctx context.Context, owner, repo string, ms MilestoneInfo) ([]Issue, error) {
	if ms.Number <= 0 {
		return nil, fmt.Errorf("invalid milestone number %d", ms.Number)
	}
	path := fmt.Sprintf("repos/%s/%s/issues?state=all&milestone=%d&sort=created&direction=asc", owner, repo, ms.Number)
	items, err := restList[restIssue](ctx, c, path)
	if err != nil {
		return nil, fmt.Errorf("list milestone %d items: %w", ms.Number, err)
	}
	seen := make(map[int]bool, len(items))
	var issues []Issue
	for _, it := range items {
		state := strings.ToUpper(it.State)
		switch {
		case it.Number <= 0 || (state != "OPEN" && state != "CLOSED"):
			return nil, fmt.Errorf("milestone %d of %s/%s: invalid item %d: %w", ms.Number, owner, repo, it.Number, ErrIncomplete)
		case it.MilestoneTitle() != strings.TrimSpace(ms.Title):
			return nil, fmt.Errorf("milestone %d of %s/%s: item %d belongs to %q: %w", ms.Number, owner, repo, it.Number, it.MilestoneTitle(), ErrIncomplete)
		case seen[it.Number]:
			continue
		}
		seen[it.Number] = true
		if len(it.PullRequest) > 0 && string(it.PullRequest) != "null" {
			continue
		}
		iss := it.Issue
		iss.State = state
		issues = append(issues, iss)
	}
	if assigned := ms.OpenIssues + ms.ClosedIssues; len(seen) < assigned {
		return nil, fmt.Errorf("milestone %d of %s/%s: read %d of %d items: %w", ms.Number, owner, repo, len(seen), assigned, ErrIncomplete)
	}
	sort.Slice(issues, func(i, j int) bool { return issues[i].Number < issues[j].Number })
	return issues, nil
}
