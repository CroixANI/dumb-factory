package github

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"dumb-factory/internal/git"
)

// ErrUnverifiedClaim reports that a pull request does not hold exactly one
// exclusive claim on one open local issue: it links none, several, an issue
// of another repository or hints that disagree, the issue is not open, or
// another open pull request claims the same issue.
var ErrUnverifiedClaim = errors.New("unverified pull request issue claim")

// ClaimContendedError reports that other open pull requests also claim the
// issue. Numbers holds every one of them, never only the lowest-numbered.
type ClaimContendedError struct {
	Issue   int
	Numbers []int
}

func (e *ClaimContendedError) Error() string {
	return fmt.Sprintf("%v: issue #%d is also claimed by open PRs %v", ErrUnverifiedClaim, e.Issue, e.Numbers)
}

func (e *ClaimContendedError) Unwrap() error { return ErrUnverifiedClaim }

// PRIssueClaim is a verified exclusive claim of one open local issue by one
// open pull request at one head commit.
type PRIssueClaim struct {
	// Repo is the repository name as GitHub reports it.
	Repo string
	// PRNumber, PRURL, HeadRef and HeadSHA identify the pull request and the
	// head commit that was verified.
	PRNumber int
	PRURL    string
	HeadRef  string
	HeadSHA  string
	// IssueNumber is the open issue of Repo that only this PR claims.
	IssueNumber int
}

// claimMaxReads bounds the gh calls of one claim verification: the open PR
// pages, further closing reference pages and the issue read. A repository
// beyond it is refused instead of read without limit.
const claimMaxReads = 50

// claimPRsQuery is openPRsQuery plus the repository name, each head and the
// totalCount of both connections, which discovery does not need.
const claimPRsQuery = `query($owner: String!, $repo: String!, $endCursor: String) {
  repository(owner: $owner, name: $repo) {
    nameWithOwner
    pullRequests(states: OPEN, first: 50, after: $endCursor) {
      totalCount
      pageInfo { hasNextPage endCursor }
      nodes {
        number url body headRefName headRefOid
        closingIssuesReferences(first: 50) {
          totalCount
          pageInfo { hasNextPage endCursor }
          nodes { number repository { nameWithOwner } }
        }
      }
    }
  }
}`

// claimRefsQuery reads further closing references of one PR together with
// the identity that must match the PR they were first read for.
const claimRefsQuery = `query($owner: String!, $repo: String!, $number: Int!, $endCursor: String) {
  repository(owner: $owner, name: $repo) {
    nameWithOwner
    pullRequest(number: $number) {
      number url headRefOid
      closingIssuesReferences(first: 100, after: $endCursor) {
        totalCount
        pageInfo { hasNextPage endCursor }
        nodes { number repository { nameWithOwner } }
      }
    }
  }
}`

const claimIssueQuery = `query($owner: String!, $repo: String!, $number: Int!) {
  repository(owner: $owner, name: $repo) {
    issue(number: $number) { number state repository { nameWithOwner } }
  }
}`

// claimConn is a GraphQL connection that also reports its totalCount.
type claimConn[T any] struct {
	connection[T]
	TotalCount *int `json:"totalCount"`
}

// claimNode is one open pull request of claimPRsQuery.
type claimNode struct {
	Number                  int                     `json:"number"`
	URL                     string                  `json:"url"`
	Body                    *string                 `json:"body"`
	HeadRefName             *string                 `json:"headRefName"`
	HeadRefOid              *string                 `json:"headRefOid"`
	ClosingIssuesReferences *claimConn[relatedNode] `json:"closingIssuesReferences"`
}

// claimPR is a validated open pull request: its head is a commit and its
// closing references are complete.
type claimPR struct {
	openPR
	head string
}

// total returns the validated totalCount of a connection page.
func (c *claimConn[T]) total(what string) (int, error) {
	if c == nil || c.TotalCount == nil || *c.TotalCount < 0 {
		return 0, fmt.Errorf("%s: totalCount missing: %w", what, ErrIncomplete)
	}
	return *c.TotalCount, nil
}

// claimPRPages reads every open pull request of owner/name. The listing must
// keep one repository and one totalCount on every page, make progress, and
// end with exactly totalCount distinct pull requests, so a page that silently
// dropped a competitor is an error, not a shorter list.
func (c *Client) claimPRPages(ctx context.Context, owner, name string) (string, []claimPR, error) {
	repo := owner + "/" + name
	vars := map[string]string{"owner": owner, "repo": name}
	var (
		prs      []claimPR
		fullName string
		total    int
		cursor   string
		seen     = map[int]bool{}
		cursors  = map[string]bool{}
	)
	for page := 1; ; page++ {
		var data struct {
			Repository *struct {
				NameWithOwner string                `json:"nameWithOwner"`
				PullRequests  *claimConn[claimNode] `json:"pullRequests"`
			} `json:"repository"`
		}
		if err := c.graphQLPage(ctx, claimPRsQuery, vars, cursor, "pullRequests", &data); err != nil {
			return "", nil, fmt.Errorf("list open PRs: %w", err)
		}
		if data.Repository == nil {
			return "", nil, fmt.Errorf("list open PRs: repository missing: %w", ErrIncomplete)
		}
		conn := data.Repository.PullRequests
		pageTotal, err := conn.total("list open PRs") // nil-safe, so it precedes nextCursor
		if err != nil {
			return "", nil, err
		}
		next, err := conn.nextCursor("pullRequests", page)
		if err != nil {
			return "", nil, fmt.Errorf("list open PRs: %w", err)
		}
		if page == 1 {
			fullName, total = data.Repository.NameWithOwner, pageTotal
			if fullName == "" {
				return "", nil, fmt.Errorf("list open PRs: repository name missing: %w", ErrIncomplete)
			}
			if !strings.EqualFold(fullName, repo) {
				return "", nil, fmt.Errorf("list open PRs: response is for repository %s: %w", fullName, ErrInconsistent)
			}
		} else if data.Repository.NameWithOwner != fullName || pageTotal != total {
			return "", nil, fmt.Errorf("list open PRs: repository or totalCount changed between pages: %w", ErrInconsistent)
		}
		for _, n := range conn.Nodes {
			pr, err := c.claimPRNode(ctx, owner, name, fullName, n)
			if err != nil {
				return "", nil, err
			}
			if seen[pr.Number] {
				return "", nil, fmt.Errorf("open PR #%d is listed twice: %w", pr.Number, ErrInconsistent)
			}
			seen[pr.Number] = true
			prs = append(prs, pr)
		}
		if len(prs) > total {
			return "", nil, fmt.Errorf("list open PRs: %d PRs exceed totalCount %d: %w", len(prs), total, ErrInconsistent)
		}
		if next == "" {
			if len(prs) != total {
				return "", nil, fmt.Errorf("list open PRs: read %d of %d PRs: %w", len(prs), total, ErrIncomplete)
			}
			return fullName, prs, nil
		}
		if len(conn.Nodes) == 0 || len(prs) >= total || cursors[next] {
			return "", nil, fmt.Errorf("list open PRs: pagination does not progress: %w", ErrInconsistent)
		}
		cursors[next] = true
		cursor = next
	}
}

// claimPRNode validates one listed pull request and completes its closing
// references.
func (c *Client) claimPRNode(ctx context.Context, owner, name, fullName string, n claimNode) (claimPR, error) {
	if n.Number <= 0 || strings.TrimSpace(n.URL) == "" || n.Body == nil || n.HeadRefName == nil ||
		strings.TrimSpace(*n.HeadRefName) == "" || n.HeadRefOid == nil || n.ClosingIssuesReferences == nil {
		return claimPR{}, fmt.Errorf("list open PRs: invalid pull request node: %w", ErrIncomplete)
	}
	urlRepo, urlNumber, err := ParsePRURL(n.URL)
	if err != nil || urlNumber != n.Number || !strings.EqualFold(urlRepo, fullName) {
		return claimPR{}, fmt.Errorf("open PR #%d has URL %q: %w", n.Number, n.URL, ErrInconsistent)
	}
	head := strings.ToLower(strings.TrimSpace(*n.HeadRefOid))
	if !git.IsCommitID(head) {
		return claimPR{}, fmt.Errorf("open PR #%d head %q is not a commit: %w", n.Number, *n.HeadRefOid, ErrInconsistent)
	}
	refs, err := c.claimClosingRefs(ctx, owner, name, fullName, n, head)
	if err != nil {
		return claimPR{}, err
	}
	return claimPR{head: head, openPR: openPR{
		Number: n.Number, URL: n.URL, Body: n.Body, HeadRefName: n.HeadRefName,
		ClosingIssuesReferences: &connection[relatedNode]{Nodes: refs},
	}}, nil
}

// claimClosingRefs returns every closing reference of n. Each later page must
// repeat the repository, number, URL and head of n and a stable totalCount,
// and the pages must add up to exactly that count.
func (c *Client) claimClosingRefs(ctx context.Context, owner, name, fullName string, n claimNode, head string) ([]relatedNode, error) {
	where := fmt.Sprintf("closing references of PR #%d", n.Number)
	vars := map[string]string{"owner": owner, "repo": name, "number": strconv.Itoa(n.Number)}
	conn := n.ClosingIssuesReferences
	var (
		nodes      []relatedNode
		total      int
		identities = map[string]bool{}
		cursors    = map[string]bool{}
	)
	for page := 1; ; page++ {
		pageTotal, err := conn.total(where) // nil-safe, so it precedes nextCursor
		if err != nil {
			return nil, err
		}
		next, err := conn.nextCursor("closingIssuesReferences", page)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", where, err)
		}
		if page == 1 {
			total = pageTotal
		} else if pageTotal != total {
			return nil, fmt.Errorf("%s: totalCount changed from %d to %d: %w", where, total, pageTotal, ErrInconsistent)
		}
		for _, ref := range conn.Nodes {
			r := ref.related()
			if !r.hasIdentity() {
				return nil, fmt.Errorf("%s: invalid issue node: %w", where, ErrIncomplete)
			}
			// A repeated reference could pad the count and hide another one.
			key := strings.ToLower(r.Repo) + "#" + strconv.Itoa(r.Number)
			if identities[key] {
				return nil, fmt.Errorf("%s: %s appears twice: %w", where, key, ErrInconsistent)
			}
			identities[key] = true
		}
		nodes = append(nodes, conn.Nodes...)
		if len(nodes) > total {
			return nil, fmt.Errorf("%s: %d references exceed totalCount %d: %w", where, len(nodes), total, ErrInconsistent)
		}
		if next == "" {
			if len(nodes) != total {
				return nil, fmt.Errorf("%s: read %d of %d: %w", where, len(nodes), total, ErrIncomplete)
			}
			return nodes, nil
		}
		if len(conn.Nodes) == 0 || len(nodes) >= total || cursors[next] {
			return nil, fmt.Errorf("%s: pagination does not progress: %w", where, ErrInconsistent)
		}
		cursors[next] = true
		var data struct {
			Repository *struct {
				NameWithOwner string `json:"nameWithOwner"`
				PullRequest   *struct {
					Number                  int                     `json:"number"`
					URL                     string                  `json:"url"`
					HeadRefOid              string                  `json:"headRefOid"`
					ClosingIssuesReferences *claimConn[relatedNode] `json:"closingIssuesReferences"`
				} `json:"pullRequest"`
			} `json:"repository"`
		}
		if err := c.graphQLPage(ctx, claimRefsQuery, vars, next, "closingIssuesReferences", &data); err != nil {
			return nil, fmt.Errorf("%s: %w", where, err)
		}
		if data.Repository == nil || data.Repository.PullRequest == nil {
			return nil, fmt.Errorf("%s: pull request missing: %w", where, ErrIncomplete)
		}
		pr := data.Repository.PullRequest
		if !strings.EqualFold(data.Repository.NameWithOwner, fullName) || pr.Number != n.Number || pr.URL != n.URL ||
			strings.ToLower(strings.TrimSpace(pr.HeadRefOid)) != head {
			return nil, fmt.Errorf("%s: later page is for another repository, pull request or head: %w", where, ErrInconsistent)
		}
		conn = pr.ClosingIssuesReferences
	}
}

// limitedReads returns a Client that runs at most limit gh calls, stops at once
// on cancellation and shares nothing with c.
func (c *Client) limitedReads(limit int) *Client {
	reads := 0
	return &Client{run: func(ctx context.Context, args ...string) (string, error) {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if reads++; reads > limit {
			return "", fmt.Errorf("more than %d gh reads: %w", limit, ErrIncomplete)
		}
		return c.run(ctx, args...)
	}}
}

// issueBranchRe finds every "issue-<N>" without consuming its boundaries.
var issueBranchRe = regexp.MustCompile(`(?i)issue-(\d+)`)

// claimHints are the hints of pr with an overlap-safe branch scan. Discovery
// consumes the separator after a number, so "issue-7-issue-8" names only #7
// there; recovery must see both, or a competitor for #8 would be hidden.
func claimHints(pr openPR, owner, repo string) prHints {
	h := pr.hints(owner, repo)
	branch := *pr.HeadRefName
	h.branch = nil
	for _, m := range issueBranchRe.FindAllStringSubmatchIndex(branch, -1) {
		if m[0] > 0 && isASCIIAlnum(branch[m[0]-1]) {
			continue
		}
		if n, err := strconv.Atoi(branch[m[2]:m[3]]); err == nil && n > 0 {
			h.branch = append(h.branch, n)
		}
	}
	return h
}

func isASCIIAlnum(b byte) bool {
	return b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
}

// single returns the one issue h links, or an error wrapping
// ErrUnverifiedClaim when it links none, several, a foreign issue or hints
// that name different issues.
func (h prHints) single() (int, error) {
	if len(h.external) > 0 {
		return 0, fmt.Errorf("%w: closes issues of other repositories %v", ErrUnverifiedClaim, h.external)
	}
	var all []int
	for _, src := range [][]int{h.closing, h.body, h.branch} {
		own := mergeUniqueInts(src, nil)
		if len(own) > 1 {
			return 0, fmt.Errorf("%w: ambiguous linkage to issues %v", ErrUnverifiedClaim, own)
		}
		all = mergeUniqueInts(all, own)
	}
	switch len(all) {
	case 0:
		return 0, fmt.Errorf("%w: no linked issue", ErrUnverifiedClaim)
	case 1:
		return all[0], nil
	}
	return 0, fmt.Errorf("%w: conflicting hints name issues %v", ErrUnverifiedClaim, all)
}

// claims reports whether h claims issue by any source.
func (h prHints) claims(issue int) bool {
	return slices.Contains(h.closing, issue) || slices.Contains(h.body, issue) || slices.Contains(h.branch, issue)
}

// VerifyPRIssueClaim verifies, by reads only, that open pull request number of
// repo ("owner/repo") at the full lowercase head commit wantHead links exactly
// one issue, that this issue belongs to repo and is open, and that no other
// open pull request claims it.
//
// It uses the claim rules of ordinary discovery: closing references, closing
// keywords in the body and "issue-<N>" in the branch name. Unlike discovery
// it keeps every claimant, so a lower-numbered contender never hides another,
// and it rejects what discovery ignores: a closing reference to another
// repository, hints naming different issues, or several issues from one hint.
//
// The result is all or nothing. A failure returns a zero PRIssueClaim: a
// failed, missing, truncated or inconsistent page or issue read, a node whose
// URL contradicts its number, a repeated pull request, another repository, a
// target that is not open (*PRNotOpenError) or has another head
// (*HeadMismatchError), a closed issue, contenders (*ClaimContendedError),
// more than claimMaxReads gh calls and cancellation. Failures wrap
// ErrUnverifiedClaim, ErrIncomplete, ErrInconsistent or the cause. It does
// not check authorship, Draft state, holds or mergeability, and the claims can
// still change after the read, so a caller must revalidate before it writes.
func (c *Client) VerifyPRIssueClaim(ctx context.Context, repo string, number int, wantHead string) (PRIssueClaim, error) {
	if err := validateRepo(repo); err != nil {
		return PRIssueClaim{}, fmt.Errorf("verify PR issue claim: %w", err)
	}
	if number <= 0 {
		return PRIssueClaim{}, fmt.Errorf("verify PR issue claim: invalid pull request number %d", number)
	}
	if !git.IsCommitID(wantHead) {
		return PRIssueClaim{}, fmt.Errorf("verify PR issue claim: invalid expected head %q", wantHead)
	}
	claim, err := c.limitedReads(claimMaxReads).verifyClaim(ctx, repo, number, wantHead)
	if err == nil {
		err = ctx.Err()
	}
	if err != nil {
		return PRIssueClaim{}, fmt.Errorf("verify claim of %s#%d: %w", repo, number, err)
	}
	return claim, nil
}

func (c *Client) verifyClaim(ctx context.Context, repo string, number int, wantHead string) (PRIssueClaim, error) {
	owner, name, _ := strings.Cut(repo, "/")
	fullName, prs, err := c.claimPRPages(ctx, owner, name)
	if err != nil {
		return PRIssueClaim{}, err
	}
	var target *claimPR
	for i := range prs {
		if prs[i].Number == number {
			target = &prs[i]
		}
	}
	if target == nil {
		return PRIssueClaim{}, &PRNotOpenError{URL: "https://github.com/" + repo + "/pull/" + strconv.Itoa(number), State: "missing from the open listing"}
	}
	if target.head != wantHead {
		return PRIssueClaim{}, &HeadMismatchError{URL: target.URL, Published: target.head, Local: wantHead}
	}

	issue, err := claimHints(target.openPR, owner, name).single()
	if err != nil {
		return PRIssueClaim{}, err
	}
	var contenders []int
	for _, pr := range prs {
		if pr.Number != number && claimHints(pr.openPR, owner, name).claims(issue) {
			contenders = append(contenders, pr.Number)
		}
	}
	if len(contenders) > 0 {
		sort.Ints(contenders)
		return PRIssueClaim{}, &ClaimContendedError{Issue: issue, Numbers: contenders}
	}
	if err := c.requireOpenIssue(ctx, owner, name, repo, issue); err != nil {
		return PRIssueClaim{}, err
	}
	return PRIssueClaim{
		Repo: fullName, PRNumber: number, PRURL: target.URL, HeadRef: *target.HeadRefName,
		HeadSHA: target.head, IssueNumber: issue,
	}, nil
}

// requireOpenIssue checks that issue is an open issue of repo.
func (c *Client) requireOpenIssue(ctx context.Context, owner, name, repo string, issue int) error {
	var data struct {
		Repository *struct {
			Issue *struct {
				Number     int    `json:"number"`
				State      string `json:"state"`
				Repository *struct {
					NameWithOwner string `json:"nameWithOwner"`
				} `json:"repository"`
			} `json:"issue"`
		} `json:"repository"`
	}
	vars := map[string]string{"owner": owner, "repo": name, "number": strconv.Itoa(issue)}
	if err := c.graphQLPage(ctx, claimIssueQuery, vars, "", "issue", &data); err != nil {
		return fmt.Errorf("read issue #%d: %w", issue, err)
	}
	if data.Repository == nil || data.Repository.Issue == nil || data.Repository.Issue.Repository == nil {
		return fmt.Errorf("issue #%d missing: %w", issue, ErrIncomplete)
	}
	got := data.Repository.Issue
	if got.Number != issue || !strings.EqualFold(got.Repository.NameWithOwner, repo) {
		return fmt.Errorf("issue #%d: response is for %s#%d: %w", issue, got.Repository.NameWithOwner, got.Number, ErrInconsistent)
	}
	switch strings.ToUpper(got.State) {
	case "OPEN":
		return nil
	case "CLOSED":
		return fmt.Errorf("%w: issue #%d is closed", ErrUnverifiedClaim, issue)
	}
	return fmt.Errorf("issue #%d has state %q: %w", issue, got.State, ErrIncomplete)
}
