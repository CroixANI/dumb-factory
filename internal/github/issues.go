// Package github provides functions for fetching and filtering GitHub issues
// via the gh CLI (GraphQL and REST endpoints).
package github

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"os/exec"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// FeatureLabel marks parent tracking issues (epics/features) that should not
// be executed directly by the coder agent.
const FeatureLabel = "type:feature"

// Label represents a GitHub issue label returned by the gh CLI.
type Label struct {
	Name string `json:"name"`
}

// Issue holds the fields we care about from gh issue list / view.
type Issue struct {
	Number int     `json:"number"`
	Title  string  `json:"title"`
	Body   string  `json:"body"`
	State  string  `json:"state"`
	Labels []Label `json:"labels"`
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
}

// blockedByPattern matches lines like "Blocked by #42" or "blocked by #42".
var blockedByPattern = regexp.MustCompile(`(?i)blocked\s+by\s+#(\d+)`)

// NextWorkableIssue returns the lowest-numbered open issue that is eligible
// under opts and not blocked by any other open issue, or nil if none exist.
func NextWorkableIssue(owner, repo string, opts FilterOptions) (*Issue, error) {
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}

	// List all open issues (up to 100; enough for most repos).
	out, err := ghRun("issue", "list",
		"--repo", owner+"/"+repo,
		"--state", "open",
		"--json", "number,title,body,state,labels",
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

	for _, iss := range issues {
		if reason := skipReason(iss, opts.RequiredLabel); reason != "" {
			logger.Debug("skipping issue",
				"issue", iss.Number,
				"title", iss.Title,
				"labels", iss.LabelNames(),
				"reason", reason,
			)
			continue
		}

		blockers, source, err := BlockingIssues(owner, repo, iss, openNums, logger)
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

		issueCopy := iss
		logger.Debug("selected workable issue",
			"issue", issueCopy.Number,
			"title", issueCopy.Title,
			"labels", issueCopy.LabelNames(),
		)
		return &issueCopy, nil
	}
	return nil, nil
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
func BlockingIssues(owner, repo string, iss Issue, openNums map[int]bool, logger *slog.Logger) ([]int, string, error) {
	if logger == nil {
		logger = slog.Default()
	}

	bodyBlockers := BlockedByInBody(iss.Body, openNums)

	gqlBlockers, err := blockedByGraphQL(owner, repo, iss.Number, openNums)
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
func blockedByGraphQL(owner, repo string, number int, openNums map[int]bool) ([]int, error) {
	query := `query($owner: String!, $repo: String!, $number: Int!) {
  repository(owner: $owner, name: $repo) {
    issue(number: $number) {
      blockedBy(first: 20) {
        nodes { number state }
      }
    }
  }
}`
	out, err := ghRun("api", "graphql",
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

// ghRun runs `gh <args>` and returns stdout trimmed of surrounding whitespace.
func ghRun(args ...string) (string, error) {
	cmd := exec.Command("gh", args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(stdout.String()), nil
}
