package github

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// Mergeability values reported by GitHub for a pull request.
const (
	MergeableClean       = "MERGEABLE"
	MergeableConflicting = "CONFLICTING"
	MergeableUnknown     = "UNKNOWN"
)

// PRSnapshot is one consistent read of a pull request's state, head, base and
// mergeability.
type PRSnapshot struct {
	// URL is the PR URL.
	URL string
	// URLVerified reports whether GitHub returned a URL for the requested PR.
	URLVerified bool
	// Number is the PR number.
	Number int
	// State is OPEN, CLOSED or MERGED.
	State string
	// Merged reports a non-empty mergedAt.
	Merged bool
	// IsDraft reports whether the PR is a Draft.
	IsDraft bool
	// DraftKnown reports whether GitHub supplied a Draft status.
	DraftKnown bool
	// SameRepo reports that the head branch lives in the configured repository.
	SameRepo bool
	// BaseRefName is the PR base branch.
	BaseRefName string
	BaseSHA     string
	// HeadRefName is the PR head branch.
	HeadRefName string
	// HeadSHA is the PR head commit.
	HeadSHA string
	// Mergeable is MERGEABLE, CONFLICTING or UNKNOWN.
	Mergeable string
	// MergeStateStatus is GitHub's merge state (for example BEHIND or DIRTY).
	MergeStateStatus string
	// Labels are the PR label names.
	Labels []string
	// LabelsComplete reports whether the response includes labels below the
	// gh export limit, so an omitted label can be treated as absent.
	LabelsComplete bool
	// MilestoneNumber is the attached milestone number, or zero when absent.
	MilestoneNumber int
}

// IsMerged reports whether the PR was merged.
func (s PRSnapshot) IsMerged() bool {
	return s.Merged || strings.EqualFold(s.State, "MERGED")
}

// IsClosed reports whether the PR was closed without merge.
func (s PRSnapshot) IsClosed() bool {
	return !s.IsMerged() && strings.EqualFold(s.State, "CLOSED")
}

// Conflicting reports that GitHub found merge conflicts with the base.
func (s PRSnapshot) Conflicting() bool {
	return strings.EqualFold(s.Mergeable, MergeableConflicting)
}

// MergeableKnown reports that GitHub computed a definite mergeability.
func (s PRSnapshot) MergeableKnown() bool {
	return strings.EqualFold(s.Mergeable, MergeableClean) || s.Conflicting()
}

// HasLabel reports whether the PR carries label (case-insensitive).
func (s PRSnapshot) HasLabel(label string) bool {
	for _, l := range s.Labels {
		if strings.EqualFold(l, label) {
			return true
		}
	}
	return false
}

// prSnapshotFields are the gh pr view JSON fields read by FetchPRSnapshot.
const prSnapshotFields = "number,url,state,mergedAt,isDraft,isCrossRepository,baseRefName,baseRefOid,headRefName,headRefOid," +
	"headRepository,headRepositoryOwner,mergeable,mergeStateStatus,labels,milestone"

// gh pr view exports at most 100 labels without an indication of truncation.
const prSnapshotLabelLimit = 100

// FetchPRSnapshot reads the state, head, base, mergeability and labels of the
// pull request prURL in repo with a single gh call. It only reads.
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
		return PRSnapshot{}, fmt.Errorf("gh pr view %s: %w", prURL, err)
	}
	return parsePRSnapshot(out, repo, prURL, number)
}

func parsePRSnapshot(raw, repo, prURL string, number int) (PRSnapshot, error) {
	var v struct {
		Number            int    `json:"number"`
		URL               string `json:"url"`
		State             string `json:"state"`
		MergedAt          string `json:"mergedAt"`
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
	return s, nil
}

// DraftPR returns the Ready pull request prURL to Draft.
func (c *Client) DraftPR(ctx context.Context, repo, prURL string) error {
	if _, err := c.run(ctx, "pr", "ready", prURL, "--repo", repo, "--undo"); err != nil {
		return fmt.Errorf("gh pr ready --undo %s: %w", prURL, err)
	}
	return nil
}
