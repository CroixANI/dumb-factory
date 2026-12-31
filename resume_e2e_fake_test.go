package main

import (
	"encoding/json"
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
	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
	"dumb-factory/internal/testcmd"
)

const (
	resumeE2ERepo   = "o/r"
	resumeE2EURL    = "https://github.com/o/r/pull/116"
	resumeE2EBranch = "feat/issue-97-recovery"
	resumeE2EHold   = "needs-human-review"
	resumeE2EEnv    = "DF_RESUME_E2E"

	resumeE2ESuggestions = "review-suggestions-only"
	resumeE2EBlockedList = "block-open-pr-list"

	resumeE2EApproval = "All five findings are resolved."
)

type e2eJSON = map[string]any

type resumeE2EGitHub struct {
	Branch   string
	Labels   []string
	Comments []e2eJSON
	Timeline []e2eJSON
	Draft    bool
	Merged   bool
	Issues   []int
}

const (
	resumeE2EDependent   = 98
	resumeE2EIndependent = 99
)

var resumeE2EIssueHeading = regexp.MustCompile(`## GitHub Issue #(98|99)\b`)

type resumeE2EHarnessCall struct {
	Dir, Head, Branch, Prompt string
	Record                    store.ReviewRecord
}

func TestResumeE2EExecutable(t *testing.T) {
	dir := os.Getenv(resumeE2EEnv)
	if dir == "" {
		t.Skip("executable fixture only")
	}
	at := slices.Index(os.Args, "--")
	if at < 0 || at+1 == len(os.Args) {
		t.Fatal("missing fixture command")
	}
	args := os.Args[at+2:]
	switch role := os.Args[at+1]; role {
	case "gh":
		var gh resumeE2EGitHub
		readResumeE2EJSON(t, filepath.Join(dir, "github.json"), &gh)
		head := ""
		if gh.Branch != "" {
			head = gittest.Git(t, filepath.Join(dir, "remote.git"), false, "rev-parse", "refs/heads/"+gh.Branch)
		}
		response := gh.run(t, dir, head, args)
		if response != nil {
			if err := json.NewEncoder(os.Stdout).Encode(response); err != nil {
				t.Fatal(err)
			}
		}
	case "acp":
		runACPE2ECoder(t, dir, args)
	case "slots-gh":
		runSlotsE2EGitHub(t, dir, args)
	case "slots-developer":
		runSlotsE2EDeveloper(t, dir)
	case "feature-archive-gh":
		runFeatureArchiveE2EGitHub(t, dir, args)
	case "feature-archive-coder":
		runFeatureArchiveE2ECoder(t, dir)
	case "repository-command":
		appendResumeE2E(t, filepath.Join(dir, "repository-commands"), strings.Join(args, " ")+"\n")
	case "developer", "reviewer", "issue-reviewer":
		runResumeE2EHarness(t, dir, role, args)
	default:
		t.Fatalf("unexpected fixture command %q", role)
	}
	os.Exit(0)
}

func resumeE2EActor() e2eJSON { return e2eJSON{"__typename": "User", "login": "factory-bot"} }

func resumeE2EComment(id, body string, at time.Time) e2eJSON {
	return e2eJSON{"__typename": "IssueComment", "id": id, "body": body, "author": resumeE2EActor(), "createdAt": at, "lastEditedAt": nil}
}

func resumeE2EEvent(id, kind, label string, at time.Time) e2eJSON {
	return e2eJSON{"id": id, "__typename": kind, "label": e2eJSON{"name": label}, "actor": resumeE2EActor(), "createdAt": at}
}

func resumeE2EConn(nodes ...e2eJSON) e2eJSON {
	if nodes == nil {
		nodes = []e2eJSON{}
	}
	return e2eJSON{"totalCount": len(nodes), "pageInfo": e2eJSON{"hasNextPage": false}, "nodes": nodes}
}

func (gh *resumeE2EGitHub) run(t *testing.T, dir, head string, args []string) any {
	t.Helper()
	labels := make([]e2eJSON, 0, len(gh.Labels))
	for _, label := range gh.Labels {
		labels = append(labels, e2eJSON{"name": label})
	}
	issue := e2eJSON{"number": 97, "state": "OPEN", "title": "Recover the original issue", "body": "Original issue body"}
	state, mergedAt := "OPEN", any(nil)
	if gh.Merged {
		issue["state"], state, mergedAt = "CLOSED", "MERGED", "2000-01-01T12:00:00Z"
	}
	open := []e2eJSON{}
	if !gh.Merged {
		open = append(open, issue)
	}
	others := map[string]e2eJSON{}
	for _, number := range gh.Issues {
		other := e2eJSON{"number": number, "state": "OPEN", "title": "Continue separately", "body": "Independent work"}
		if number == resumeE2EDependent {
			other["title"], other["body"] = "Continue after recovery", "Blocked by #97"
		}
		open = append(open, other)
		others[strconv.Itoa(number)] = other
	}
	repo := e2eJSON{"nameWithOwner": resumeE2ERepo}
	claim := e2eJSON{"number": 116, "url": resumeE2EURL, "body": "Closes #97", "headRefName": gh.Branch,
		"headRefOid": head, "closingIssuesReferences": resumeE2EConn(e2eJSON{"number": 97, "repository": repo}),
		"title": "Recover the original issue", "baseRefName": "main", "baseRefOid": strings.Repeat("b", 40), "updatedAt": "2000-01-01T12:00:00Z",
		"isDraft": gh.Draft, "isCrossRepository": false, "viewerDidAuthor": true, "mergeable": "MERGEABLE",
		"labels": resumeE2EConn(labels...)}
	pr := e2eJSON{
		"number": 116, "url": resumeE2EURL, "state": state, "mergedAt": mergedAt, "isDraft": gh.Draft, "baseRefName": "main",
		"headRefName": gh.Branch, "headRefOid": head, "isCrossRepository": false, "headRepository": repo,
		"author": resumeE2EActor(), "mergeable": "MERGEABLE", "labels": resumeE2EConn(labels...),
		"reviewRequests": resumeE2EConn(), "latestOpinionatedReviews": resumeE2EConn(), "repository": repo,
	}
	labelEvents := gh.Timeline
	if !gh.Draft && len(gh.Timeline) > 0 {
		labelEvents = gh.Timeline[:len(gh.Timeline)-1]
	}
	kind := ""
	var response any
	switch {
	case len(args) >= 2 && slices.Equal(args[:2], []string{"pr", "create"}):
		options := testcmd.Command{Args: args}
		branch := options.Option("--head")
		if gh.Branch != "" || !strings.HasPrefix(branch, "work/issue-97-") || options.Option("--base") != "main" ||
			options.Option("--repo") != resumeE2ERepo || !slices.Contains(args, "--draft") || !strings.Contains(options.Option("--body"), "Closes #97") {
			kind = "unexpected"
			break
		}
		kind, gh.Branch, gh.Draft = "create", branch, true
		fmt.Println(resumeE2EURL)
	case slices.Equal(args, []string{"label", "list", "--repo", resumeE2ERepo, "--search", "agent:antigravity", "--json", "name", "--limit", "1000"}):
		kind, response = "label-lookup", []e2eJSON{{"name": "agent:antigravity"}}
	case slices.Equal(args, []string{"pr", "edit", resumeE2EURL, "--repo", resumeE2ERepo, "--add-label", "agent:antigravity"}):
		kind = "add-label"
		gh.Labels = append(gh.Labels, "agent:antigravity")
		gh.Timeline = append(gh.Timeline, resumeE2EEvent("LE_attribution", "LabeledEvent", "agent:antigravity", time.Now().UTC().Truncate(time.Second)))
	case slices.Equal(args, []string{"label", "list", "--repo", resumeE2ERepo, "--search", slotsE2EStopped, "--json", "name", "--limit", "1000"}):
		kind, response = "label-lookup", []e2eJSON{{"name": slotsE2EStopped}}
	case slices.Equal(args, []string{"pr", "edit", resumeE2EURL, "--repo", resumeE2ERepo, "--add-label", slotsE2EStopped}):
		kind = "add-label"
		gh.Labels = append(gh.Labels, slotsE2EStopped)
		gh.Timeline = append(gh.Timeline, resumeE2EEvent("LE_stopped", "LabeledEvent", slotsE2EStopped, time.Now().UTC().Truncate(time.Second)))
	case len(args) == 7 && slices.Equal(args[:6], []string{"pr", "view", "116", "--repo", resumeE2ERepo, "--json"}):
		kind = "snapshot"
		pr["labels"] = labels
		pr["headRepository"], pr["headRepositoryOwner"] = e2eJSON{"name": "r"}, e2eJSON{"login": "o"}
		response = pr
	case len(args) == 7 && slices.Equal(args[:6], []string{"issue", "view", "97", "--repo", resumeE2ERepo, "--json"}):
		kind, response = "issue", issue
	case len(args) == 7 && slices.Equal(args[:2], []string{"issue", "view"}) && others[args[2]] != nil && slices.Equal(args[3:6], []string{"--repo", resumeE2ERepo, "--json"}):
		kind, response = "other-issue", others[args[2]]
	case slices.Equal(args, []string{"api", "repos/o/r/actions/runs?event=pull_request&head_sha=" + head + "&per_page=100"}):
		kind, response = "actions", e2eJSON{"total_count": 0, "workflow_runs": []e2eJSON{}}
	case slices.Equal(args, []string{"api", "repos/o/r/issues?state=open&sort=created&direction=asc&per_page=100&page=1"}):
		kind, response = "discovery", open
	case slices.Equal(args, []string{"api", "repos/o/r/pulls?state=open&per_page=100&page=1"}):
		kind = "open-pulls"
		if gh.Branch == "" || gh.Merged {
			response = []e2eJSON{}
			break
		}
		response = []e2eJSON{{
			"number": 116, "html_url": resumeE2EURL, "draft": gh.Draft, "labels": labels, "base": e2eJSON{"ref": "main"},
			"head": e2eJSON{"ref": gh.Branch, "sha": head, "repo": e2eJSON{"full_name": resumeE2ERepo}},
		}}
	case len(args) > 2 && slices.Equal(args[:2], []string{"api", "graphql"}):
		target := issue
		for number, other := range others {
			if slices.Contains(args, "number="+number) {
				target = other
			}
		}
		kind, response = gh.graphQL(t, dir, args[2:], pr, claim, target, labelEvents)
	case len(args) == 7 && slices.Equal(args[:6], []string{"pr", "comment", resumeE2EURL, "--repo", resumeE2ERepo, "--body"}):
		kind = "comment"
		gh.Comments = append(gh.Comments, resumeE2EComment(fmt.Sprintf("IC_review_%d", len(gh.Comments)+1), args[6], time.Now().UTC().Truncate(time.Second)))
	case slices.Equal(args, []string{"api", "--hostname", "github.com", "--method", "DELETE", "repos/o/r/issues/116/labels/" + resumeE2EHold}):
		kind = "remove-hold"
		gh.Labels = slices.DeleteFunc(gh.Labels, func(label string) bool { return label == resumeE2EHold })
		gh.Timeline = append(gh.Timeline, resumeE2EEvent("LE_removed", "UnlabeledEvent", resumeE2EHold, time.Now().UTC().Truncate(time.Second)))
	case slices.Equal(args, []string{"pr", "ready", resumeE2EURL, "--repo", resumeE2ERepo}):
		kind = "ready"
		gh.Draft = false
		gh.Timeline = append(gh.Timeline, resumeE2EEvent("RE_ready", "ReadyForReviewEvent", "", time.Now().UTC().Truncate(time.Second)))
	default:
		kind, response = releaseE2EResponse(args)
	}
	appendResumeE2E(t, filepath.Join(dir, "gh-operations"), kind+"\n")
	switch kind {
	case "create", "add-label", "comment", "remove-hold", "ready":
		writeResumeE2EJSON(t, filepath.Join(dir, "github.json"), gh)
		if kind == "ready" {
			gate := filepath.Join(dir, "hold-ready-response")
			waitForResumeE2E(t, "release of Ready response", func() bool {
				_, err := os.Stat(gate)
				return os.IsNotExist(err)
			})
		}
	case "unexpected":
		t.Fatalf("unexpected gh arguments: %q", args)
	}
	return response
}

func releaseE2EResponse(args []string) (string, any) {
	switch {
	case slices.Equal(args, []string{"api", "repos/o/r/releases?per_page=100&page=1"}):
		return "releases", []e2eJSON{}
	case slices.Equal(args, []string{"api", "repos/o/r/actions/workflows/release.yml/runs?per_page=100&page=1"}):
		return "publication-runs", e2eJSON{"total_count": 0, "workflow_runs": []e2eJSON{}}
	case slices.Equal(args, []string{"api", "repos/o/r/milestones?state=all&per_page=100&page=1"}):
		return "release-milestones", []e2eJSON{}
	case slices.Equal(args, []string{"api", "repos/o/r/rules/branches/main?per_page=100&page=1"}):
		return "main-rules", []e2eJSON{}
	case slices.Equal(args, []string{"api", "repos/o/r/branches/main/protection/required_status_checks"}):
		return "main-protection", e2eJSON{"strict": false}
	}
	return "unexpected", nil
}

var resumeE2EClosingIDs = regexp.MustCompile(`nodes\(ids: \[(.*?)\]\)`)

func (gh *resumeE2EGitHub) graphQL(t *testing.T, dir string, args []string, pr, claim, issue e2eJSON, labels []e2eJSON) (string, any) {
	t.Helper()
	var query string
	for _, arg := range args {
		if value, ok := strings.CutPrefix(arg, "query="); ok {
			query = value
		}
	}
	flat := strings.Join(strings.Fields(query), "")
	repo := e2eJSON{"nameWithOwner": resumeE2ERepo}
	data := e2eJSON{"viewer": resumeE2EActor(), "repository": repo}
	kind := ""
	if gate := filepath.Join(dir, resumeE2EBlockedList); strings.Contains(query, "viewerDidAuthor") && testcmd.Exists(gate) {
		appendResumeE2E(t, gate+"-waiting", "read\n")
		time.Sleep(time.Minute)
	}
	switch {
	case strings.Contains(query, "query Launch"):
		kind, repo["visibility"] = "access", "PRIVATE"
	case strings.Contains(query, "pullRequests(states: OPEN"):
		kind, repo["pullRequests"] = "claim", resumeE2EConn()
		if gh.Branch != "" && !gh.Merged {
			repo["pullRequests"] = resumeE2EConn(claim)
		}
	case strings.Contains(query, "REOPENED_EVENT") && slices.Contains(args, fmt.Sprintf("number=%v", issue["number"])):
		issue["timelineItems"] = e2eJSON{"totalCount": 0}
		kind, repo["issue"] = "dispatch-issue", issue
	case strings.Contains(query, "blockedBy"):
		issue["blockedBy"] = resumeE2EConn()
		kind, repo["issue"] = "blockers", issue
	case strings.Contains(query, "issue(number: $number)") && slices.Contains(args, fmt.Sprintf("number=%v", issue["number"])):
		issue["repository"] = e2eJSON{"nameWithOwner": resumeE2ERepo}
		kind, repo["issue"] = "claim-issue", issue
	case strings.Contains(query, "comments(last: 1)"):
		kind = "closing"
		pr["comments"] = resumeE2EConn(lastE2E(gh.Comments)...)
		pr["comments"].(e2eJSON)["totalCount"] = len(gh.Comments)
		pr["timelineItems"] = e2eJSON{"filteredCount": len(labels), "nodes": lastE2E(labels)}
		if strings.Contains(query, "promotionEvents:") {
			kind, pr["promotionEvents"] = "promotion-closing", resumeE2EConn(gh.Timeline...)
			if !gh.Draft {
				kind = "ready-readback"
			}
		}
		if match := resumeE2EClosingIDs.FindStringSubmatch(query); match != nil {
			nodes := []e2eJSON{}
			for _, quoted := range strings.Split(match[1], ", ") {
				id, err := strconv.Unquote(quoted)
				if err != nil {
					t.Fatal(err)
				}
				index := slices.IndexFunc(gh.Comments, func(comment e2eJSON) bool { return comment["id"] == id })
				if index < 0 {
					t.Fatalf("unknown closing comment %q", id)
				}
				nodes = append(nodes, gh.Comments[index])
			}
			data["nodes"] = nodes
		}
	case strings.Contains(query, "latestOpinionatedReviews"):
		kind = "eligibility"
	case strings.Contains(flat, "comments(first:100"):
		kind, pr["comments"] = "history", resumeE2EConn(gh.Comments...)
	case strings.Contains(flat, "timelineItems(itemTypes:[LABELED_EVENT,UNLABELED_EVENT],first:100"):
		kind = "history-labels"
		timeline := resumeE2EConn(labels...)
		timeline["filteredCount"] = len(labels)
		pr["timelineItems"] = timeline
	case strings.Contains(flat, "comments(first:1)"):
		kind = "history-final"
		pr["comments"] = e2eJSON{"totalCount": len(gh.Comments)}
		pr["timelineItems"] = e2eJSON{"filteredCount": len(labels)}
	default:
		return "unexpected", nil
	}
	repo["pullRequest"] = pr
	if strings.Contains(query, "pullRequest(number:") && !slices.Contains(args, "number=116") {
		t.Fatalf("unexpected PR number: %q", args)
	}
	return kind, e2eJSON{"data": data}
}

func lastE2E(nodes []e2eJSON) []e2eJSON {
	if len(nodes) == 0 {
		return []e2eJSON{}
	}
	return nodes[len(nodes)-1:]
}

func runResumeE2EHarness(t *testing.T, dir, role string, args []string) {
	t.Helper()
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	prompt, err := io.ReadAll(os.Stdin)
	if err != nil {
		t.Fatal(err)
	}
	call := resumeE2EHarnessCall{
		Dir: cwd, Prompt: string(prompt),
		Head:   gittest.Git(t, cwd, false, "rev-parse", "HEAD"),
		Branch: gittest.Git(t, cwd, false, "branch", "--show-current"),
	}
	if match := resumeE2EIssueHeading.FindStringSubmatch(call.Prompt); role == "developer" && match != nil {
		appendResumeE2E(t, filepath.Join(dir, "harness-calls"), "developer #"+match[1]+"\n")
		result := e2eJSON{"status": "failed", "branch": call.Branch, "prUrl": nil, "summary": "Stopped before publication", "files": []string{}}
		if err := json.NewEncoder(os.Stdout).Encode(e2eJSON{"type": "result", "subtype": "success", "is_error": false, "structured_output": result}); err != nil {
			t.Fatal(err)
		}
		return
	}
	if role == "reviewer" {
		fmt.Println(claudeRateLimitEvent)
	}
	readResumeE2EJSON(t, resumeE2ERecordPath(dir), &call.Record)
	appendResumeE2E(t, filepath.Join(dir, "harness-calls"), role+"\n")
	writeResumeE2EJSON(t, filepath.Join(dir, role+".json"), call)
	var result e2eJSON
	if role == "developer" {
		waitForResumeE2E(t, "release of Developer", func() bool {
			_, err := os.Stat(filepath.Join(dir, "release-fix"))
			return err == nil
		})
		gittest.WriteFile(t, cwd, "resume-fix.txt", "The five review findings were addressed.\n")
		result = e2eJSON{"status": "success", "branch": resumeE2EBranch, "prUrl": nil, "summary": "Fixed", "files": []string{"resume-fix.txt"}}
	} else {
		if i := slices.Index(args, "--allowedTools"); i == -1 || i+1 == len(args) || args[i+1] != runner.ReadOnlyReviewerTools {
			t.Fatalf("reviewer missing read-only permission mode: %q", args)
		}
		result = e2eJSON{"verdict": "approve", "summary": resumeE2EApproval, "comments": []e2eJSON{}}
		if testcmd.Exists(filepath.Join(dir, resumeE2ESuggestions)) {
			result = e2eJSON{"verdict": "request_changes", "summary": "One idea.", "comments": []e2eJSON{
				{"file": "implementation.txt", "line": 1, "severity": "suggestion", "comment": "Consider a longer text."},
			}}
		}
		if role == "issue-reviewer" {
			result = acpE2EReview(t, dir, call, args)
		}
	}
	if err := json.NewEncoder(os.Stdout).Encode(e2eJSON{"type": "result", "subtype": "success", "is_error": false, "structured_output": result}); err != nil {
		t.Fatal(err)
	}
}

func readResumeE2EJSON(t *testing.T, path string, value any) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, value); err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}
}

func writeResumeE2EJSON(t *testing.T, path string, value any) {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.WriteFileAtomic(path, data); err != nil {
		t.Fatal(err)
	}
}

func appendResumeE2E(t *testing.T, path, text string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, err = fmt.Fprint(f, text)
	closeErr := f.Close()
	if err != nil || closeErr != nil {
		t.Fatalf("append %s: %v, close: %v", path, err, closeErr)
	}
}
