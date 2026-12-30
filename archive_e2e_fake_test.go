package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/git/gittest"
	"dumb-factory/internal/testcmd"
)

const (
	featureArchiveE2EFeature   = 7
	featureArchiveE2EChild     = 8
	featureArchiveE2EReleaseID = 1
	featureArchiveE2EPR        = 30
	featureArchiveE2EBranch    = "spec/archive-feature-7"
	featureArchiveE2EChange    = "add-thing"
	featureArchiveE2EURL       = "https://github.com/o/r/pull/30"
	featureArchiveE2EState     = "feature-archive-github.json"
	featureArchiveE2ELabel     = "agent:claude"
	featureArchiveE2EBlock     = "coder-block"
	featureArchiveE2EStarted   = "coder-started"
	featureArchiveE2EFail      = "coder-fail"

	featureArchiveE2EInputTokens  = 1200
	featureArchiveE2EOutputTokens = 300
)

type featureArchiveE2EGitHub struct {
	Created bool
	Labels  []string
}

var (
	featureArchiveE2EDate    = regexp.MustCompile(`\*\*Date:\*\* (\d{4}-\d{2}-\d{2})`)
	featureArchiveE2EChanges = regexp.MustCompile("- `openspec/changes/([a-z0-9-]+)/`")
)

func featureArchiveE2EPulls() string {
	return "repos/o/r/pulls?state=all&base=main&head=" + url.QueryEscape("o:"+featureArchiveE2EBranch) + "&per_page=100&page=1"
}

func featureArchiveE2ERepo() e2eJSON { return e2eJSON{"full_name": resumeE2ERepo} }

func featureArchiveE2EIssue(number int, title, body, state string, labels []string, milestone any) e2eJSON {
	names := make([]e2eJSON, 0, len(labels))
	for _, label := range labels {
		names = append(names, e2eJSON{"name": label})
	}
	issue := e2eJSON{"number": number, "title": title, "body": body, "state": state, "labels": names, "milestone": milestone}
	if state == "closed" {
		issue["state_reason"] = "completed"
	} else {
		issue["state_reason"] = nil
	}
	return issue
}

func featureArchiveE2EFeatureIssue() e2eJSON {
	return featureArchiveE2EIssue(featureArchiveE2EFeature, "[Feature]: Add the thing",
		"Adds the thing.\n\nOpenSpec: `openspec/changes/"+featureArchiveE2EChange+"/`\n", "closed", []string{"type:feature"}, nil)
}

func featureArchiveE2EIssues() []e2eJSON {
	release := e2eJSON{"number": featureArchiveE2EReleaseID, "title": "release/0.0.1"}
	return []e2eJSON{
		featureArchiveE2EFeatureIssue(),
		featureArchiveE2EIssue(featureArchiveE2EChild, "[Task]: Implement the thing", "Part of #7", "closed", []string{"type:task"}, nil),
		featureArchiveE2EIssue(9, "[Feature]: Release work", "OpenSpec: `openspec/changes/release-work/`", "open", []string{"type:feature"}, release),
	}
}

func runFeatureArchiveE2EGitHub(t *testing.T, dir string, args []string) {
	t.Helper()
	path := filepath.Join(dir, featureArchiveE2EState)
	var gh featureArchiveE2EGitHub
	readResumeE2EJSON(t, path, &gh)
	head := gittest.Git(t, filepath.Join(dir, "remote.git"), true, "rev-parse", "--verify", "--quiet", "refs/heads/"+featureArchiveE2EBranch)
	kind, response, missing := gh.serve(args, head)
	appendResumeE2E(t, filepath.Join(dir, "gh-operations"), kind+"\n")
	switch kind {
	case "create", "add-label", "create-label":
		writeResumeE2EJSON(t, path, gh)
	case "unexpected":
		appendResumeE2E(t, filepath.Join(dir, "gh-unexpected"), fmt.Sprintf("%q\n", args))
		os.Exit(1)
	}
	if missing {
		_, _ = fmt.Fprintln(os.Stderr, "gh: Not Found (HTTP 404)")
		os.Exit(1)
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

func (gh *featureArchiveE2EGitHub) serve(args []string, head string) (string, any, bool) {
	command := testcmd.Command{Args: args}
	switch {
	case len(args) > 2 && slices.Equal(args[:2], []string{"api", "graphql"}):
		return gh.graphQL(args[2:])
	case slices.Equal(args, []string{"api", "repos/o/r/issues/7"}):
		return "feature", featureArchiveE2EFeatureIssue(), false
	case slices.Equal(args, []string{"api", "repos/o/r/issues?state=all&sort=created&direction=asc&per_page=100&page=1"}):
		return "issues", featureArchiveE2EIssues(), false
	case slices.Equal(args, []string{"api", "repos/o/r/milestones?state=open&per_page=100&page=1"}):
		return "milestones", []e2eJSON{{
			"number": featureArchiveE2EReleaseID, "title": "release/0.0.1", "description": "", "state": "open",
			"open_issues": 1, "closed_issues": 0,
		}}, false
	case slices.Equal(args, []string{"api", "repos/o/r/issues?state=all&milestone=1&sort=created&direction=asc&per_page=100&page=1"}):
		return "milestone-issues", featureArchiveE2EIssues()[2:], false
	case slices.Equal(args, []string{"api", featureArchiveE2EPulls()}):
		if !gh.Created {
			return "archive-pulls", []e2eJSON{}, false
		}
		return "archive-pulls", []e2eJSON{{
			"number": featureArchiveE2EPR, "html_url": featureArchiveE2EURL, "state": "open", "merged_at": nil,
			"head": e2eJSON{"ref": featureArchiveE2EBranch, "sha": head, "repo": featureArchiveE2ERepo()},
			"base": e2eJSON{"ref": "main", "sha": strings.Repeat("0", 40), "repo": featureArchiveE2ERepo()},
		}}, false
	case slices.Equal(args, []string{"api", "repos/o/r/git/ref/heads/spec/archive-feature-7"}):
		if head == "" {
			return "branch-head", nil, true
		}
		return "branch-head", e2eJSON{"ref": "refs/heads/" + featureArchiveE2EBranch, "object": e2eJSON{"sha": head}}, false
	case len(args) >= 2 && slices.Equal(args[:2], []string{"pr", "create"}):
		if gh.Created || command.Option("--repo") != resumeE2ERepo || command.Option("--head") != featureArchiveE2EBranch ||
			command.Option("--base") != "main" || slices.Contains(args, "--milestone") || slices.Contains(args, "--draft") || head == "" {
			return "unexpected", nil, false
		}
		gh.Created = true
		return "create", featureArchiveE2EURL, false
	case len(args) == 7 && slices.Equal(args[:6], []string{"pr", "view", "30", "--repo", resumeE2ERepo, "--json"}):
		labels := []e2eJSON{}
		for _, label := range gh.Labels {
			labels = append(labels, e2eJSON{"name": label})
		}
		return "snapshot", e2eJSON{
			"number": featureArchiveE2EPR, "url": featureArchiveE2EURL, "state": "OPEN", "mergedAt": "", "closedAt": "",
			"isDraft": false, "isCrossRepository": false, "baseRefName": "main", "headRefName": featureArchiveE2EBranch,
			"headRefOid": head, "headRepository": e2eJSON{"name": "r"}, "headRepositoryOwner": e2eJSON{"login": "o"},
			"mergeable": "MERGEABLE", "mergeStateStatus": "CLEAN", "labels": labels, "milestone": nil,
		}, false
	case slices.Equal(args, []string{"label", "list", "--repo", resumeE2ERepo, "--search", featureArchiveE2ELabel, "--json", "name", "--limit", "1000"}):
		return "label-lookup", []e2eJSON{}, false
	case len(args) >= 3 && slices.Equal(args[:3], []string{"label", "create", featureArchiveE2ELabel}):
		return "create-label", nil, false
	case slices.Equal(args, []string{"pr", "edit", featureArchiveE2EURL, "--repo", resumeE2ERepo, "--add-label", featureArchiveE2ELabel}):
		gh.Labels = append(gh.Labels, featureArchiveE2ELabel)
		return "add-label", nil, false
	}
	return "unexpected", nil, false
}

func (gh *featureArchiveE2EGitHub) graphQL(args []string) (string, any, bool) {
	var query string
	for _, arg := range args {
		if value, ok := strings.CutPrefix(arg, "query="); ok {
			query = value
		}
	}
	switch {
	case strings.Contains(query, "query FeatureArchiveAccess"):
		return "access", e2eJSON{"data": e2eJSON{
			"viewer":     e2eJSON{"login": "maintainer"},
			"repository": e2eJSON{"nameWithOwner": resumeE2ERepo, "visibility": "PUBLIC", "viewerPermission": "WRITE"},
		}}, false
	case strings.Contains(query, "subIssues(") && slices.Contains(args, "number=7"):
		return "sub-issues", e2eJSON{"data": e2eJSON{"repository": e2eJSON{"issue": e2eJSON{"subIssues": e2eJSON{
			"pageInfo": e2eJSON{"hasNextPage": false, "endCursor": nil},
			"nodes":    []e2eJSON{{"number": featureArchiveE2EChild, "state": "CLOSED", "repository": e2eJSON{"nameWithOwner": resumeE2ERepo}}},
		}}}}}, false
	}
	return "unexpected", nil, false
}

func runFeatureArchiveE2ECoder(t *testing.T, dir string) {
	t.Helper()
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	prompt, err := io.ReadAll(os.Stdin)
	if err != nil {
		t.Fatal(err)
	}
	appendResumeE2E(t, filepath.Join(dir, "coder-calls"), "feature-archive\n")
	writeCLIFile(t, dir, "coder-prompt.md", string(prompt), 0o600)
	if _, err := os.Stat(filepath.Join(dir, featureArchiveE2EBlock)); err == nil {
		writeCLIFile(t, dir, featureArchiveE2EStarted, "", 0o600)
		time.Sleep(time.Minute)
		os.Exit(1)
	}
	if _, err := os.Stat(filepath.Join(dir, featureArchiveE2EFail)); err == nil {
		_, _ = fmt.Fprintln(os.Stderr, "fake archiver failed")
		os.Exit(1)
	}
	date := featureArchiveE2EDate.FindStringSubmatch(string(prompt))
	if date == nil {
		t.Fatalf("prompt has no archive date:\n%s", prompt)
	}
	var files []string
	for _, match := range featureArchiveE2EChanges.FindAllStringSubmatch(string(prompt), -1) {
		from := filepath.ToSlash(filepath.Join("openspec", "changes", match[1], "proposal.md"))
		to := filepath.ToSlash(filepath.Join("openspec", "changes", "archive", date[1]+"-"+match[1], "proposal.md"))
		if err := os.MkdirAll(filepath.Dir(filepath.Join(cwd, to)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(filepath.Join(cwd, from), filepath.Join(cwd, to)); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(filepath.Dir(filepath.Join(cwd, from))); err != nil {
			t.Fatal(err)
		}
		files = append(files, from, to)
	}
	result := e2eJSON{
		"status": "success", "branch": featureArchiveE2EBranch, "prUrl": nil, "files": files,
		"prTitle": "spec: archive add-thing for Feature #7", "prBody": "Archives the OpenSpec change of Feature #7.",
		"summary": "Archived the completed Feature changes.",
	}
	envelope := e2eJSON{
		"type": "result", "subtype": "success", "is_error": false, "structured_output": result, "num_turns": 2,
		"usage":          e2eJSON{"input_tokens": featureArchiveE2EInputTokens, "output_tokens": featureArchiveE2EOutputTokens},
		"total_cost_usd": 0.25,
	}
	if err := json.NewEncoder(os.Stdout).Encode(envelope); err != nil {
		t.Fatal(err)
	}
}
