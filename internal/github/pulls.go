package github

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

type PullRequest struct {
	Number          int
	URL             string
	Draft           bool
	DraftKnown      bool
	HeadRef         string
	HeadSHA         string
	HeadRepo        string
	HeadRepoKnown   bool
	BaseRef         string
	Labels          []string
	LabelsKnown     bool
	MilestoneNumber int
}

func (p PullRequest) HasLabel(label string) bool {
	for _, l := range p.Labels {
		if strings.EqualFold(l, label) {
			return true
		}
	}
	return false
}

func (p PullRequest) HasLabelPrefix(prefix string) bool {
	for _, l := range p.Labels {
		if strings.HasPrefix(strings.ToLower(l), strings.ToLower(prefix)) {
			return true
		}
	}
	return false
}

func (c *Client) ListOpenPRs(ctx context.Context, owner, repo string) ([]PullRequest, error) {
	type restPR struct {
		Number  int    `json:"number"`
		HTMLURL string `json:"html_url"`
		Draft   *bool  `json:"draft"`
		Head    struct {
			Ref  string          `json:"ref"`
			SHA  string          `json:"sha"`
			Repo json.RawMessage `json:"repo"`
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
			Number:      r.Number,
			URL:         r.HTMLURL,
			Draft:       r.Draft != nil && *r.Draft,
			DraftKnown:  r.Draft != nil,
			HeadRef:     r.Head.Ref,
			HeadSHA:     strings.ToLower(r.Head.SHA),
			BaseRef:     r.Base.Ref,
			LabelsKnown: r.Labels != nil,
		}
		if string(r.Head.Repo) == "null" {
			pr.HeadRepoKnown = true
		} else {
			pr.HeadRepo, pr.HeadRepoKnown = archiveRepoName(r.Head.Repo)
		}
		if r.Milestone != nil {
			pr.MilestoneNumber = r.Milestone.Number
		}
		for _, l := range r.Labels {
			pr.Labels = append(pr.Labels, l.Name)
			pr.LabelsKnown = pr.LabelsKnown && l.Name != ""
		}
		out = append(out, pr)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Number < out[j].Number })
	return out, nil
}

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
