package github

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// ReleaseMilestonePrefix is the title prefix of Milestones that represent a
// release and are eligible for lifecycle automation.
const ReleaseMilestonePrefix = "release/"

// archiveBranchPrefix is the head branch prefix of OpenSpec archive PRs.
const archiveBranchPrefix = "spec/archive-milestone-"

// MilestoneInfo holds the fields of a GitHub Milestone returned by the REST
// API (`gh api repos/<owner>/<repo>/milestones`).
type MilestoneInfo struct {
	Number       int    `json:"number"`
	Title        string `json:"title"`
	Description  string `json:"description"`
	State        string `json:"state"`
	OpenIssues   int    `json:"open_issues"`
	ClosedIssues int    `json:"closed_issues"`
}

// checklistTaskPattern matches markdown checklist items referencing an
// issue, such as "- [ ] #10" or "- [x] #10".
var checklistTaskPattern = regexp.MustCompile(`(?m)^\s*[-*]\s*\[[ xX]\]\s*#(\d+)\b`)

// partOfPattern matches "Part of #F" references in issue bodies.
var partOfPattern = regexp.MustCompile(`(?i)\bpart\s+of\s+#(\d+)\b`)

// openSpecChangePattern matches OpenSpec change paths like
// "openspec/changes/<name>".
var openSpecChangePattern = regexp.MustCompile(`(?i)openspec/changes/([a-z0-9][a-z0-9-]*)`)

// issueListFields is the --json field set used for lifecycle issue listings.
const issueListFields = "number,title,body,state,labels,milestone"

// ListOpenReleaseMilestones returns open Milestones of owner/repo whose title
// starts with "release/", sorted by Number ascending.
func ListOpenReleaseMilestones(ctx context.Context, owner, repo string) ([]MilestoneInfo, error) {
	out, err := ghRunner(ctx, "api",
		fmt.Sprintf("repos/%s/%s/milestones?state=open&per_page=100", owner, repo),
	)
	if err != nil {
		return nil, fmt.Errorf("gh api milestones: %w", err)
	}
	return ParseReleaseMilestones([]byte(out))
}

// ParseReleaseMilestones parses a Milestones REST API JSON array and returns
// only the Milestones whose title starts with "release/", sorted by Number
// ascending.
func ParseReleaseMilestones(raw []byte) ([]MilestoneInfo, error) {
	if len(strings.TrimSpace(string(raw))) == 0 {
		return nil, nil
	}
	var all []MilestoneInfo
	if err := json.Unmarshal(raw, &all); err != nil {
		return nil, fmt.Errorf("parse milestones: %w", err)
	}
	var out []MilestoneInfo
	for _, ms := range all {
		if strings.HasPrefix(strings.TrimSpace(ms.Title), ReleaseMilestonePrefix) {
			out = append(out, ms)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Number < out[j].Number })
	return out, nil
}

// GetMilestone returns the current state of Milestone number in owner/repo
// (open or closed) via the REST API.
func GetMilestone(ctx context.Context, owner, repo string, number int) (MilestoneInfo, error) {
	out, err := ghRunner(ctx, "api",
		fmt.Sprintf("repos/%s/%s/milestones/%d", owner, repo, number),
	)
	if err != nil {
		return MilestoneInfo{}, fmt.Errorf("gh api milestone %d: %w", number, err)
	}
	return ParseMilestone([]byte(out), number)
}

// ParseMilestone parses a single Milestone REST API JSON object and verifies
// that it describes Milestone number and carries a state.
func ParseMilestone(raw []byte, number int) (MilestoneInfo, error) {
	var ms MilestoneInfo
	if err := json.Unmarshal(raw, &ms); err != nil {
		return MilestoneInfo{}, fmt.Errorf("parse milestone %d: %w", number, err)
	}
	if ms.Number != number {
		return MilestoneInfo{}, fmt.Errorf("parse milestone %d: response describes milestone %d", number, ms.Number)
	}
	if strings.TrimSpace(ms.State) == "" {
		return MilestoneInfo{}, fmt.Errorf("parse milestone %d: missing state", number)
	}
	return ms, nil
}

// CloseMilestone closes Milestone number in owner/repo.
func CloseMilestone(ctx context.Context, owner, repo string, number int) error {
	if _, err := ghRunner(ctx, "api",
		fmt.Sprintf("repos/%s/%s/milestones/%d", owner, repo, number),
		"-X", "PATCH",
		"-f", "state=closed",
	); err != nil {
		return fmt.Errorf("close milestone %d: %w", number, err)
	}
	return nil
}

// ListIssuesByMilestone returns all issues (open and closed) assigned to the
// Milestone titled milestoneTitle, sorted by Number ascending.
func ListIssuesByMilestone(ctx context.Context, owner, repo, milestoneTitle string) ([]Issue, error) {
	return listIssues(ctx,
		"issue", "list",
		"--repo", owner+"/"+repo,
		"--state", "all",
		"--milestone", milestoneTitle,
		"--limit", "200",
		"--json", issueListFields,
	)
}

// ListAllIssues returns up to 200 issues (open and closed) of owner/repo,
// sorted by Number ascending.
func ListAllIssues(ctx context.Context, owner, repo string) ([]Issue, error) {
	return listIssues(ctx,
		"issue", "list",
		"--repo", owner+"/"+repo,
		"--state", "all",
		"--limit", "200",
		"--json", issueListFields,
	)
}

func listIssues(ctx context.Context, args ...string) ([]Issue, error) {
	out, err := ghRunner(ctx, args...)
	if err != nil {
		return nil, fmt.Errorf("gh issue list: %w", err)
	}
	if strings.TrimSpace(out) == "" {
		return nil, nil
	}
	var issues []Issue
	if err := json.Unmarshal([]byte(out), &issues); err != nil {
		return nil, fmt.Errorf("parse issue list: %w", err)
	}
	sort.Slice(issues, func(i, j int) bool { return issues[i].Number < issues[j].Number })
	return issues, nil
}

// SubIssueNumbers returns the sorted issue numbers of the native GitHub
// sub-issues of featureNumber via GraphQL. It is best-effort: callers should
// treat an error as "no sub-issue information" rather than a hard failure.
func SubIssueNumbers(ctx context.Context, owner, repo string, featureNumber int) ([]int, error) {
	query := `query($owner: String!, $repo: String!, $number: Int!) {
  repository(owner: $owner, name: $repo) {
    issue(number: $number) {
      subIssues(first: 50) {
        nodes { number state }
      }
    }
  }
}`
	out, err := ghRunner(ctx, "api", "graphql",
		"-f", "query="+query,
		"-F", "owner="+owner,
		"-F", "repo="+repo,
		"-F", fmt.Sprintf("number=%d", featureNumber),
	)
	if err != nil {
		return nil, fmt.Errorf("graphql subIssues: %w", err)
	}

	var result struct {
		Data struct {
			Repository struct {
				Issue struct {
					SubIssues struct {
						Nodes []struct {
							Number int    `json:"number"`
							State  string `json:"state"`
						} `json:"nodes"`
					} `json:"subIssues"`
				} `json:"issue"`
			} `json:"repository"`
		} `json:"data"`
		Errors []struct{ Message string } `json:"errors"`
	}
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		return nil, fmt.Errorf("parse subIssues: %w", err)
	}
	if len(result.Errors) > 0 {
		return nil, fmt.Errorf("graphql error: %s", result.Errors[0].Message)
	}

	var nums []int
	for _, node := range result.Data.Repository.Issue.SubIssues.Nodes {
		nums = append(nums, node.Number)
	}
	return mergeUniqueInts(nums, nil), nil
}

// ExtractFeatureChildTasks returns the sorted unique child task numbers of
// feature, combining markdown checklist items ("- [ ] #N" / "- [x] #N") in
// the feature body, repoIssues whose body contains "Part of #<feature>", and
// the native subIssues numbers. The feature's own number is never included.
func ExtractFeatureChildTasks(feature Issue, repoIssues []Issue, subIssues []int) []int {
	seen := make(map[int]bool)
	add := func(n int) {
		if n > 0 && n != feature.Number {
			seen[n] = true
		}
	}

	for _, m := range checklistTaskPattern.FindAllStringSubmatch(feature.Body, -1) {
		if n, err := strconv.Atoi(m[1]); err == nil {
			add(n)
		}
	}
	for _, iss := range repoIssues {
		for _, m := range partOfPattern.FindAllStringSubmatch(iss.Body, -1) {
			if n, err := strconv.Atoi(m[1]); err == nil && n == feature.Number {
				add(iss.Number)
				break
			}
		}
	}
	for _, n := range subIssues {
		add(n)
	}

	if len(seen) == 0 {
		return nil
	}
	out := make([]int, 0, len(seen))
	for n := range seen {
		out = append(out, n)
	}
	sort.Ints(out)
	return out
}

// CloseIssueWithComment closes issue number in owner/repo, posting comment
// first when it is non-empty.
func CloseIssueWithComment(ctx context.Context, owner, repo string, number int, comment string) error {
	args := []string{"issue", "close", strconv.Itoa(number), "--repo", owner + "/" + repo}
	if strings.TrimSpace(comment) != "" {
		args = append(args, "--comment", comment)
	}
	if _, err := ghRunner(ctx, args...); err != nil {
		return fmt.Errorf("close issue #%d: %w", number, err)
	}
	return nil
}

// ExtractOpenSpecChanges returns the sorted unique OpenSpec change names
// referenced as "openspec/changes/<name>" in texts. Names are normalized to
// lower case and the "archive" directory is ignored.
func ExtractOpenSpecChanges(texts ...string) []string {
	seen := make(map[string]bool)
	for _, text := range texts {
		for _, m := range openSpecChangePattern.FindAllStringSubmatch(text, -1) {
			name := strings.ToLower(m[1])
			if name == "archive" {
				continue
			}
			seen[name] = true
		}
	}
	if len(seen) == 0 {
		return nil
	}
	out := make([]string, 0, len(seen))
	for name := range seen {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// ArchiveBranchName returns the deterministic head branch name of the
// OpenSpec archive PR for Milestone milestoneNumber.
func ArchiveBranchName(milestoneNumber int) string {
	return archiveBranchPrefix + strconv.Itoa(milestoneNumber)
}

// FindOpenArchivePR returns the URL of an open pull request in owner/repo
// whose head branch is ArchiveBranchName(milestoneNumber), or "" when none
// exists.
func FindOpenArchivePR(ctx context.Context, owner, repo string, milestoneNumber int) (string, error) {
	branch := ArchiveBranchName(milestoneNumber)
	out, err := ghRunner(ctx, "pr", "list",
		"--repo", owner+"/"+repo,
		"--state", "open",
		"--head", branch,
		"--limit", "100",
		"--json", "number,url,headRefName",
	)
	if err != nil {
		return "", fmt.Errorf("gh pr list: %w", err)
	}
	if strings.TrimSpace(out) == "" {
		return "", nil
	}
	var prs []struct {
		Number      int    `json:"number"`
		URL         string `json:"url"`
		HeadRefName string `json:"headRefName"`
	}
	if err := json.Unmarshal([]byte(out), &prs); err != nil {
		return "", fmt.Errorf("parse pr list: %w", err)
	}
	sort.Slice(prs, func(i, j int) bool { return prs[i].Number < prs[j].Number })
	for _, pr := range prs {
		if pr.HeadRefName == branch {
			return pr.URL, nil
		}
	}
	return "", nil
}
