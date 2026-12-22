package github

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

type Label struct {
	Name string `json:"name"`
}

type Milestone struct {
	Title string `json:"title"`
}

type Issue struct {
	PublicApprovalRequired bool       `json:"-"`
	ReopenCount            int        `json:"-"`
	Number                 int        `json:"number"`
	Title                  string     `json:"title"`
	Body                   string     `json:"body"`
	State                  string     `json:"state"`
	Labels                 []Label    `json:"labels"`
	Milestone              *Milestone `json:"milestone"`
}

func (i Issue) MilestoneTitle() string {
	if i.Milestone == nil {
		return ""
	}
	return strings.TrimSpace(i.Milestone.Title)
}

func (i Issue) HasLabel(name string) bool {
	for _, l := range i.Labels {
		if strings.EqualFold(l.Name, name) {
			return true
		}
	}
	return false
}

func (i Issue) LabelNames() []string {
	names := make([]string, 0, len(i.Labels))
	for _, l := range i.Labels {
		names = append(names, l.Name)
	}
	return names
}

var blockedByPattern = regexp.MustCompile(`(?i)blocked\s+by\s+#(\d+)`)

var closingKeywordPattern = regexp.MustCompile(`(?i)\b(?:close[sd]?|fix(?:e[sd])?|resolve[sd]?)(?::\s*|\s+)#(\d+)\b`)

var issueBranchPattern = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])issue-(\d+)(?:[^0-9]|$)`)

func (c *Client) OpenIssues(ctx context.Context, owner, repo string) ([]Issue, error) {
	return c.listRepoIssues(ctx, owner, repo, "state=open")
}

const openPRsQuery = `query($owner: String!, $repo: String!, $endCursor: String) {
  repository(owner: $owner, name: $repo) {
    pullRequests(states: OPEN, first: 50, after: $endCursor) {
      pageInfo { hasNextPage endCursor }
      nodes {
        number url body headRefName
        closingIssuesReferences(first: 50) {
          pageInfo { hasNextPage endCursor }
          nodes { number repository { nameWithOwner } }
        }
      }
    }
  }
}`

const prClosingRefsQuery = `query($owner: String!, $repo: String!, $number: Int!, $endCursor: String) {
  repository(owner: $owner, name: $repo) {
    pullRequest(number: $number) {
      closingIssuesReferences(first: 100, after: $endCursor) {
        pageInfo { hasNextPage endCursor }
        nodes { number repository { nameWithOwner } }
      }
    }
  }
}`

type openPR struct {
	Number                  int                      `json:"number"`
	URL                     string                   `json:"url"`
	Body                    *string                  `json:"body"`
	HeadRefName             *string                  `json:"headRefName"`
	ClosingIssuesReferences *connection[relatedNode] `json:"closingIssuesReferences"`
}

func (c *Client) OpenPRClaimedIssues(ctx context.Context, owner, repo string) (map[int]string, error) {
	vars := map[string]string{"owner": owner, "repo": repo}
	var prs []openPR
	cursor := ""
	for page := 1; ; page++ {
		var data struct {
			Repository *struct {
				PullRequests *connection[openPR] `json:"pullRequests"`
			} `json:"repository"`
		}
		if err := c.graphQLPage(ctx, openPRsQuery, vars, cursor, "pullRequests", &data); err != nil {
			return nil, fmt.Errorf("list open PRs: %w", err)
		}
		if data.Repository == nil {
			return nil, fmt.Errorf("list open PRs: repository missing: %w", ErrIncomplete)
		}
		conn := data.Repository.PullRequests
		next, err := conn.nextCursor("pullRequests", page)
		if err != nil {
			return nil, fmt.Errorf("list open PRs: %w", err)
		}
		for _, pr := range conn.Nodes {
			if pr.Number <= 0 || strings.TrimSpace(pr.URL) == "" || pr.Body == nil || pr.HeadRefName == nil {
				return nil, fmt.Errorf("list open PRs: invalid pull request node: %w", ErrIncomplete)
			}
			if err := c.completeClosingRefs(ctx, owner, repo, &pr); err != nil {
				return nil, err
			}
			prs = append(prs, pr)
		}
		if next == "" {
			break
		}
		cursor = next
	}
	return claimsFromPRs(prs, owner, repo), nil
}

func (c *Client) completeClosingRefs(ctx context.Context, owner, repo string, pr *openPR) error {
	vars := map[string]string{"owner": owner, "repo": repo, "number": strconv.Itoa(pr.Number)}
	refs := pr.ClosingIssuesReferences
	var nodes []relatedNode
	for page := 1; ; page++ {
		cursor, err := refs.nextCursor("closingIssuesReferences", page)
		if err != nil {
			return fmt.Errorf("closing references of PR #%d: %w", pr.Number, err)
		}
		for _, ref := range refs.Nodes {
			if !ref.related().hasIdentity() {
				return fmt.Errorf("closing references of PR #%d: invalid issue node: %w", pr.Number, ErrIncomplete)
			}
		}
		nodes = append(nodes, refs.Nodes...)
		if cursor == "" {
			pr.ClosingIssuesReferences.Nodes = nodes
			return nil
		}
		var data struct {
			Repository *struct {
				PullRequest *struct {
					ClosingIssuesReferences *connection[relatedNode] `json:"closingIssuesReferences"`
				} `json:"pullRequest"`
			} `json:"repository"`
		}
		if err := c.graphQLPage(ctx, prClosingRefsQuery, vars, cursor, "closingIssuesReferences", &data); err != nil {
			return fmt.Errorf("closing references of PR #%d: %w", pr.Number, err)
		}
		if data.Repository == nil || data.Repository.PullRequest == nil {
			return fmt.Errorf("closing references of PR #%d: pull request missing: %w", pr.Number, ErrIncomplete)
		}
		refs = data.Repository.PullRequest.ClosingIssuesReferences
	}
}

func claimsFromPRs(prs []openPR, owner, repo string) map[int]string {
	claims := make(map[int]string)
	sort.SliceStable(prs, func(i, j int) bool { return prs[i].Number < prs[j].Number })

	claim := func(n int, url string) {
		if n <= 0 {
			return
		}
		if _, ok := claims[n]; !ok {
			claims[n] = url
		}
	}

	for _, pr := range prs {
		h := pr.hints(owner, repo)
		for _, list := range [][]int{h.closing, h.body, h.branch} {
			for _, n := range list {
				claim(n, pr.URL)
			}
		}
	}
	return claims
}

type prHints struct {
	closing, body, branch []int
	external              []string
}

func (pr openPR) hints(owner, repo string) prHints {
	var h prHints
	for _, ref := range pr.ClosingIssuesReferences.Nodes {
		r := ref.related()
		switch {
		case owner != "" && !r.InRepo(owner, repo):
			h.external = append(h.external, r.Ref(owner, repo))
		case r.Number > 0:
			h.closing = append(h.closing, r.Number)
		}
	}
	h.body = patternNumbers(closingKeywordPattern, *pr.Body)
	h.branch = patternNumbers(issueBranchPattern, *pr.HeadRefName)
	return h
}

func patternNumbers(re *regexp.Regexp, s string) []int {
	var nums []int
	for _, m := range re.FindAllStringSubmatch(s, -1) {
		if n, err := strconv.Atoi(m[1]); err == nil && n > 0 {
			nums = append(nums, n)
		}
	}
	return nums
}

func ParseOpenPRClaims(raw []byte) (map[int]string, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return make(map[int]string), nil
	}

	var listed []struct {
		Number                  int           `json:"number"`
		URL                     string        `json:"url"`
		Body                    string        `json:"body"`
		HeadRefName             string        `json:"headRefName"`
		ClosingIssuesReferences []relatedNode `json:"closingIssuesReferences"`
	}
	if err := json.Unmarshal(raw, &listed); err != nil {
		return nil, fmt.Errorf("parse pr list: %w", err)
	}
	prs := make([]openPR, len(listed))
	for i := range listed {
		pr := &listed[i]
		prs[i] = openPR{
			Number:                  pr.Number,
			URL:                     pr.URL,
			Body:                    &pr.Body,
			HeadRefName:             &pr.HeadRefName,
			ClosingIssuesReferences: &connection[relatedNode]{Nodes: pr.ClosingIssuesReferences},
		}
	}
	return claimsFromPRs(prs, "", ""), nil
}

func (c *Client) BlockingIssues(ctx context.Context, owner, repo string, iss Issue, openNums map[int]bool, logger *slog.Logger) ([]string, string, error) {
	if logger == nil {
		logger = slog.Default()
	}

	var body []RelatedIssue
	for _, n := range BlockedByInBody(iss.Body, openNums) {
		body = append(body, RelatedIssue{Number: n, State: "OPEN"})
	}

	native, err := c.issueConnection(ctx, owner, repo, iss.Number, "blockedBy")
	switch {
	case errors.Is(err, ErrUnsupported):
		logger.Debug("native blockedBy unsupported; relying on body text",
			"issue", iss.Number,
			"err", err,
		)
		native = nil
	case err != nil:
		return nil, "", fmt.Errorf("blockedBy of #%d: %w", iss.Number, err)
	}
	var gql []RelatedIssue
	for _, b := range native {
		if b.IsOpen() {
			gql = append(gql, b)
		}
	}

	merged := mergeRefs(owner, repo, body, gql)
	switch {
	case len(body) > 0 && len(gql) > 0:
		return merged, "body+graphql", nil
	case len(body) > 0:
		return merged, "body", nil
	case len(gql) > 0:
		return merged, "graphql", nil
	default:
		return nil, "", nil
	}
}

func mergeRefs(owner, repo string, lists ...[]RelatedIssue) []string {
	type key struct {
		repo string
		num  int
	}
	seen := make(map[key]bool)
	var all []RelatedIssue
	for _, list := range lists {
		for _, r := range list {
			k := key{num: r.Number}
			if !r.InRepo(owner, repo) {
				k.repo = strings.ToLower(r.Repo)
			}
			if seen[k] {
				continue
			}
			seen[k] = true
			all = append(all, RelatedIssue{Repo: k.repo, Number: r.Number})
		}
	}
	if len(all) == 0 {
		return nil
	}
	sort.Slice(all, func(i, j int) bool {
		if all[i].Repo != all[j].Repo {
			return all[i].Repo < all[j].Repo
		}
		return all[i].Number < all[j].Number
	})
	out := make([]string, len(all))
	for i, r := range all {
		out[i] = r.Ref(owner, repo)
	}
	return out
}

func BlockedByInBody(body string, openNums map[int]bool) []int {
	var blockers []int
	seen := make(map[int]bool)
	for _, m := range blockedByPattern.FindAllStringSubmatch(body, -1) {
		n, err := strconv.Atoi(m[1])
		if err != nil {
			continue
		}
		if openNums[n] && !seen[n] {
			seen[n] = true
			blockers = append(blockers, n)
		}
	}
	sort.Ints(blockers)
	return blockers
}

func mergeUniqueInts(a, b []int) []int {
	if len(a) == 0 && len(b) == 0 {
		return nil
	}
	seen := make(map[int]bool, len(a)+len(b))
	out := make([]int, 0, len(a)+len(b))
	for _, n := range a {
		if !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	for _, n := range b {
		if !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	sort.Ints(out)
	return out
}

type restIssue struct {
	Issue
	PullRequest json.RawMessage `json:"pull_request"`
}

func (c *Client) listRepoIssues(ctx context.Context, owner, repo, filter string) ([]Issue, error) {
	path := fmt.Sprintf("repos/%s/%s/issues?%s&sort=created&direction=asc", owner, repo, filter)
	items, err := restList[restIssue](ctx, c, path)
	if err != nil {
		return nil, fmt.Errorf("list issues: %w", err)
	}
	var issues []Issue
	for _, it := range items {
		if len(it.PullRequest) > 0 && string(it.PullRequest) != "null" {
			continue
		}
		iss := it.Issue
		iss.State = strings.ToUpper(iss.State)
		issues = append(issues, iss)
	}
	return issues, nil
}

func (c *Client) DispatchState(ctx context.Context, owner, repo string, number int) (int, bool, error) {
	const query = `query($owner: String!, $repo: String!, $number: Int!) {
  repository(owner: $owner, name: $repo) {
    issue(number: $number) {
      number state
      timelineItems(last: 1, itemTypes: [REOPENED_EVENT]) { totalCount }
    }
  }
}`
	var data struct {
		Repository struct {
			Issue struct {
				Number        int
				State         string
				TimelineItems struct{ TotalCount *int }
			}
		}
	}
	vars := map[string]string{"owner": owner, "repo": repo, "number": strconv.Itoa(number)}
	if err := c.graphQLPage(ctx, query, vars, "", "timelineItems", &data); err != nil {
		return 0, false, err
	}
	issue := data.Repository.Issue
	count := issue.TimelineItems.TotalCount
	if issue.Number != number || (issue.State != "OPEN" && issue.State != "CLOSED") || count == nil || *count < 0 {
		return 0, false, ErrIncomplete
	}
	return *count, issue.State == "OPEN", nil
}
