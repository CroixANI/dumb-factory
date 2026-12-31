package github

import (
	"slices"
	"strings"
)

type OpenPR struct {
	Number          int
	URL             string
	Title           string
	HeadRef         string
	HeadSHA         string
	BaseRef         string
	Draft           bool
	CrossRepository bool
	ViewerAuthored  bool
	Labels          []string
	Issues          []int
	UpdatedAt       string
	BaseSHA         string
	Mergeable       string
	ReviewRequests  int
	ReviewStates    []string
}

func (pr OpenPR) HasLabel(name string) bool {
	return slices.ContainsFunc(pr.Labels, func(label string) bool { return strings.EqualFold(label, name) })
}

type OpenPRList struct {
	Claims []OpenPRClaim
	PRs    []OpenPR
}

func (l OpenPRList) Detailed() bool { return l.PRs != nil }

func openPRDetails(prs []openPR, owner, repo string) []OpenPR {
	details := make([]OpenPR, 0, len(prs))
	seen := map[int]bool{}
	for _, pr := range prs {
		if pr.IsDraft == nil || pr.IsCrossRepository == nil || pr.ViewerDidAuthor == nil || pr.Labels == nil {
			return nil
		}
		if seen[pr.Number] {
			continue
		}
		seen[pr.Number] = true
		names := make([]string, 0, len(pr.Labels.Nodes))
		for _, label := range pr.Labels.Nodes {
			names = append(names, label.Name)
		}
		var states []string
		for _, review := range pr.Reviews.Nodes {
			states = append(states, review.State)
		}
		h := pr.hints(owner, repo)
		details = append(details, OpenPR{
			Number: pr.Number, URL: pr.URL, Title: pr.Title,
			HeadRef: *pr.HeadRefName, HeadSHA: strings.ToLower(pr.HeadRefOid), BaseRef: pr.BaseRefName,
			Draft: *pr.IsDraft, CrossRepository: *pr.IsCrossRepository, ViewerAuthored: *pr.ViewerDidAuthor,
			Labels: names, Issues: mergeUniqueInts(h.closing, h.body, h.branch),
			UpdatedAt: pr.UpdatedAt, BaseSHA: strings.ToLower(pr.BaseRefOid), Mergeable: pr.Mergeable,
			ReviewRequests: pr.ReviewRequests.TotalCount, ReviewStates: states,
		})
	}
	return details
}
