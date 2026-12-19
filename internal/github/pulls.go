package github

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// PullRequest is an open pull request as listed by ListOpenPRs.
type PullRequest struct {
	// Number is the PR number.
	Number int
	// URL is the PR html_url.
	URL string
	// Draft reports whether the PR is a Draft.
	Draft bool
	// DraftKnown reports whether the listing supplied a Draft status.
	DraftKnown bool
	// HeadRef is the head branch name.
	HeadRef string
	// HeadSHA is the head commit.
	HeadSHA string
	// HeadRepo is the "owner/name" of the head repository ("" when deleted).
	HeadRepo string
	// BaseRef is the base branch name.
	BaseRef string
	// Labels are the PR label names.
	Labels []string
	// MilestoneNumber is the attached milestone number, or zero when absent.
	MilestoneNumber int
}

// HasLabel reports whether the PR carries label (case-insensitive).
func (p PullRequest) HasLabel(label string) bool {
	for _, l := range p.Labels {
		if strings.EqualFold(l, label) {
			return true
		}
	}
	return false
}

// HasLabelPrefix reports whether any PR label starts with prefix
// (case-insensitive).
func (p PullRequest) HasLabelPrefix(prefix string) bool {
	for _, l := range p.Labels {
		if strings.HasPrefix(strings.ToLower(l), strings.ToLower(prefix)) {
			return true
		}
	}
	return false
}

// ListOpenPRs returns every open pull request of owner/repo sorted by number.
// All pages are fetched; any failed page fails the whole listing.
func (c *Client) ListOpenPRs(ctx context.Context, owner, repo string) ([]PullRequest, error) {
	type restPR struct {
		Number  int    `json:"number"`
		HTMLURL string `json:"html_url"`
		Draft   *bool  `json:"draft"`
		Head    struct {
			Ref  string `json:"ref"`
			SHA  string `json:"sha"`
			Repo *struct {
				FullName string `json:"full_name"`
			} `json:"repo"`
		} `json:"head"`
		Base struct {
			Ref string `json:"ref"`
		} `json:"base"`
		Labels    []Label `json:"labels"`
		Milestone *struct {
			Number int `json:"number"`
		} `json:"milestone"`
	}
	raw, err := restList[restPR](ctx, c, fmt.Sprintf("repos/%s/%s/pulls?state=open", owner, repo))
	if err != nil {
		return nil, fmt.Errorf("list open PRs: %w", err)
	}
	out := make([]PullRequest, 0, len(raw))
	for _, r := range raw {
		pr := PullRequest{
			Number:     r.Number,
			URL:        r.HTMLURL,
			Draft:      r.Draft != nil && *r.Draft,
			DraftKnown: r.Draft != nil,
			HeadRef:    r.Head.Ref,
			HeadSHA:    strings.ToLower(r.Head.SHA),
			BaseRef:    r.Base.Ref,
		}
		if r.Head.Repo != nil {
			pr.HeadRepo = r.Head.Repo.FullName
		}
		if r.Milestone != nil {
			pr.MilestoneNumber = r.Milestone.Number
		}
		for _, l := range r.Labels {
			pr.Labels = append(pr.Labels, l.Name)
		}
		out = append(out, pr)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Number < out[j].Number })
	return out, nil
}

// GetIssue returns issue number of owner/repo with its title, body, state,
// labels and Milestone.
func (c *Client) GetIssue(ctx context.Context, owner, repo string, number int) (Issue, error) {
	out, err := c.run(ctx, "issue", "view", strconv.Itoa(number), "--repo", owner+"/"+repo,
		"--json", "number,title,body,state,labels,milestone")
	if err != nil {
		return Issue{}, fmt.Errorf("gh issue view %d: %w", number, err)
	}
	var iss Issue
	if err := json.Unmarshal([]byte(out), &iss); err != nil {
		return Issue{}, fmt.Errorf("decode issue %d: %w", number, err)
	}
	if iss.Number != number {
		return Issue{}, fmt.Errorf("issue %d: GitHub returned #%d", number, iss.Number)
	}
	return iss, nil
}
