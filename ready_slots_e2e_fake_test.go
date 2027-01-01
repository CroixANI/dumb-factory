package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/git/gittest"
	"dumb-factory/internal/testcmd"
)

const (
	slotsE2EStateFile = "slots-github.json"
	slotsE2ETraceFile = "slots-trace"
	slotsE2ELock      = "slots-github.lock"
	slotsE2EHoldFile  = "hold-second-coder"
	slotsE2EViewer    = "factory-bot"
	slotsE2ELabel     = "agent:claude"
	slotsE2EStopped   = "automation-stopped"
	slotsE2EPRBase    = 100
	slotsE2EAccount   = 7
	slotsE2EStaleLock = 5 * time.Second
)

type slotsE2EIssue struct {
	Number        int
	Title, Body   string
	File, Content string
	Resolution    string
	Blocker       int
	Closed        bool
}

type slotsE2EPR struct {
	Number, Issue int
	Branch, Body  string
	Labels        []string
	Merged        bool
	Comments      []e2eJSON
	LabelEvents   []e2eJSON
}

type slotsE2ERun struct {
	ID      int64
	PR      int
	Attempt int
	Head    string
	Failed  bool
}

type slotsE2EGitHub struct {
	Issues   []slotsE2EIssue
	PRs      []slotsE2EPR
	Runs     []slotsE2ERun
	Limit    int
	PeakPRs  int
	Parallel bool
	Strict   bool
	Updated  map[string]time.Time
}

var (
	slotsE2EIssueHeading = regexp.MustCompile(`## GitHub Issue #(\d+)`)
	slotsE2EConflictWork = regexp.MustCompile(`\*\*Work:\*\* issue #(\d+):`)
	slotsE2ERunsPath     = regexp.MustCompile(`^repos/o/r/actions/runs\?event=pull_request&head_sha=([0-9a-f]{40})&per_page=100$`)
	slotsE2EJobsPath     = regexp.MustCompile(`^repos/o/r/actions/runs/(\d+)/attempts/(\d+)/jobs\?per_page=100$`)
	slotsE2ENotesPath    = regexp.MustCompile(`^repos/o/r/check-runs/(\d+)/annotations$`)
	slotsE2ERerunPath    = regexp.MustCompile(`^repos/o/r/actions/runs/(\d+)/rerun-failed-jobs$`)
	slotsE2EComparePath  = regexp.MustCompile(`^repos/o/r/compare/main\.\.\.([0-9a-f]{40})\?per_page=1$`)
	slotsE2EUpdatePath   = regexp.MustCompile(`^repos/o/r/pulls/(\d+)/update-branch$`)
	slotsE2EIssueBranch  = regexp.MustCompile(`^work/issue-(\d+)-`)
)

func updateSlotsE2E(t *testing.T, dir string, change func(*slotsE2EGitHub) bool) {
	t.Helper()
	lock := filepath.Join(dir, slotsE2ELock)
	deadline := time.Now().Add(20 * time.Second)
	for {
		err := os.Mkdir(lock, 0o700)
		if err == nil {
			break
		}
		if !errors.Is(err, os.ErrExist) || time.Now().After(deadline) {
			t.Fatalf("lock fake GitHub: %v", err)
		}
		if info, statErr := os.Stat(lock); statErr == nil && time.Since(info.ModTime()) > slotsE2EStaleLock {
			_ = os.Remove(lock)
			continue
		}
		time.Sleep(2 * time.Millisecond)
	}
	defer func() { _ = os.Remove(lock) }()
	path := filepath.Join(dir, slotsE2EStateFile)
	var gh slotsE2EGitHub
	readResumeE2EJSON(t, path, &gh)
	if change(&gh) {
		writeResumeE2EJSON(t, path, gh)
	}
}

func (gh *slotsE2EGitHub) issue(number int) *slotsE2EIssue {
	for i := range gh.Issues {
		if gh.Issues[i].Number == number {
			return &gh.Issues[i]
		}
	}
	return nil
}

func (gh *slotsE2EGitHub) pr(number int) *slotsE2EPR {
	for i := range gh.PRs {
		if gh.PRs[i].Number == number {
			return &gh.PRs[i]
		}
	}
	return nil
}

func (pr *slotsE2EPR) addLabel(name string) {
	pr.Labels = append(pr.Labels, name)
	id := fmt.Sprintf("LE_%d_%d", pr.Number, len(pr.LabelEvents)+1)
	pr.LabelEvents = append(pr.LabelEvents, resumeE2EEvent(id, "LabeledEvent", name, time.Now().UTC().Truncate(time.Second)))
}

func (gh *slotsE2EGitHub) openPRs() []int {
	open := []int{}
	for _, pr := range gh.PRs {
		if !pr.Merged {
			open = append(open, pr.Number)
		}
	}
	return open
}

func (gh *slotsE2EGitHub) trace(t *testing.T, dir, format string, args ...any) {
	t.Helper()
	appendResumeE2E(t, filepath.Join(dir, slotsE2ETraceFile), fmt.Sprintf(format, args...)+fmt.Sprintf(" open=%v\n", gh.openPRs()))
}

func slotsE2EURL(number int) string { return fmt.Sprintf("https://github.com/o/r/pull/%d", number) }

func slotsE2EHead(t *testing.T, dir, branch string) string {
	t.Helper()
	return gittest.Git(t, filepath.Join(dir, "remote.git"), false, "rev-parse", "refs/heads/"+branch)
}

func slotsE2EMergeable(t *testing.T, dir, branch string) bool {
	t.Helper()
	tree := gittest.Git(t, filepath.Join(dir, "remote.git"), true, "merge-tree", "--write-tree", "refs/heads/main", "refs/heads/"+branch)
	return tree != "" && !strings.Contains(tree, "\n")
}

func runSlotsE2EGitHub(t *testing.T, dir string, args []string) {
	t.Helper()
	kind := "unexpected"
	var response any
	updateSlotsE2E(t, dir, func(gh *slotsE2EGitHub) bool {
		kind, response = gh.serve(t, dir, args)
		switch kind {
		case "create", "add-label", "comment", "rerun", "update-branch":
			return true
		}
		return false
	})
	appendResumeE2E(t, filepath.Join(dir, "gh-operations"), kind+"\n")
	if kind == "unexpected" {
		t.Fatalf("unexpected gh arguments: %q", args)
	}
	switch value := response.(type) {
	case nil:
	case string:
		fmt.Println(value)
	default:
		if err := json.NewEncoder(os.Stdout).Encode(value); err != nil {
			t.Fatal(err)
		}
	}
}

func (gh *slotsE2EGitHub) serve(t *testing.T, dir string, args []string) (string, any) {
	t.Helper()
	command := testcmd.Command{Args: args}
	switch {
	case len(args) > 2 && slices.Equal(args[:2], []string{"api", "graphql"}):
		return gh.graphQL(t, dir, args[2:])
	case slices.Equal(args, []string{"api", "repos/o/r/issues?state=open&sort=created&direction=asc&per_page=100&page=1"}):
		issues := []e2eJSON{}
		for _, issue := range gh.Issues {
			if !issue.Closed {
				issues = append(issues, gh.restIssue(issue))
			}
		}
		return "discovery", issues
	case slices.Equal(args, []string{"api", "repos/o/r/pulls?state=open&per_page=100&page=1"}):
		pulls := []e2eJSON{}
		for _, pr := range gh.PRs {
			if !pr.Merged {
				pulls = append(pulls, e2eJSON{
					"number": pr.Number, "html_url": slotsE2EURL(pr.Number), "draft": false, "labels": slotsE2ELabels(pr.Labels),
					"base": e2eJSON{"ref": "main"}, "milestone": nil,
					"head": e2eJSON{"ref": pr.Branch, "sha": slotsE2EHead(t, dir, pr.Branch), "repo": e2eJSON{"full_name": resumeE2ERepo}},
				})
			}
		}
		return "open-pulls", pulls
	case len(args) == 2 && args[0] == "api" && slotsE2ERunsPath.MatchString(args[1]):
		head := slotsE2ERunsPath.FindStringSubmatch(args[1])[1]
		runs := []e2eJSON{}
		for _, run := range gh.Runs {
			if run.Head != head {
				continue
			}
			conclusion := "success"
			if run.Failed {
				conclusion = "failure"
			}
			runs = append(runs, e2eJSON{
				"id": run.ID, "workflow_id": 1, "run_attempt": run.Attempt, "head_sha": run.Head,
				"head_branch": gh.pr(run.PR).Branch, "head_repository": e2eJSON{"full_name": resumeE2ERepo},
				"pull_requests": []e2eJSON{{"number": run.PR}}, "event": "pull_request", "status": "completed", "conclusion": conclusion,
			})
		}
		return "actions", e2eJSON{"total_count": len(runs), "workflow_runs": runs}
	case len(args) == 2 && args[0] == "api" && slotsE2EJobsPath.MatchString(args[1]):
		match := slotsE2EJobsPath.FindStringSubmatch(args[1])
		id, _ := strconv.ParseInt(match[1], 10, 64)
		attempt, _ := strconv.Atoi(match[2])
		index := slices.IndexFunc(gh.Runs, func(run slotsE2ERun) bool { return run.ID == id && run.Attempt == attempt && run.Failed })
		if index < 0 {
			return "unexpected", nil
		}
		job := e2eJSON{"id": id*10 + int64(attempt), "name": "test", "conclusion": "failure", "steps": []e2eJSON{}}
		return "jobs", e2eJSON{"total_count": 1, "jobs": []e2eJSON{job}}
	case len(args) == 2 && args[0] == "api" && slotsE2ENotesPath.MatchString(args[1]):
		return "annotations", []e2eJSON{}
	case len(args) == 4 && slices.Equal(args[:3], []string{"api", "--method", "POST"}) && slotsE2ERerunPath.MatchString(args[3]):
		id, _ := strconv.ParseInt(slotsE2ERerunPath.FindStringSubmatch(args[3])[1], 10, 64)
		index := slices.IndexFunc(gh.Runs, func(run slotsE2ERun) bool { return run.ID == id && run.Failed })
		if index < 0 {
			return "unexpected", nil
		}
		run := &gh.Runs[index]
		run.Attempt, run.Failed = run.Attempt+1, false
		gh.trace(t, dir, "rerun #%d", run.PR)
		return "rerun", e2eJSON{}
	case gh.Strict && slices.Equal(args, []string{"api", "repos/o/r/rules/branches/main?per_page=100&page=1"}):
		return "main-rules", []e2eJSON{{"type": "required_status_checks", "parameters": e2eJSON{
			"strict_required_status_checks_policy": true, "required_status_checks": []e2eJSON{{"context": "test"}},
		}}}
	case len(args) == 4 && args[0] == "api" && args[2] == "--jq" && slotsE2EComparePath.MatchString(args[1]):
		remote, head := filepath.Join(dir, "remote.git"), slotsE2EComparePath.FindStringSubmatch(args[1])[1]
		behind, err := strconv.Atoi(gittest.Git(t, remote, false, "rev-list", "--count", head+"..refs/heads/main"))
		if err != nil {
			t.Fatal(err)
		}
		return "compare", e2eJSON{"behind": behind, "main": slotsE2EHead(t, dir, "main")}
	case len(args) == 6 && slices.Equal(args[:5], []string{"api", "--hostname", "github.com", "graphql", "-f"}) && strings.Contains(args[5], "viewer{databaseId}"):
		return "account", e2eJSON{"data": e2eJSON{"viewer": e2eJSON{"databaseId": slotsE2EAccount}}}
	case len(args) == 8 && slices.Equal(args[:5], []string{"api", "--hostname", "github.com", "--method", "PUT"}) && slotsE2EUpdatePath.MatchString(args[5]):
		number, _ := strconv.Atoi(slotsE2EUpdatePath.FindStringSubmatch(args[5])[1])
		return gh.updateBranch(t, dir, number, strings.TrimPrefix(args[7], "expected_head_sha="))
	case len(args) == 7 && args[0] == "issue" && args[1] == "view" && command.Option("--repo") == resumeE2ERepo:
		number, _ := strconv.Atoi(args[2])
		issue := gh.issue(number)
		if issue == nil {
			return "unexpected", nil
		}
		state := "OPEN"
		if issue.Closed {
			state = "CLOSED"
		}
		return "issue", e2eJSON{"number": issue.Number, "title": issue.Title, "body": issue.Body, "state": state, "labels": []e2eJSON{}, "milestone": nil}
	case len(args) == 7 && args[0] == "pr" && args[1] == "view" && command.Option("--repo") == resumeE2ERepo:
		number, _ := strconv.Atoi(args[2])
		pr := gh.pr(number)
		if pr == nil {
			return "unexpected", nil
		}
		return fmt.Sprintf("snapshot-%d", number), gh.viewPR(t, dir, *pr)
	case len(args) >= 2 && slices.Equal(args[:2], []string{"pr", "create"}):
		return gh.create(t, dir, command)
	case len(args) == 10 && slices.Equal(args[:5], []string{"label", "list", "--repo", resumeE2ERepo, "--search"}) &&
		slices.Contains([]string{slotsE2ELabel, slotsE2EStopped}, args[5]) && slices.Equal(args[6:], []string{"--json", "name", "--limit", "1000"}):
		return "label-lookup", []e2eJSON{{"name": args[5]}}
	case len(args) == 7 && slices.Equal(args[:2], []string{"pr", "edit"}) && slices.Equal(args[3:6], []string{"--repo", resumeE2ERepo, "--add-label"}) &&
		slices.Contains([]string{slotsE2ELabel, slotsE2EStopped}, args[6]):
		for i := range gh.PRs {
			if slotsE2EURL(gh.PRs[i].Number) == args[2] && !slices.Contains(gh.PRs[i].Labels, args[6]) {
				gh.PRs[i].addLabel(args[6])
				return "add-label", nil
			}
		}
		return "unexpected", nil
	case len(args) == 7 && slices.Equal(args[:2], []string{"pr", "comment"}) && slices.Equal(args[3:6], []string{"--repo", resumeE2ERepo, "--body"}):
		for i := range gh.PRs {
			pr := &gh.PRs[i]
			if slotsE2EURL(pr.Number) == args[2] {
				id := fmt.Sprintf("IC_%d_%d", pr.Number, len(pr.Comments)+1)
				pr.Comments = append(pr.Comments, resumeE2EComment(id, args[6], time.Now().UTC().Truncate(time.Second)))
				return "comment", nil
			}
		}
		return "unexpected", nil
	}
	return releaseE2EResponse(args)
}

func (gh *slotsE2EGitHub) updateBranch(t *testing.T, dir string, number int, expected string) (string, any) {
	t.Helper()
	pr := gh.pr(number)
	if pr == nil || pr.Merged || slotsE2EHead(t, dir, pr.Branch) != expected {
		return "unexpected", nil
	}
	git := func(args ...string) string { return gittest.Git(t, filepath.Join(dir, "remote.git"), false, args...) }
	main := slotsE2EHead(t, dir, "main")
	head := git("commit-tree", git("merge-tree", "--write-tree", expected, main), "-p", expected, "-p", main, "-m", "Merge branch 'main' into "+pr.Branch)
	git("update-ref", "refs/heads/"+pr.Branch, head, expected)
	if gh.Updated == nil {
		gh.Updated = map[string]time.Time{}
	}
	gh.Updated[head] = time.Now().UTC().Truncate(time.Second)
	gh.trace(t, dir, "update #%d", number)
	return "update-branch", e2eJSON{}
}

func (gh *slotsE2EGitHub) create(t *testing.T, dir string, command testcmd.Command) (string, any) {
	t.Helper()
	branch := command.Option("--head")
	match := slotsE2EIssueBranch.FindStringSubmatch(branch)
	if match == nil || command.Option("--base") != "main" || command.Option("--repo") != resumeE2ERepo || slices.Contains(command.Args, "--draft") {
		return "unexpected", nil
	}
	number, _ := strconv.Atoi(match[1])
	if gh.issue(number) == nil || !strings.Contains(command.Option("--body"), fmt.Sprintf("Closes #%d", number)) {
		return "unexpected", nil
	}
	pr := slotsE2EPR{Number: slotsE2EPRBase + len(gh.PRs) + 1, Issue: number, Branch: branch, Body: command.Option("--body")}
	gh.PRs = append(gh.PRs, pr)
	open := len(gh.openPRs())
	gh.PeakPRs = max(gh.PeakPRs, open)
	if gh.Limit > 0 && open > gh.Limit {
		gh.trace(t, dir, "over-limit #%d", pr.Number)
	}
	gh.trace(t, dir, "create #%d for #%d", pr.Number, number)
	return "create", slotsE2EURL(pr.Number)
}

func slotsE2ELabels(names []string) []e2eJSON {
	labels := []e2eJSON{}
	for _, name := range names {
		labels = append(labels, e2eJSON{"name": name})
	}
	return labels
}

func (gh *slotsE2EGitHub) restIssue(issue slotsE2EIssue) e2eJSON {
	return e2eJSON{"number": issue.Number, "title": issue.Title, "body": issue.Body, "state": "open", "labels": []e2eJSON{}}
}

func (gh *slotsE2EGitHub) prState(pr slotsE2EPR) (string, any) {
	if pr.Merged {
		return "MERGED", "2000-01-01T12:00:00Z"
	}
	return "OPEN", nil
}

func (gh *slotsE2EGitHub) viewPR(t *testing.T, dir string, pr slotsE2EPR) e2eJSON {
	t.Helper()
	state, mergedAt := gh.prState(pr)
	mergeable, status := "MERGEABLE", "CLEAN"
	if !slotsE2EMergeable(t, dir, pr.Branch) {
		mergeable, status = "CONFLICTING", "DIRTY"
	}
	return e2eJSON{
		"number": pr.Number, "url": slotsE2EURL(pr.Number), "state": state, "mergedAt": mergedAt, "isDraft": false,
		"isCrossRepository": false, "baseRefName": "main", "baseRefOid": slotsE2EHead(t, dir, "main"),
		"headRefName": pr.Branch, "headRefOid": slotsE2EHead(t, dir, pr.Branch),
		"headRepository": e2eJSON{"name": "r"}, "headRepositoryOwner": e2eJSON{"login": "o"},
		"mergeable": mergeable, "mergeStateStatus": status, "labels": slotsE2ELabels(pr.Labels), "milestone": nil,
	}
}

func (gh *slotsE2EGitHub) issueNode(number int) e2eJSON {
	state := "OPEN"
	if issue := gh.issue(number); issue != nil && issue.Closed {
		state = "CLOSED"
	}
	return e2eJSON{"number": number, "state": state, "repository": e2eJSON{"nameWithOwner": resumeE2ERepo}}
}

func (gh *slotsE2EGitHub) graphQL(t *testing.T, dir string, args []string) (string, any) {
	t.Helper()
	var query string
	vars := map[string]string{}
	for i, arg := range args {
		if value, ok := strings.CutPrefix(arg, "query="); ok {
			query = value
		}
		if i > 0 && (args[i-1] == "-F" || args[i-1] == "-f") {
			if key, value, ok := strings.Cut(arg, "="); ok && key != "query" {
				vars[key] = value
			}
		}
	}
	if vars["owner"] != "o" || (vars["repo"] != "r" && vars["name"] != "r") {
		return "unexpected", nil
	}
	number, _ := strconv.Atoi(vars["number"])
	repo := e2eJSON{"nameWithOwner": resumeE2ERepo}
	data := e2eJSON{"viewer": e2eJSON{"__typename": "User", "login": slotsE2EViewer}, "repository": repo}
	kind := ""
	switch {
	case vars["commit"] != "":
		kind, repo["object"] = "update-commit", e2eJSON{
			"oid": vars["commit"], "committedDate": gh.Updated[vars["commit"]],
			"author":    e2eJSON{"user": e2eJSON{"databaseId": slotsE2EAccount}},
			"signature": e2eJSON{"state": "VALID", "wasSignedByGitHub": true},
		}
	case strings.Contains(query, "query Launch"):
		kind, repo["visibility"] = "access", "PRIVATE"
	case strings.Contains(query, "pullRequests(states: OPEN"):
		nodes := []e2eJSON{}
		for _, pr := range gh.PRs {
			if !pr.Merged {
				node := gh.viewPR(t, dir, pr)
				node["title"], node["body"] = gh.issue(pr.Issue).Title, pr.Body
				node["viewerDidAuthor"], node["updatedAt"] = true, "2000-01-01T12:00:00Z"
				node["labels"], node["closingIssuesReferences"] = resumeE2EConn(slotsE2ELabels(pr.Labels)...), resumeE2EConn(gh.issueNode(pr.Issue))
				nodes = append(nodes, node)
			}
		}
		kind, repo["pullRequests"] = "claims", resumeE2EConn(nodes...)
	case strings.Contains(query, "REOPENED_EVENT"):
		issue := gh.issueNode(number)
		issue["timelineItems"] = e2eJSON{"totalCount": 0}
		kind, repo["issue"] = "dispatch-state", issue
	case strings.Contains(query, "blockedBy"):
		issue := gh.issue(number)
		if issue == nil {
			return "unexpected", nil
		}
		blockers := []e2eJSON{}
		if issue.Blocker != 0 {
			blockers = append(blockers, gh.issueNode(issue.Blocker))
		}
		kind, repo["issue"] = "blockers", e2eJSON{"blockedBy": resumeE2EConn(blockers...)}
	case strings.Contains(query, "pullRequest(number: $number)") && strings.Contains(query, "closingIssuesReferences"):
		pr := gh.pr(number)
		if pr == nil {
			return "unexpected", nil
		}
		kind, repo["pullRequest"] = "claim-refs", e2eJSON{
			"number": pr.Number, "url": slotsE2EURL(pr.Number), "headRefOid": slotsE2EHead(t, dir, pr.Branch),
			"closingIssuesReferences": resumeE2EConn(gh.issueNode(pr.Issue)),
		}
	case strings.Contains(query, "issue(number: $number)"):
		kind, repo["issue"] = "claim-issue", gh.issueNode(number)
	case strings.Contains(query, "latestOpinionatedReviews"):
		pr := gh.pr(number)
		if pr == nil {
			return "unexpected", nil
		}
		view := gh.viewPR(t, dir, *pr)
		state, _ := gh.prState(*pr)
		kind, repo["pullRequest"] = "eligibility", e2eJSON{
			"number": pr.Number, "url": view["url"], "state": state, "isDraft": false, "baseRefName": "main",
			"baseRefOid": view["baseRefOid"], "headRefName": pr.Branch, "headRefOid": view["headRefOid"], "isCrossRepository": false,
			"headRepository": e2eJSON{"nameWithOwner": resumeE2ERepo}, "author": e2eJSON{"__typename": "User", "login": slotsE2EViewer}, "mergeable": view["mergeable"],
			"labels": resumeE2EConn(slotsE2ELabels(pr.Labels)...), "reviewRequests": resumeE2EConn(), "latestOpinionatedReviews": resumeE2EConn(),
		}
	case strings.Contains(query, "pullRequest(number:$number)"):
		pr := gh.pr(number)
		if pr == nil {
			return "unexpected", nil
		}
		labels := resumeE2EConn(pr.LabelEvents...)
		labels["filteredCount"] = len(pr.LabelEvents)
		kind, repo["pullRequest"] = "history", e2eJSON{
			"number": pr.Number, "url": slotsE2EURL(pr.Number), "headRefOid": slotsE2EHead(t, dir, pr.Branch),
			"repository": e2eJSON{"nameWithOwner": resumeE2ERepo},
			"comments":   resumeE2EConn(pr.Comments...), "timelineItems": labels,
		}
	default:
		return "unexpected", nil
	}
	return kind, e2eJSON{"data": data}
}

func runSlotsE2EDeveloper(t *testing.T, dir string) {
	t.Helper()
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(os.Stdin)
	if err != nil {
		t.Fatal(err)
	}
	prompt := string(raw)
	var fake slotsE2EGitHub
	readResumeE2EJSON(t, filepath.Join(dir, slotsE2EStateFile), &fake)
	if !fake.Parallel {
		active := filepath.Join(dir, "harness-active")
		if err := os.Mkdir(active, 0o700); err != nil {
			appendResumeE2E(t, filepath.Join(dir, slotsE2ETraceFile), "overlap\n")
			t.Fatalf("concurrent coder: %v", err)
		}
		defer func() { _ = os.Remove(active) }()
	}
	branch := gittest.Git(t, cwd, false, "branch", "--show-current")
	var file string
	hold := false
	status := "success"
	updateSlotsE2E(t, dir, func(gh *slotsE2EGitHub) bool {
		if match := slotsE2EConflictWork.FindStringSubmatch(prompt); match != nil && strings.Contains(prompt, "## Merge conflict repair") {
			number, _ := strconv.Atoi(match[1])
			issue := gh.issue(number)
			if issue == nil || gittest.Git(t, cwd, false, "diff", "--name-only", "--diff-filter=U") != issue.File {
				t.Fatalf("unexpected conflict repair for #%d in %s", number, cwd)
			}
			file = issue.File
			if issue.Resolution == "" {
				status = "failed"
				gh.trace(t, dir, "give up #%d", number)
				return false
			}
			gittest.WriteFile(t, cwd, issue.File, issue.Resolution)
			gh.trace(t, dir, "repair #%d", number)
			return false
		}
		match := slotsE2EIssueHeading.FindStringSubmatch(prompt)
		if match == nil {
			t.Fatalf("unexpected coder prompt:\n%s", prompt)
		}
		number, _ := strconv.Atoi(match[1])
		issue := gh.issue(number)
		if issue == nil || issue.Closed || !strings.HasPrefix(branch, fmt.Sprintf("work/issue-%d-", number)) {
			t.Fatalf("unexpected dispatch of #%d on %s", number, branch)
		}
		gittest.WriteFile(t, cwd, issue.File, issue.Content)
		file = issue.File
		gh.trace(t, dir, "dispatch #%d", number)
		hold = number == 2
		return false
	})
	if hold {
		waitForSlotsE2E(t, "release of the second coder", func() bool { return !testcmd.Exists(filepath.Join(dir, slotsE2EHoldFile)) })
	}
	result := e2eJSON{"status": status, "branch": branch, "prUrl": nil, "summary": "Updated " + file, "files": []string{file}}
	if err := json.NewEncoder(os.Stdout).Encode(e2eJSON{"type": "result", "subtype": "success", "is_error": false, "structured_output": result}); err != nil {
		t.Fatal(err)
	}
}
