// Package github provides functions for fetching and filtering GitHub issues
// via the gh CLI (GraphQL and REST endpoints).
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

	"dumb-factory/internal/hostcmd"
	"dumb-factory/internal/scheduling"
)

// FeatureLabel marks parent tracking issues (epics/features) that should not
// be executed directly by the coder agent.
const FeatureLabel = scheduling.FeatureLabel

// Label represents a GitHub issue label returned by the gh CLI.
type Label struct {
	Name string `json:"name"`
}

// Milestone represents the GitHub Milestone an issue is assigned to.
type Milestone struct {
	Title string `json:"title"`
}

// Issue holds the fields we care about from gh issue list / view.
type Issue struct {
	ReopenCount int        `json:"-"`
	Number      int        `json:"number"`
	Title       string     `json:"title"`
	Body        string     `json:"body"`
	State       string     `json:"state"`
	Labels      []Label    `json:"labels"`
	Milestone   *Milestone `json:"milestone"`
}

// MilestoneTitle returns the issue's Milestone title, or "" when the issue
// has no Milestone assigned.
func (i Issue) MilestoneTitle() string {
	if i.Milestone == nil {
		return ""
	}
	return strings.TrimSpace(i.Milestone.Title)
}

// HasLabel reports whether the issue has a label matching name (case-insensitive).
func (i Issue) HasLabel(name string) bool {
	for _, l := range i.Labels {
		if strings.EqualFold(l.Name, name) {
			return true
		}
	}
	return false
}

// LabelNames returns the slice of label names attached to the issue.
func (i Issue) LabelNames() []string {
	names := make([]string, 0, len(i.Labels))
	for _, l := range i.Labels {
		names = append(names, l.Name)
	}
	return names
}

// FilterOptions controls which open issues are eligible for work.
type FilterOptions struct {
	// RequiredLabel, when non-empty, requires issues to carry this label.
	RequiredLabel string
	// Logger receives selection and skip logs. Uses slog.Default() when nil.
	Logger *slog.Logger
	// Exclude lists issue numbers that must not be selected (for example,
	// issues already claimed by a running slot or linked to an open PR).
	Exclude map[int]bool
	// A non-nil Merged enables fresh dispatch checks. Each entry records the
	// reopen count when the worker that observed a merge was dispatched.
	Merged map[int]int
}

// blockedByPattern matches lines like "Blocked by #42" or "blocked by #42".
var blockedByPattern = regexp.MustCompile(`(?i)blocked\s+by\s+#(\d+)`)

// closingKeywordPattern matches GitHub closing keywords in PR bodies, such as
// "Closes #10", "fixed #10" or "Resolves: #10".
var closingKeywordPattern = regexp.MustCompile(`(?i)\b(?:close[sd]?|fix(?:e[sd])?|resolve[sd]?)(?::\s*|\s+)#(\d+)\b`)

// issueBranchPattern matches "issue-<N>" in a branch name, bounded by a
// non-alphanumeric on the left and a non-digit on the right.
var issueBranchPattern = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])issue-(\d+)(?:[^0-9]|$)`)

// ghRunner executes bounded, cancellable gh commands; tests replace it with
// a fake.
var ghRunner = hostcmd.GH

// NextWorkableIssue returns the lowest-numbered open issue that is eligible
// under opts and not blocked by any other open issue, or nil if none exist.
func NextWorkableIssue(ctx context.Context, owner, repo string, opts FilterOptions) (*Issue, error) {
	issues, err := NextWorkableIssues(ctx, owner, repo, opts, 1)
	if err != nil {
		return nil, err
	}
	if len(issues) == 0 {
		return nil, nil
	}
	return &issues[0], nil
}

// NextWorkableIssues returns up to limit lowest-numbered open issues that are
// eligible under opts, not listed in opts.Exclude, and not blocked by any
// other open issue. It returns nil when none exist or limit < 1.
// Blocker checks stop as soon as ctx is canceled and the cancellation is
// returned instead of a partial selection.
func NextWorkableIssues(ctx context.Context, owner, repo string, opts FilterOptions, limit int) ([]Issue, error) {
	if limit < 1 {
		return nil, nil
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}

	// List every page of open issues: a partial listing could hide a lower
	// eligible issue or an open textual blocker.
	issues, err := listRepoIssues(ctx, owner, repo, "state=open")
	if err != nil {
		return nil, err
	}

	logger.Debug("fetched open issues", "repo", owner+"/"+repo, "open_count", len(issues))

	// Build set of open issue numbers for O(1) lookup in blocked checks.
	openNums := make(map[int]bool, len(issues))
	for _, iss := range issues {
		openNums[iss.Number] = true
	}

	var selected []Issue
	requiredLabel := strings.TrimSpace(opts.RequiredLabel)
	for _, iss := range issues {
		if len(selected) >= limit {
			break
		}
		decision := scheduling.BeforeBlockers(
			opts.Exclude[iss.Number],
			iss.HasLabel(FeatureLabel),
			requiredLabel == "" || iss.HasLabel(requiredLabel),
		)
		switch decision {
		case scheduling.Excluded:
			logger.Debug("skipping excluded issue",
				"issue", iss.Number,
				"title", iss.Title,
			)
			continue
		case scheduling.ParentFeature, scheduling.MissingRequiredLabel:
			reason := "parent feature (" + FeatureLabel + ")"
			if decision == scheduling.MissingRequiredLabel {
				reason = "missing required label " + requiredLabel
			}
			logger.Debug("skipping issue",
				"issue", iss.Number,
				"title", iss.Title,
				"labels", iss.LabelNames(),
				"reason", reason,
			)
			continue
		}

		blockers, source, err := BlockingIssues(ctx, owner, repo, iss, openNums, logger)
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, fmt.Errorf("check blockers of issue #%d: %w", iss.Number, ctxErr)
		}
		switch scheduling.AfterBlockers(err == nil, len(blockers) > 0) {
		case scheduling.IncompleteBlockers:
			logger.Warn("blocker data incomplete; deferring issue",
				"issue", iss.Number,
				"err", err,
			)
			continue
		case scheduling.Blocked:
			logger.Info("skipping blocked issue",
				"issue", iss.Number,
				"title", iss.Title,
				"blocked_by", blockers,
				"source", source,
			)
			continue
		}

		if opts.Merged != nil {
			count, open, err := dispatchState(ctx, owner, repo, iss.Number)
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			previous, merged := opts.Merged[iss.Number]
			switch scheduling.AfterVerification(err == nil, open, count, previous, merged) {
			case scheduling.Unverified:
				logger.Warn("cannot verify issue before dispatch", "issue", iss.Number)
				continue
			case scheduling.ClosedOrMerged:
				logger.Debug("skipping closed or already merged issue", "issue", iss.Number)
				continue
			}
			iss.ReopenCount = count
		}
		logger.Debug("selected workable issue",
			"issue", iss.Number,
			"title", iss.Title,
			"labels", iss.LabelNames(),
		)
		selected = append(selected, iss)
	}
	return selected, nil
}

// openPRsQuery lists open pull requests with their closing issue references,
// following both cursors to exhaustion.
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

// prClosingRefsQuery fetches further pages of one PR's closing references.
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

// openPR is one open pull request considered for claims.
type openPR struct {
	Number                  int                      `json:"number"`
	URL                     string                   `json:"url"`
	Body                    *string                  `json:"body"`
	HeadRefName             *string                  `json:"headRefName"`
	ClosingIssuesReferences *connection[relatedNode] `json:"closingIssuesReferences"`
}

// OpenPRClaimedIssues returns a map of issue number to PR URL for every issue
// of owner/repo already linked to an open pull request. It follows every page
// of open PRs and of their closing references and fails instead of returning
// a partial claim set, so callers never dispatch work an open PR already
// covers.
func OpenPRClaimedIssues(ctx context.Context, owner, repo string) (map[int]string, error) {
	vars := map[string]string{"owner": owner, "repo": repo}
	var prs []openPR
	cursor := ""
	for page := 1; ; page++ {
		var data struct {
			Repository *struct {
				PullRequests *connection[openPR] `json:"pullRequests"`
			} `json:"repository"`
		}
		if err := graphQLPage(ctx, openPRsQuery, vars, cursor, "pullRequests", &data); err != nil {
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
			if err := completeClosingRefs(ctx, owner, repo, &pr); err != nil {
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

// completeClosingRefs validates the first closing reference page of pr and
// fetches and validates the remaining pages.
func completeClosingRefs(ctx context.Context, owner, repo string, pr *openPR) error {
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
		if err := graphQLPage(ctx, prClosingRefsQuery, vars, cursor, "closingIssuesReferences", &data); err != nil {
			return fmt.Errorf("closing references of PR #%d: %w", pr.Number, err)
		}
		if data.Repository == nil || data.Repository.PullRequest == nil {
			return fmt.Errorf("closing references of PR #%d: pull request missing: %w", pr.Number, ErrIncomplete)
		}
		refs = data.Repository.PullRequest.ClosingIssuesReferences
	}
}

// claimsFromPRs maps claimed issue numbers of owner/repo to the URL of the
// lowest-numbered open PR claiming them. Closing references to other
// repositories are ignored. An empty owner and repo accept every reference.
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
		for _, ref := range pr.ClosingIssuesReferences.Nodes {
			r := ref.related()
			if owner != "" && !r.InRepo(owner, repo) {
				continue
			}
			claim(r.Number, pr.URL)
		}
		for _, m := range closingKeywordPattern.FindAllStringSubmatch(*pr.Body, -1) {
			if n, err := strconv.Atoi(m[1]); err == nil {
				claim(n, pr.URL)
			}
		}
		for _, m := range issueBranchPattern.FindAllStringSubmatch(*pr.HeadRefName, -1) {
			if n, err := strconv.Atoi(m[1]); err == nil {
				claim(n, pr.URL)
			}
		}
	}
	return claims
}

// ParseOpenPRClaims parses the JSON output of
// `gh pr list --json number,url,body,headRefName,closingIssuesReferences`
// and returns a map of claimed issue number to PR URL.
//
// An issue is claimed by a PR when it appears in closingIssuesReferences, is
// referenced by a closing keyword ("Closes/Fixes/Resolves #N",
// case-insensitive) in the PR body, or appears as "issue-<N>" (bounded by
// non-digits) in the head branch name. When several PRs claim the same
// issue, the lowest-numbered PR wins.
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

// BlockingIssues returns the sorted references of open issues blocking iss
// ("#N" for owner/repo, "other/repo#N" for other repositories), along with
// the detection source ("body", "graphql", or "body+graphql").
//
// Body-text ("Blocked by #NNN") blockers are checked against openNums, which
// must hold every open issue of owner/repo. Every page of GitHub's native
// `blockedBy` relationship is evaluated with its authoritative state and
// repository. Both sources are combined so neither is silently bypassed.
//
// Only when GitHub reports the native relationship as unsupported are body
// blockers used alone. Any other failure is returned so the caller defers the
// issue instead of selecting it on incomplete data.
func BlockingIssues(ctx context.Context, owner, repo string, iss Issue, openNums map[int]bool, logger *slog.Logger) ([]string, string, error) {
	if logger == nil {
		logger = slog.Default()
	}

	var body []RelatedIssue
	for _, n := range BlockedByInBody(iss.Body, openNums) {
		body = append(body, RelatedIssue{Number: n, State: "OPEN"})
	}

	native, err := issueConnection(ctx, owner, repo, iss.Number, "blockedBy")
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

// mergeRefs returns the unique references of the given issues, issues of
// owner/repo first by number, then other repositories by name and number.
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

// BlockedByInBody scans body for "Blocked by #NNN" references and returns
// sorted unique issue numbers that are present in openNums.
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

// restIssue is an item of the REST issues endpoint, which also lists pull
// requests (marked by a non-null pull_request field).
type restIssue struct {
	Issue
	PullRequest json.RawMessage `json:"pull_request"`
}

// listRepoIssues returns every page of issues of owner/repo matching the
// REST query filter (for example "state=open" or "state=all&milestone=3"),
// excluding pull requests, with upper-case states, sorted by Number
// ascending. A failure on any page fails the whole listing.
func listRepoIssues(ctx context.Context, owner, repo, filter string) ([]Issue, error) {
	path := fmt.Sprintf("repos/%s/%s/issues?%s&sort=created&direction=asc", owner, repo, filter)
	items, err := restList[restIssue](ctx, path)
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
	scheduling.Rank(issues, func(issue Issue) int { return issue.Number })
	return issues, nil
}

// A fresh state alone can still be OPEN between merge and issue closure.
// Count reopen events so a close and reopen between polls also works.
func dispatchState(ctx context.Context, owner, repo string, number int) (int, bool, error) {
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
	if err := graphQLPage(ctx, query, vars, "", "timelineItems", &data); err != nil {
		return 0, false, err
	}
	issue := data.Repository.Issue
	count := issue.TimelineItems.TotalCount
	if issue.Number != number || (issue.State != "OPEN" && issue.State != "CLOSED") || count == nil || *count < 0 {
		return 0, false, ErrIncomplete
	}
	return *count, issue.State == "OPEN", nil
}
