// Package github provides functions for fetching and filtering GitHub issues
// via the gh CLI (GraphQL and REST endpoints).
package github

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"dumb-factory/internal/hostcmd"
)

// FeatureLabel marks parent tracking issues (epics/features) that should not
// be executed directly by the coder agent.
const FeatureLabel = "type:feature"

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
	Number    int        `json:"number"`
	Title     string     `json:"title"`
	Body      string     `json:"body"`
	State     string     `json:"state"`
	Labels    []Label    `json:"labels"`
	Milestone *Milestone `json:"milestone"`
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

	// List all open issues (up to 100; enough for most repos).
	out, err := ghRunner(ctx, "issue", "list",
		"--repo", owner+"/"+repo,
		"--state", "open",
		"--json", "number,title,body,state,labels,milestone",
		"--limit", "100",
	)
	if err != nil {
		return nil, fmt.Errorf("gh issue list: %w", err)
	}

	var issues []Issue
	if err := json.Unmarshal([]byte(out), &issues); err != nil {
		return nil, fmt.Errorf("parse issue list: %w", err)
	}

	logger.Debug("fetched open issues", "repo", owner+"/"+repo, "open_count", len(issues))

	// Sort ascending by number (gh list returns newest-first by default).
	sort.Slice(issues, func(i, j int) bool {
		return issues[i].Number < issues[j].Number
	})

	// Build set of open issue numbers for O(1) lookup in blocked checks.
	openNums := make(map[int]bool, len(issues))
	for _, iss := range issues {
		openNums[iss.Number] = true
	}

	var selected []Issue
	for _, iss := range issues {
		if len(selected) >= limit {
			break
		}
		if opts.Exclude[iss.Number] {
			logger.Debug("skipping excluded issue",
				"issue", iss.Number,
				"title", iss.Title,
			)
			continue
		}
		if reason := skipReason(iss, opts.RequiredLabel); reason != "" {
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
		if err != nil {
			logger.Warn("failed to check blocked status; skipping issue",
				"issue", iss.Number,
				"err", err,
			)
			continue
		}
		if len(blockers) > 0 {
			logger.Info("skipping blocked issue",
				"issue", iss.Number,
				"title", iss.Title,
				"blocked_by", blockers,
				"source", source,
			)
			continue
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

// OpenPRClaimedIssues returns a map of issue number to PR URL for every issue
// already linked to an open pull request in owner/repo.
func OpenPRClaimedIssues(ctx context.Context, owner, repo string) (map[int]string, error) {
	out, err := ghRunner(ctx, "pr", "list",
		"--repo", owner+"/"+repo,
		"--state", "open",
		"--limit", "100",
		"--json", "number,url,body,headRefName,closingIssuesReferences",
	)
	if err != nil {
		return nil, fmt.Errorf("gh pr list: %w", err)
	}
	return ParseOpenPRClaims([]byte(out))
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
	claims := make(map[int]string)
	if len(bytes.TrimSpace(raw)) == 0 {
		return claims, nil
	}

	var prs []struct {
		Number                  int    `json:"number"`
		URL                     string `json:"url"`
		Body                    string `json:"body"`
		HeadRefName             string `json:"headRefName"`
		ClosingIssuesReferences []struct {
			Number int `json:"number"`
		} `json:"closingIssuesReferences"`
	}
	if err := json.Unmarshal(raw, &prs); err != nil {
		return nil, fmt.Errorf("parse pr list: %w", err)
	}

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
		for _, ref := range pr.ClosingIssuesReferences {
			claim(ref.Number, pr.URL)
		}
		for _, m := range closingKeywordPattern.FindAllStringSubmatch(pr.Body, -1) {
			if n, err := strconv.Atoi(m[1]); err == nil {
				claim(n, pr.URL)
			}
		}
		for _, m := range issueBranchPattern.FindAllStringSubmatch(pr.HeadRefName, -1) {
			if n, err := strconv.Atoi(m[1]); err == nil {
				claim(n, pr.URL)
			}
		}
	}
	return claims, nil
}

// skipReason returns a human-readable reason to skip iss before checking
// blockers, or "" if the issue is eligible.
func skipReason(iss Issue, requiredLabel string) string {
	if iss.HasLabel(FeatureLabel) {
		return "parent feature (" + FeatureLabel + ")"
	}
	req := strings.TrimSpace(requiredLabel)
	if req != "" && !iss.HasLabel(req) {
		return "missing required label " + req
	}
	return ""
}

// BlockingIssues returns the sorted list of open issue numbers blocking iss,
// along with the detection source ("body", "graphql", or "body+graphql").
//
// Both body-text ("Blocked by #NNN") and GitHub GraphQL native `blockedBy`
// relationships are evaluated and combined so neither source is silently
// bypassed when the other returns empty.
func BlockingIssues(ctx context.Context, owner, repo string, iss Issue, openNums map[int]bool, logger *slog.Logger) ([]int, string, error) {
	if logger == nil {
		logger = slog.Default()
	}

	bodyBlockers := BlockedByInBody(iss.Body, openNums)

	gqlBlockers, err := blockedByGraphQL(ctx, owner, repo, iss.Number, openNums)
	if err != nil {
		logger.Debug("graphql blockedBy check failed; relying on body text",
			"issue", iss.Number,
			"err", err,
		)
		if len(bodyBlockers) > 0 {
			return bodyBlockers, "body", nil
		}
		return nil, "", nil
	}

	merged := mergeUniqueInts(bodyBlockers, gqlBlockers)
	switch {
	case len(bodyBlockers) > 0 && len(gqlBlockers) > 0:
		return merged, "body+graphql", nil
	case len(bodyBlockers) > 0:
		return merged, "body", nil
	case len(gqlBlockers) > 0:
		return merged, "graphql", nil
	default:
		return nil, "", nil
	}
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

// blockedByGraphQL queries GitHub's native Issue.blockedBy relationship to
// find open blocking issues.
func blockedByGraphQL(ctx context.Context, owner, repo string, number int, openNums map[int]bool) ([]int, error) {
	query := `query($owner: String!, $repo: String!, $number: Int!) {
  repository(owner: $owner, name: $repo) {
    issue(number: $number) {
      blockedBy(first: 20) {
        nodes { number state }
      }
    }
  }
}`
	out, err := ghRunner(ctx, "api", "graphql",
		"-f", "query="+query,
		"-F", "owner="+owner,
		"-F", "repo="+repo,
		"-F", fmt.Sprintf("number=%d", number),
	)
	if err != nil {
		return nil, fmt.Errorf("graphql: %w", err)
	}

	var result struct {
		Data struct {
			Repository struct {
				Issue struct {
					BlockedBy struct {
						Nodes []struct {
							Number int    `json:"number"`
							State  string `json:"state"`
						} `json:"nodes"`
					} `json:"blockedBy"`
				} `json:"issue"`
			} `json:"repository"`
		} `json:"data"`
		Errors []struct{ Message string } `json:"errors"`
	}
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		return nil, err
	}
	if len(result.Errors) > 0 {
		return nil, fmt.Errorf("graphql error: %s", result.Errors[0].Message)
	}

	var blockers []int
	seen := make(map[int]bool)
	for _, node := range result.Data.Repository.Issue.BlockedBy.Nodes {
		if strings.EqualFold(node.State, "OPEN") && openNums[node.Number] && !seen[node.Number] {
			seen[node.Number] = true
			blockers = append(blockers, node.Number)
		}
	}
	sort.Ints(blockers)
	return blockers, nil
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
