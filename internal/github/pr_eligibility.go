package github

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"dumb-factory/internal/git"
	"dumb-factory/internal/repoid"
)

const eligibilityPageSize = 100

type PRReviewer struct {
	Type string
	Name string
}

type PRReview struct {
	State  string
	Author PRActor
}

type PREligibilityEvidence struct {
	Repo            string
	URL             string
	Number          int
	Viewer          PRActor
	Author          PRActor
	State           string
	Draft           bool
	BaseSHA         string
	BaseRef         string
	HeadRef         string
	HeadSHA         string
	CrossRepository bool
	HeadRepo        string
	Mergeable       string
	Labels          []string
	ReviewRequests  []PRReviewer
	Reviews         []PRReview
}

func (e PREligibilityEvidence) HasLabel(label string) bool {
	for _, l := range e.Labels {
		if strings.EqualFold(l, label) {
			return true
		}
	}
	return false
}

const eligibilityPRFields = `number url state isDraft baseRefName baseRefOid headRefName headRefOid isCrossRepository
      headRepository { nameWithOwner }
      author { __typename login }
      mergeable
      labels(first: 100) {
        totalCount
        pageInfo { hasNextPage }
        nodes { name }
      }
      reviewRequests(first: 100) {
        totalCount
        pageInfo { hasNextPage }
        nodes { requestedReviewer { __typename ... on User { login } ... on Bot { login } ... on Mannequin { login } ... on Team { slug } } }
      }
      latestOpinionatedReviews(first: 100) {
        totalCount
        pageInfo { hasNextPage }
        nodes { state author { __typename login } }
      }`

const eligibilityQuery = `query($owner: String!, $repo: String!, $number: Int!) {
  viewer { __typename login }
  repository(owner: $owner, name: $repo) {
    pullRequest(number: $number) {
      ` + eligibilityPRFields + `
    }
  }
}`

type eligibilityNode struct {
	Number            *int    `json:"number"`
	URL               *string `json:"url"`
	State             *string `json:"state"`
	IsDraft           *bool   `json:"isDraft"`
	BaseRefOid        string  `json:"baseRefOid"`
	BaseRefName       *string `json:"baseRefName"`
	HeadRefName       *string `json:"headRefName"`
	HeadRefOid        *string `json:"headRefOid"`
	IsCrossRepository *bool   `json:"isCrossRepository"`
	HeadRepository    *struct {
		NameWithOwner string `json:"nameWithOwner"`
	} `json:"headRepository"`
	Author    *historyActor `json:"author"`
	Mergeable *string       `json:"mergeable"`
	Labels    *claimConn[struct {
		Name string `json:"name"`
	}] `json:"labels"`
	ReviewRequests *claimConn[struct {
		RequestedReviewer *struct {
			Type  string `json:"__typename"`
			Login string `json:"login"`
			Slug  string `json:"slug"`
		} `json:"requestedReviewer"`
	}] `json:"reviewRequests"`
	Reviews *claimConn[struct {
		State  string        `json:"state"`
		Author *historyActor `json:"author"`
	}] `json:"latestOpinionatedReviews"`
}

func eligibilityNodes[T any](c *claimConn[T], what string) ([]T, error) {
	total, err := c.total(what)
	if err != nil {
		return nil, err
	}
	if c.PageInfo.HasNextPage == nil || c.Nodes == nil {
		return nil, fmt.Errorf("%s: page information missing: %w", what, ErrIncomplete)
	}
	if *c.PageInfo.HasNextPage || total > eligibilityPageSize {
		return nil, fmt.Errorf("%s: more than %d items: %w", what, eligibilityPageSize, ErrIncomplete)
	}
	switch {
	case len(c.Nodes) < total:
		return nil, fmt.Errorf("%s: read %d of %d: %w", what, len(c.Nodes), total, ErrIncomplete)
	case len(c.Nodes) > total:
		return nil, fmt.Errorf("%s: %d nodes exceed totalCount %d: %w", what, len(c.Nodes), total, ErrInconsistent)
	}
	return c.Nodes, nil
}

func (c *Client) FetchPREligibilityEvidence(ctx context.Context, repo string, number int) (PREligibilityEvidence, error) {
	owner, name, err := repoid.ParsePath(repo)
	if err != nil {
		return PREligibilityEvidence{}, fmt.Errorf("fetch PR eligibility evidence: %w", err)
	}
	if number <= 0 {
		return PREligibilityEvidence{}, fmt.Errorf("fetch PR eligibility evidence: invalid pull request number %d", number)
	}
	if err := ctx.Err(); err != nil {
		return PREligibilityEvidence{}, err
	}
	var data struct {
		Viewer     *historyActor `json:"viewer"`
		Repository *struct {
			PullRequest *eligibilityNode `json:"pullRequest"`
		} `json:"repository"`
	}
	vars := map[string]string{"owner": owner, "repo": name, "number": strconv.Itoa(number)}
	if err := c.graphQLPage(ctx, eligibilityQuery, vars, "", "pullRequest", &data); err != nil {
		return PREligibilityEvidence{}, fmt.Errorf("read eligibility of %s#%d: %w", repo, number, err)
	}
	if err := ctx.Err(); err != nil {
		return PREligibilityEvidence{}, err
	}
	ev, err := decodeEligibility(repo, number, data.Viewer, data.Repository)
	if err != nil {
		return PREligibilityEvidence{}, fmt.Errorf("eligibility of %s#%d: %w", repo, number, err)
	}
	return ev, nil
}

func decodeEligibility(repo string, number int, viewer *historyActor, repository *struct {
	PullRequest *eligibilityNode `json:"pullRequest"`
},
) (PREligibilityEvidence, error) {
	if repository == nil || repository.PullRequest == nil {
		return PREligibilityEvidence{}, fmt.Errorf("pull request missing: %w", ErrIncomplete)
	}
	pr := repository.PullRequest
	viewerActor, ok := viewer.actor()
	if !ok {
		return PREligibilityEvidence{}, fmt.Errorf("viewer missing: %w", ErrIncomplete)
	}
	if pr.Number == nil || pr.URL == nil || pr.State == nil || strings.TrimSpace(*pr.State) == "" || pr.IsDraft == nil ||
		pr.BaseRefName == nil || *pr.BaseRefName == "" || pr.HeadRefName == nil || *pr.HeadRefName == "" ||
		pr.HeadRefOid == nil || pr.IsCrossRepository == nil || pr.Mergeable == nil || strings.TrimSpace(*pr.Mergeable) == "" {
		return PREligibilityEvidence{}, fmt.Errorf("pull request fields missing: %w", ErrIncomplete)
	}
	author, ok := pr.Author.actor()
	if !ok {
		return PREligibilityEvidence{}, fmt.Errorf("author missing: %w", ErrIncomplete)
	}
	urlRepo, urlNumber, err := ParsePRURL(*pr.URL)
	if *pr.Number != number || err != nil || urlNumber != number || !strings.EqualFold(urlRepo, repo) {
		return PREligibilityEvidence{}, fmt.Errorf("response is for another pull request: %w", ErrInconsistent)
	}
	head := strings.ToLower(strings.TrimSpace(*pr.HeadRefOid))
	if !git.IsCommitID(head) {
		return PREligibilityEvidence{}, fmt.Errorf("head %q is not a commit: %w", *pr.HeadRefOid, ErrInconsistent)
	}
	ev := PREligibilityEvidence{
		Repo: repo, URL: *pr.URL, Number: number, Viewer: viewerActor, Author: author,
		State: strings.ToUpper(strings.TrimSpace(*pr.State)), Draft: *pr.IsDraft,
		BaseSHA: strings.ToLower(pr.BaseRefOid), BaseRef: *pr.BaseRefName, HeadRef: *pr.HeadRefName, HeadSHA: head,
		CrossRepository: *pr.IsCrossRepository, Mergeable: strings.ToUpper(strings.TrimSpace(*pr.Mergeable)),
	}
	if pr.HeadRepository != nil {
		ev.HeadRepo = pr.HeadRepository.NameWithOwner
	}

	labels, err := eligibilityNodes(pr.Labels, "labels")
	if err != nil {
		return PREligibilityEvidence{}, err
	}
	seen := map[string]bool{}
	for _, l := range labels {
		key := strings.ToLower(l.Name)
		if strings.TrimSpace(l.Name) == "" {
			return PREligibilityEvidence{}, fmt.Errorf("label without a name: %w", ErrIncomplete)
		}
		if seen[key] {
			return PREligibilityEvidence{}, fmt.Errorf("label %q appears twice: %w", l.Name, ErrInconsistent)
		}
		seen[key] = true
		ev.Labels = append(ev.Labels, l.Name)
	}

	requests, err := eligibilityNodes(pr.ReviewRequests, "review requests")
	if err != nil {
		return PREligibilityEvidence{}, err
	}
	for _, r := range requests {
		who := r.RequestedReviewer
		if who == nil || who.Type == "" {
			return PREligibilityEvidence{}, fmt.Errorf("review request without a reviewer: %w", ErrIncomplete)
		}
		name := who.Login
		if who.Type == "Team" {
			name = who.Slug
		}
		if strings.TrimSpace(name) == "" {
			return PREligibilityEvidence{}, fmt.Errorf("review request without a reviewer name: %w", ErrIncomplete)
		}
		ev.ReviewRequests = append(ev.ReviewRequests, PRReviewer{Type: who.Type, Name: name})
	}

	reviews, err := eligibilityNodes(pr.Reviews, "reviews")
	if err != nil {
		return PREligibilityEvidence{}, err
	}
	for _, r := range reviews {
		reviewer, ok := r.Author.actor()
		if !ok || strings.TrimSpace(r.State) == "" {
			return PREligibilityEvidence{}, fmt.Errorf("review without a state or author: %w", ErrIncomplete)
		}
		ev.Reviews = append(ev.Reviews, PRReview{State: strings.ToUpper(strings.TrimSpace(r.State)), Author: reviewer})
	}
	return ev, nil
}
