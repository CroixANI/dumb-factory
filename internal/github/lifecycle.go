package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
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

// ListOpenReleaseMilestones returns open Milestones of owner/repo whose title
// starts with "release/", sorted by Number ascending. Every page is fetched;
// a failure on any page fails the listing.
func (c *Client) ListOpenReleaseMilestones(ctx context.Context, owner, repo string) ([]MilestoneInfo, error) {
	all, err := restList[MilestoneInfo](ctx, c, fmt.Sprintf("repos/%s/%s/milestones?state=open", owner, repo))
	if err != nil {
		return nil, fmt.Errorf("list milestones: %w", err)
	}
	return filterReleaseMilestones(all), nil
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
	return filterReleaseMilestones(all), nil
}

// filterReleaseMilestones keeps release/* Milestones sorted by Number.
func filterReleaseMilestones(all []MilestoneInfo) []MilestoneInfo {
	var out []MilestoneInfo
	for _, ms := range all {
		if strings.HasPrefix(strings.TrimSpace(ms.Title), ReleaseMilestonePrefix) {
			out = append(out, ms)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Number < out[j].Number })
	return out
}

// GetMilestone returns the current state of Milestone number in owner/repo
// (open or closed) via the REST API.
func (c *Client) GetMilestone(ctx context.Context, owner, repo string, number int) (MilestoneInfo, error) {
	out, err := c.run(ctx, "api",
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
func (c *Client) CloseMilestone(ctx context.Context, owner, repo string, number int) error {
	if _, err := c.run(ctx, "api",
		fmt.Sprintf("repos/%s/%s/milestones/%d", owner, repo, number),
		"-X", "PATCH",
		"-f", "state=closed",
	); err != nil {
		return fmt.Errorf("close milestone %d: %w", number, err)
	}
	return nil
}

// ListIssuesByMilestone returns every page of issues (open and closed)
// assigned to Milestone milestoneNumber, sorted by Number ascending.
func (c *Client) ListIssuesByMilestone(ctx context.Context, owner, repo string, milestoneNumber int) ([]Issue, error) {
	return c.listRepoIssuesByNumber(ctx, owner, repo, "state=all&milestone="+strconv.Itoa(milestoneNumber))
}

// ListAllIssues returns every page of issues (open and closed) of
// owner/repo, sorted by Number ascending.
func (c *Client) ListAllIssues(ctx context.Context, owner, repo string) ([]Issue, error) {
	return c.listRepoIssuesByNumber(ctx, owner, repo, "state=all")
}

func (c *Client) listRepoIssuesByNumber(ctx context.Context, owner, repo, filter string) ([]Issue, error) {
	issues, err := c.listRepoIssues(ctx, owner, repo, filter)
	if err != nil {
		return nil, err
	}
	sort.Slice(issues, func(i, j int) bool { return issues[i].Number < issues[j].Number })
	return issues, nil
}

// SubIssues returns every page of native GitHub sub-issues of featureNumber
// with their repository and authoritative state. It returns an error wrapping
// ErrUnsupported when GitHub does not support sub-issues; any other error
// means the child set is incomplete and the caller must not close the Feature.
func (c *Client) SubIssues(ctx context.Context, owner, repo string, featureNumber int) ([]RelatedIssue, error) {
	subs, err := c.issueConnection(ctx, owner, repo, featureNumber, "subIssues")
	if err != nil {
		return nil, fmt.Errorf("sub-issues of #%d: %w", featureNumber, err)
	}
	return subs, nil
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
func (c *Client) CloseIssueWithComment(ctx context.Context, owner, repo string, number int, comment string) error {
	args := []string{"issue", "close", strconv.Itoa(number), "--repo", owner + "/" + repo}
	if strings.TrimSpace(comment) != "" {
		args = append(args, "--comment", comment)
	}
	if _, err := c.run(ctx, args...); err != nil {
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

// ParseArchiveBranch returns the milestone number of a canonical archive
// branch, or zero if branch does not name one.
func ParseArchiveBranch(branch string) int {
	suffix, ok := strings.CutPrefix(branch, archiveBranchPrefix)
	if !ok {
		return 0
	}
	number, err := strconv.Atoi(suffix)
	if err != nil || number <= 0 || strconv.Itoa(number) != suffix {
		return 0
	}
	return number
}

var archiveRepoFullName = regexp.MustCompile(`^[A-Za-z0-9._-]+/[A-Za-z0-9._-]+$`)
var archiveHeadSHA = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)

// ArchivePR identifies an archive pull request and the head selected for monitoring.
type ArchivePR struct {
	URL             string
	Number          int
	Branch          string
	HeadSHA         string
	MilestoneNumber int
	// PublishedByHost records a successful publication by the current archive run.
	PublishedByHost bool
}

// ErrArchivePRIdentity reports a confirmed identity mismatch or multiple
// matching archive PRs. The current archive attempt must stop.
var ErrArchivePRIdentity = errors.New("archive pull request identity conflict")

// FindOpenArchivePR returns the verified open archive PR for the
// milestone, or a zero ArchivePR when no candidate exists. Every page is fetched. Missing
// facts return ErrIncomplete and confirmed conflicts return ErrArchivePRIdentity.
func (c *Client) FindOpenArchivePR(ctx context.Context, owner, repo string, milestoneNumber int) (ArchivePR, error) {
	if milestoneNumber <= 0 {
		return ArchivePR{}, fmt.Errorf("invalid archive milestone number %d", milestoneNumber)
	}
	branch := ArchiveBranchName(milestoneNumber)
	repository := owner + "/" + repo
	path := fmt.Sprintf("repos/%s/%s/pulls?state=open&head=%s",
		owner, repo, url.QueryEscape(owner+":"+branch))
	// Keep an explicit null repository distinct from an omitted field.
	type ref struct {
		Ref  string          `json:"ref"`
		SHA  string          `json:"sha"`
		Repo json.RawMessage `json:"repo"`
	}
	type repoIdentity struct {
		FullName string `json:"full_name"`
	}
	prs, err := restList[struct {
		Number    int             `json:"number"`
		HTMLURL   string          `json:"html_url"`
		State     string          `json:"state"`
		Head      ref             `json:"head"`
		Base      ref             `json:"base"`
		Milestone json.RawMessage `json:"milestone"`
	}](ctx, c, path)
	if err != nil {
		return ArchivePR{}, fmt.Errorf("list archive PRs: %w", err)
	}
	var found ArchivePR
	var incomplete error
	for _, pr := range prs {
		if pr.Head.Ref == "" {
			incomplete = fmt.Errorf("archive PR lookup for %s: PR #%d missing head ref: %w", branch, pr.Number, ErrIncomplete)
			continue
		}
		if pr.Head.Ref != branch {
			continue
		}
		if string(pr.Head.Repo) == "null" {
			return ArchivePR{}, fmt.Errorf("archive PR #%d for %s: head repository was deleted: %w", pr.Number, branch, ErrArchivePRIdentity)
		}
		var headRepo repoIdentity
		if err := json.Unmarshal(pr.Head.Repo, &headRepo); err != nil || !archiveRepoFullName.MatchString(headRepo.FullName) {
			incomplete = fmt.Errorf("archive PR #%d for %s: missing or invalid head repository: %w", pr.Number, branch, ErrIncomplete)
			continue
		}
		if !strings.EqualFold(headRepo.FullName, repository) {
			continue
		}

		// An explicit null means GitHub confirmed the PR has no milestone.
		var milestone struct {
			Number int `json:"number"`
		}
		milestoneErr := json.Unmarshal(pr.Milestone, &milestone)
		var baseRepo repoIdentity
		baseRepoKnown := json.Unmarshal(pr.Base.Repo, &baseRepo) == nil && archiveRepoFullName.MatchString(baseRepo.FullName)
		urlRepo, hasPullPath := strings.CutSuffix(pr.HTMLURL, "/pull/"+strconv.Itoa(pr.Number))
		urlMatches := hasPullPath && strings.EqualFold(urlRepo, "https://github.com/"+repository)
		var problem string
		head := strings.ToLower(pr.Head.SHA)
		switch {
		case pr.State != "" && pr.State != "open":
			problem = "expected open state"
		case pr.Base.Ref != "" && pr.Base.Ref != "main":
			problem = "expected main base"
		case baseRepoKnown && !strings.EqualFold(baseRepo.FullName, repository):
			problem = "unexpected base repository"
		case string(pr.Milestone) == "null":
			problem = fmt.Sprintf("expected milestone #%d, PR has no milestone", milestoneNumber)
		case milestoneErr == nil && milestone.Number > 0 && milestone.Number != milestoneNumber:
			problem = fmt.Sprintf("expected milestone #%d, got #%d", milestoneNumber, milestone.Number)
		case pr.Number < 0:
			problem = "invalid pull request number"
		case pr.Number > 0 && pr.HTMLURL != "" && !urlMatches:
			problem = "pull request URL does not match the repository and number"
		case pr.State == "" || pr.Base.Ref == "" || !baseRepoKnown ||
			milestoneErr != nil || milestone.Number <= 0 || pr.Number == 0 || pr.HTMLURL == "" || !archiveHeadSHA.MatchString(head):
			incomplete = fmt.Errorf("archive PR #%d for %s: missing or invalid identity fields: %w", pr.Number, branch, ErrIncomplete)
			continue
		case found.Number != 0:
			problem = "multiple matching pull requests"
		}
		if problem != "" {
			return ArchivePR{}, fmt.Errorf("archive PR #%d for %s: %s: %w", pr.Number, branch, problem, ErrArchivePRIdentity)
		}
		found = ArchivePR{URL: pr.HTMLURL, Number: pr.Number, Branch: branch, HeadSHA: head, MilestoneNumber: milestoneNumber}
	}
	if incomplete != nil {
		return ArchivePR{}, incomplete
	}
	return found, nil
}
