package github

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
)

const (
	MergeableClean       = "MERGEABLE"
	MergeableConflicting = "CONFLICTING"
	MergeableUnknown     = "UNKNOWN"
)

type PRSnapshot struct {
	URL              string
	URLVerified      bool
	Number           int
	State            string
	Merged           bool
	MergedAt         time.Time
	ClosedAt         time.Time
	IsDraft          bool
	DraftKnown       bool
	SameRepo         bool
	BaseRefName      string
	BaseSHA          string
	HeadRefName      string
	HeadSHA          string
	Mergeable        string
	MergeStateStatus string
	Labels           []string
	LabelsComplete   bool
	MilestoneNumber  int
}

func (s PRSnapshot) IsMerged() bool {
	return s.Merged || strings.EqualFold(s.State, "MERGED")
}

func (s PRSnapshot) IsClosed() bool {
	return !s.IsMerged() && strings.EqualFold(s.State, "CLOSED")
}

func (s PRSnapshot) Conflicting() bool {
	return strings.EqualFold(s.Mergeable, MergeableConflicting)
}

func (s PRSnapshot) MergeableKnown() bool {
	return strings.EqualFold(s.Mergeable, MergeableClean) || s.Conflicting()
}

func (s PRSnapshot) HasLabel(label string) bool {
	for _, l := range s.Labels {
		if strings.EqualFold(l, label) {
			return true
		}
	}
	return false
}

const prSnapshotFields = "number,url,state,mergedAt,closedAt,isDraft,isCrossRepository,baseRefName,baseRefOid,headRefName,headRefOid," +
	"headRepository,headRepositoryOwner,mergeable,mergeStateStatus,labels,milestone"

const prSnapshotLabelLimit = 100

func (c *Client) FetchPRSnapshot(ctx context.Context, repo, prURL string) (PRSnapshot, error) {
	prRepo, number, err := ParsePRURL(prURL)
	if err != nil {
		return PRSnapshot{}, err
	}
	if !strings.EqualFold(prRepo, repo) {
		return PRSnapshot{}, fmt.Errorf("PR %s belongs to %s, not configured repository %s", prURL, prRepo, repo)
	}
	out, err := c.run(ctx, "pr", "view", strconv.Itoa(number), "--repo", repo, "--json", prSnapshotFields)
	if err != nil {
		return PRSnapshot{}, fmt.Errorf("gh pr view %s: %w", prURL, classifyAPIError(err))
	}
	return parsePRSnapshot(out, repo, prURL, number)
}

func parsePRSnapshot(raw, repo, prURL string, number int) (PRSnapshot, error) {
	var v struct {
		Number            int    `json:"number"`
		URL               string `json:"url"`
		State             string `json:"state"`
		MergedAt          string `json:"mergedAt"`
		ClosedAt          string `json:"closedAt"`
		IsDraft           *bool  `json:"isDraft"`
		IsCrossRepository *bool  `json:"isCrossRepository"`
		BaseRefName       string `json:"baseRefName"`
		HeadRefName       string `json:"headRefName"`
		BaseRefOid        string `json:"baseRefOid"`
		HeadRefOid        string `json:"headRefOid"`
		HeadRepository    *struct {
			Name string `json:"name"`
		} `json:"headRepository"`
		HeadRepositoryOwner *struct {
			Login string `json:"login"`
		} `json:"headRepositoryOwner"`
		Mergeable        string `json:"mergeable"`
		MergeStateStatus string `json:"mergeStateStatus"`
		Labels           []struct {
			Name string `json:"name"`
		} `json:"labels"`
		Milestone *struct {
			Number int `json:"number"`
		} `json:"milestone"`
	}
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		return PRSnapshot{}, fmt.Errorf("decode gh pr view %s: %w", prURL, err)
	}
	if v.Number != number {
		return PRSnapshot{}, fmt.Errorf("PR %s: GitHub returned PR #%d", prURL, v.Number)
	}
	if strings.TrimSpace(v.State) == "" {
		return PRSnapshot{}, fmt.Errorf("PR %s: state missing", prURL)
	}
	returnedRepo, returnedNumber, urlErr := ParsePRURL(v.URL)
	s := PRSnapshot{
		URL:              prURL,
		URLVerified:      urlErr == nil && returnedNumber == number && strings.EqualFold(returnedRepo, repo),
		Number:           v.Number,
		State:            strings.ToUpper(strings.TrimSpace(v.State)),
		Merged:           strings.TrimSpace(v.MergedAt) != "",
		IsDraft:          v.IsDraft != nil && *v.IsDraft,
		DraftKnown:       v.IsDraft != nil,
		BaseRefName:      v.BaseRefName,
		BaseSHA:          strings.ToLower(v.BaseRefOid),
		HeadRefName:      v.HeadRefName,
		HeadSHA:          strings.ToLower(strings.TrimSpace(v.HeadRefOid)),
		Mergeable:        strings.ToUpper(strings.TrimSpace(v.Mergeable)),
		MergeStateStatus: strings.ToUpper(strings.TrimSpace(v.MergeStateStatus)),
		LabelsComplete:   v.Labels != nil && len(v.Labels) < prSnapshotLabelLimit,
	}
	s.SameRepo = v.IsCrossRepository != nil && !*v.IsCrossRepository &&
		v.HeadRepository != nil && v.HeadRepositoryOwner != nil &&
		strings.EqualFold(v.HeadRepositoryOwner.Login+"/"+v.HeadRepository.Name, repo)
	for _, l := range v.Labels {
		s.Labels = append(s.Labels, l.Name)
	}
	if v.Milestone != nil {
		s.MilestoneNumber = v.Milestone.Number
	}
	if at, err := time.Parse(time.RFC3339, strings.TrimSpace(v.MergedAt)); err == nil {
		s.MergedAt = at.UTC()
	}
	if at, err := time.Parse(time.RFC3339, strings.TrimSpace(v.ClosedAt)); err == nil {
		s.ClosedAt = at.UTC()
	}
	return s, nil
}

func (c *Client) DraftPR(ctx context.Context, repo, prURL string) error {
	if _, err := c.run(ctx, "pr", "ready", prURL, "--repo", repo, "--undo"); err != nil {
		return fmt.Errorf("gh pr ready --undo %s: %w", prURL, err)
	}
	return nil
}
