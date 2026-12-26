package github

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

type ReleaseMilestone struct {
	Number       int
	Title        string
	State        string
	OpenIssues   int
	ClosedIssues int
	ClosedAt     *time.Time
	URL          string
}

type MergedPullRequest struct {
	Number   int
	URL      string
	MergedAt time.Time
}

type milestoneItem struct {
	Number       int        `json:"number"`
	Title        string     `json:"title"`
	State        string     `json:"state"`
	OpenIssues   *int       `json:"open_issues"`
	ClosedIssues *int       `json:"closed_issues"`
	ClosedAt     *time.Time `json:"closed_at"`
	URL          string     `json:"html_url"`
}

func (m milestoneItem) valid() bool {
	return m.Number > 0 && m.Title != "" && (m.State == "open" || m.State == "closed") &&
		m.OpenIssues != nil && *m.OpenIssues >= 0 && m.ClosedIssues != nil && *m.ClosedIssues >= 0
}

type milestoneContentItem struct {
	Number      int                        `json:"number"`
	PullRequest map[string]json.RawMessage `json:"pull_request"`
}

func (i milestoneContentItem) mergedPullRequest() (MergedPullRequest, bool, error) {
	raw, ok := i.PullRequest["merged_at"]
	if !ok {
		return MergedPullRequest{}, false, fmt.Errorf("pull request #%d without merged_at: %w", i.Number, ErrIncomplete)
	}
	var mergedAt *time.Time
	if err := json.Unmarshal(raw, &mergedAt); err != nil {
		return MergedPullRequest{}, false, fmt.Errorf("pull request #%d: %w: %w", i.Number, ErrIncomplete, err)
	}
	if mergedAt == nil {
		return MergedPullRequest{}, false, nil
	}
	var link string
	if err := json.Unmarshal(i.PullRequest["html_url"], &link); err != nil || link == "" || mergedAt.IsZero() {
		return MergedPullRequest{}, false, fmt.Errorf("invalid merged pull request #%d: %w", i.Number, ErrIncomplete)
	}
	return MergedPullRequest{Number: i.Number, URL: link, MergedAt: *mergedAt}, true, nil
}

func (c *Client) ListReleaseMilestones(ctx context.Context, owner, repo string) ([]ReleaseMilestone, error) {
	items, err := restList[milestoneItem](ctx, c, fmt.Sprintf("repos/%s/%s/milestones?state=all", owner, repo))
	if err != nil {
		return nil, err
	}
	out := []ReleaseMilestone{}
	for _, m := range items {
		if !m.valid() {
			return nil, fmt.Errorf("milestones of %s/%s: invalid milestone %d: %w", owner, repo, m.Number, ErrIncomplete)
		}
		if !strings.HasPrefix(m.Title, ReleaseMilestonePrefix) {
			continue
		}
		out = append(out, ReleaseMilestone{
			Number: m.Number, Title: m.Title, State: m.State, OpenIssues: *m.OpenIssues, ClosedIssues: *m.ClosedIssues,
			ClosedAt: m.ClosedAt, URL: m.URL,
		})
	}
	return out, nil
}

func (c *Client) ListMergedMilestonePullRequests(ctx context.Context, owner, repo string, milestone, assignedItems int) ([]MergedPullRequest, error) {
	path := fmt.Sprintf("repos/%s/%s/issues?state=all&milestone=%d&sort=created&direction=asc", owner, repo, milestone)
	items, err := restList[milestoneContentItem](ctx, c, path)
	if err != nil {
		return nil, err
	}
	seen := make(map[int]bool, len(items))
	out := []MergedPullRequest{}
	for _, item := range items {
		if item.Number <= 0 {
			return nil, fmt.Errorf("milestone %d of %s/%s: item without number: %w", milestone, owner, repo, ErrIncomplete)
		}
		if seen[item.Number] {
			continue
		}
		seen[item.Number] = true
		if item.PullRequest == nil {
			continue
		}
		pr, merged, err := item.mergedPullRequest()
		if err != nil {
			return nil, fmt.Errorf("milestone %d of %s/%s: %w", milestone, owner, repo, err)
		}
		if merged {
			out = append(out, pr)
		}
	}
	if len(seen) < assignedItems {
		return nil, fmt.Errorf("milestone %d of %s/%s: read %d of %d items: %w", milestone, owner, repo, len(seen), assignedItems, ErrIncomplete)
	}
	return out, nil
}
