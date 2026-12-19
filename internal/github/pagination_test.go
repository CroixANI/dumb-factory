package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

// routeGH returns a Client whose gh runner is route and records every call.
func routeGH(t *testing.T, route func(args []string) (string, error)) (*Client, *[][]string) {
	t.Helper()
	var calls [][]string
	return NewClient(func(_ context.Context, args ...string) (string, error) {
		calls = append(calls, append([]string(nil), args...))
		return route(args)
	}), &calls
}

// argValue returns the value of a "name=value" gh field argument, or "".
func argValue(args []string, name string) string {
	for _, a := range args {
		if v, ok := strings.CutPrefix(a, name+"="); ok {
			return v
		}
	}
	return ""
}

// restQuery parses the query string of a REST path argument.
func restQuery(t *testing.T, path string) url.Values {
	t.Helper()
	_, q, _ := strings.Cut(path, "?")
	v, err := url.ParseQuery(q)
	if err != nil {
		t.Fatalf("parse %q: %v", path, err)
	}
	return v
}

// restPage returns the JSON page of items requested by a REST path argument.
func restPage(t *testing.T, path string, items []any) string {
	t.Helper()
	q := restQuery(t, path)
	if q.Get("per_page") != "100" {
		t.Errorf("per_page = %q in %s", q.Get("per_page"), path)
	}
	page, err := strconv.Atoi(q.Get("page"))
	if err != nil || page < 1 {
		t.Fatalf("bad page in %s", path)
	}
	start := (page - 1) * restPerPage
	end := start + restPerPage
	if start > len(items) {
		start = len(items)
	}
	if end > len(items) {
		end = len(items)
	}
	raw, err := json.Marshal(items[start:end])
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// restIssueItem builds a REST issue item.
func restIssueItem(n int, state, body string) map[string]any {
	return map[string]any{
		"number": n, "title": "t" + strconv.Itoa(n), "body": body,
		"state": state, "labels": []any{}, "milestone": nil,
	}
}

// connPage renders a GraphQL connection page of issue nodes.
func connPage(next string, nodes ...string) string {
	info := `{"hasNextPage":false,"endCursor":null}`
	if next != "" {
		info = fmt.Sprintf(`{"hasNextPage":true,"endCursor":%q}`, next)
	}
	return fmt.Sprintf(`{"pageInfo":%s,"nodes":[%s]}`, info, strings.Join(nodes, ","))
}

// node renders a GraphQL issue node.
func node(repo string, n int, state string) string {
	return fmt.Sprintf(`{"number":%d,"state":%q,"repository":{"nameWithOwner":%q}}`, n, state, repo)
}

func TestRestListFollowsPages(t *testing.T) {
	var items []any
	for n := 250; n >= 1; n-- {
		items = append(items, restIssueItem(n, "open", ""))
	}
	gh, calls := routeGH(t, func(args []string) (string, error) { return restPage(t, args[1], items), nil })

	got, err := gh.ListAllIssues(context.Background(), "o", "r")
	if err != nil {
		t.Fatalf("ListAllIssues: %v", err)
	}
	if len(got) != 250 {
		t.Fatalf("got %d issues, want 250", len(got))
	}
	for i, issue := range got {
		if issue.Number != i+1 {
			t.Fatalf("issue at index %d = #%d, want #%d", i, issue.Number, i+1)
		}
	}
	if got[0].State != "OPEN" {
		t.Errorf("state = %q, want upper-case OPEN", got[0].State)
	}
	if len(*calls) != 3 {
		t.Fatalf("calls = %d, want 3 pages", len(*calls))
	}
	for i, c := range *calls {
		q := restQuery(t, c[1])
		if q.Get("page") != strconv.Itoa(i+1) || q.Get("state") != "all" || !strings.HasPrefix(c[1], "repos/o/r/issues?") {
			t.Errorf("call %d = %v", i, c)
		}
	}
}

func TestRestListExactMultipleStopsOnEmptyPage(t *testing.T) {
	var items []any
	for n := 1; n <= 200; n++ {
		items = append(items, restIssueItem(n, "closed", ""))
	}
	gh, calls := routeGH(t, func(args []string) (string, error) { return restPage(t, args[1], items), nil })
	got, err := gh.ListAllIssues(context.Background(), "o", "r")
	if err != nil || len(got) != 200 {
		t.Fatalf("got %d, %v; want 200 issues", len(got), err)
	}
	if len(*calls) != 3 {
		t.Errorf("calls = %d, want 3 (third page empty)", len(*calls))
	}
}

func TestRestListLatePageFailureFailsListing(t *testing.T) {
	var items []any
	for n := 1; n <= 150; n++ {
		items = append(items, restIssueItem(n, "open", ""))
	}
	gh, _ := routeGH(t, func(args []string) (string, error) {
		if restQuery(t, args[1]).Get("page") == "2" {
			return "", errors.New("HTTP 502: Bad Gateway")
		}
		return restPage(t, args[1], items), nil
	})
	got, err := gh.ListAllIssues(context.Background(), "o", "r")
	if err == nil || !strings.Contains(err.Error(), "502") || got != nil {
		t.Fatalf("got %d issues, err %v; want failure without partial data", len(got), err)
	}
}

func TestRestListRejectsIncompletePages(t *testing.T) {
	items := make([]any, restPerPage)
	for i := range items {
		items[i] = restIssueItem(i+1, "open", "")
	}
	for name, out := range map[string]string{
		"blank": "", "whitespace": " \n\t", "null": " null\n", "malformed": "[", "object": "{}",
	} {
		for _, badPage := range []int{1, 2} {
			t.Run(fmt.Sprintf("%s/page_%d", name, badPage), func(t *testing.T) {
				gh, calls := routeGH(t, func(args []string) (string, error) {
					if restQuery(t, args[1]).Get("page") == strconv.Itoa(badPage) {
						return out, nil
					}
					return restPage(t, args[1], items), nil
				})
				got, err := gh.ListAllIssues(context.Background(), "o", "r")
				if got != nil || !errors.Is(err, ErrIncomplete) {
					t.Errorf("got %d issues, %v; want ErrIncomplete without issues", len(got), err)
				}
				if len(*calls) != badPage {
					t.Errorf("got %d calls, want %d", len(*calls), badPage)
				}
			})
		}
	}
}

func TestRestListPageCapIsIncomplete(t *testing.T) {
	full := make([]any, restPerPage)
	for i := range full {
		full[i] = restIssueItem(i+1, "open", "")
	}
	raw, _ := json.Marshal(full)
	gh, calls := routeGH(t, func([]string) (string, error) { return string(raw), nil })
	_, err := gh.ListAllIssues(context.Background(), "o", "r")
	if !errors.Is(err, ErrIncomplete) {
		t.Fatalf("err = %v, want ErrIncomplete", err)
	}
	if len(*calls) != maxPages {
		t.Errorf("calls = %d, want %d", len(*calls), maxPages)
	}
}

func TestRestListStopsOnCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	full := make([]any, restPerPage)
	for i := range full {
		full[i] = restIssueItem(i+1, "open", "")
	}
	raw, _ := json.Marshal(full)
	gh, calls := routeGH(t, func([]string) (string, error) { cancel(); return string(raw), nil })
	if _, err := gh.ListAllIssues(ctx, "o", "r"); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if len(*calls) != 1 {
		t.Errorf("calls = %d, want 1", len(*calls))
	}
}

func TestListRepoIssuesSkipsPullRequests(t *testing.T) {
	gh, _ := routeGH(t, func([]string) (string, error) {
		return `[
		  {"number": 3, "state": "open", "body": null, "labels": [{"name": "bug"}], "milestone": {"title": "release/0.0.5"}},
		  {"number": 2, "state": "open", "pull_request": {"url": "x"}},
		  {"number": 1, "state": "closed", "pull_request": null}
		]`, nil
	})
	got, err := gh.ListAllIssues(context.Background(), "o", "r")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(issueNumbers(got), []int{1, 3}) {
		t.Fatalf("got %v, want [1 3]", issueNumbers(got))
	}
	if got[0].State != "CLOSED" || !got[1].HasLabel("bug") || got[1].MilestoneTitle() != "release/0.0.5" {
		t.Errorf("unexpected decoded issues %+v", got)
	}
}

func TestListIssuesByMilestoneUsesNumber(t *testing.T) {
	gh, calls := routeGH(t, func([]string) (string, error) {
		return `[{"number": 4, "state": "open"}, {"number": 2, "state": "closed"}, {"number": 3, "state": "open"}]`, nil
	})
	got, err := gh.ListIssuesByMilestone(context.Background(), "o", "r", 7)
	if err != nil {
		t.Fatal(err)
	}
	if nums := issueNumbers(got); !reflect.DeepEqual(nums, []int{2, 3, 4}) {
		t.Errorf("issue numbers = %v, want [2 3 4]", nums)
	}
	if len(*calls) != 1 {
		t.Fatalf("calls = %d, want 1", len(*calls))
	}
	q := restQuery(t, (*calls)[0][1])
	if q.Get("milestone") != "7" || q.Get("state") != "all" {
		t.Errorf("query = %v", q)
	}
}

func TestListOpenReleaseMilestonesPaginates(t *testing.T) {
	var items []any
	for n := 1; n <= 100; n++ {
		items = append(items, map[string]any{"number": n, "title": "sprint-" + strconv.Itoa(n), "state": "open"})
	}
	items = append(items,
		map[string]any{"number": 105, "title": "release/0.0.5", "state": "open", "open_issues": 0, "closed_issues": 3},
		map[string]any{"number": 101, "title": "release/0.0.4", "description": "see openspec/changes/foo", "state": "open"},
	)
	gh, calls := routeGH(t, func(args []string) (string, error) {
		if !strings.HasPrefix(args[1], "repos/o/r/milestones?state=open&") {
			t.Errorf("unexpected call %v", args)
		}
		return restPage(t, args[1], items), nil
	})
	got, err := gh.ListOpenReleaseMilestones(context.Background(), "o", "r")
	if err != nil {
		t.Fatal(err)
	}
	want := []MilestoneInfo{
		{Number: 101, Title: "release/0.0.4", Description: "see openspec/changes/foo", State: "open"},
		{Number: 105, Title: "release/0.0.5", State: "open", ClosedIssues: 3},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
	if len(*calls) != 2 {
		t.Errorf("calls = %d, want 2", len(*calls))
	}

	gh, _ = routeGH(t, func([]string) (string, error) { return "", errors.New("boom") })
	if _, err := gh.ListOpenReleaseMilestones(context.Background(), "o", "r"); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Errorf("expected wrapped error, got %v", err)
	}
	gh, _ = routeGH(t, func([]string) (string, error) { return "[]", nil })
	if got, err := gh.ListOpenReleaseMilestones(context.Background(), "o", "r"); err != nil || got != nil {
		t.Errorf("empty = %v, %v", got, err)
	}
}

func TestFindOpenArchivePRFollowsPages(t *testing.T) {
	var items []any
	for n := 1; n < restPerPage; n++ {
		pr := archivePRFixture(n)
		pr["head"] = map[string]any{"ref": "other"}
		items = append(items, pr)
	}
	foreign := archivePRFixture(100)
	foreign["head"] = map[string]any{
		"ref": "spec/archive-milestone-3", "repo": map[string]any{"full_name": "O/R-fork"},
	}
	items = append(items, foreign, archivePRFixture(101))

	t.Run("reuse on later page", func(t *testing.T) {
		gh, calls := routeGH(t, func(args []string) (string, error) { return restPage(t, args[1], items), nil })
		got, err := gh.FindOpenArchivePR(context.Background(), "o", "r", 3)
		if err != nil || got.URL != "https://github.com/O/R/pull/101" {
			t.Fatalf("got %+v, %v; want late-page https://github.com/O/R/pull/101", got, err)
		}
		if len(*calls) != 2 {
			t.Fatalf("got %d calls, want 2", len(*calls))
		}
		q := restQuery(t, (*calls)[0][1])
		if q.Get("head") != "o:spec/archive-milestone-3" || q.Get("state") != "open" || !strings.HasPrefix((*calls)[0][1], "repos/o/r/pulls?") {
			t.Errorf("query = %v", (*calls)[0])
		}
	})

	// A valid first-page candidate cannot hide an ambiguous or incomplete result.
	items[0] = archivePRFixture(1)
	t.Run("ambiguous across pages despite incomplete candidate", func(t *testing.T) {
		original := items[1]
		incomplete := archivePRFixture(2)
		incomplete["head"] = map[string]any{"ref": "spec/archive-milestone-3"}
		items[1] = incomplete
		t.Cleanup(func() { items[1] = original })
		gh, _ := routeGH(t, func(args []string) (string, error) { return restPage(t, args[1], items), nil })
		if got, err := gh.FindOpenArchivePR(context.Background(), "o", "r", 3); got != (ArchivePR{}) || !errors.Is(err, ErrArchivePRIdentity) {
			t.Errorf("got %+v, %v; want identity conflict", got, err)
		}
	})
	t.Run("later page failure", func(t *testing.T) {
		failed := errors.New("page failed")
		gh, _ := routeGH(t, func(args []string) (string, error) {
			if restQuery(t, args[1]).Get("page") == "2" {
				return "", failed
			}
			return restPage(t, args[1], items), nil
		})
		if got, err := gh.FindOpenArchivePR(context.Background(), "o", "r", 3); got != (ArchivePR{}) || !errors.Is(err, failed) {
			t.Errorf("got %+v, %v; want wrapped page failure", got, err)
		}
	})
	t.Run("unverifiable match after verified match", func(t *testing.T) {
		unverified := archivePRFixture(101)
		delete(unverified, "milestone")
		items[restPerPage] = unverified
		gh, _ := routeGH(t, func(args []string) (string, error) { return restPage(t, args[1], items), nil })
		if got, err := gh.FindOpenArchivePR(context.Background(), "o", "r", 3); got != (ArchivePR{}) || !errors.Is(err, ErrIncomplete) {
			t.Errorf("got %+v, %v; want incomplete result", got, err)
		}
	})
	t.Run("empty listing", func(t *testing.T) {
		gh, _ := stubGH(t, "[]", nil)
		if got, err := gh.FindOpenArchivePR(context.Background(), "o", "r", 3); got != (ArchivePR{}) || err != nil {
			t.Errorf("got %+v, %v; want empty result", got, err)
		}
	})
}

func TestSubIssuesFollowsCursors(t *testing.T) {
	gh, calls := routeGH(t, func(args []string) (string, error) {
		if !strings.Contains(argValue(args, "query"), "subIssues(first: 100, after: $endCursor)") {
			t.Errorf("unexpected query %v", args)
		}
		if argValue(args, "endCursor") == "" {
			return `{"data":{"repository":{"issue":{"subIssues":` +
				connPage("c1", node("o/r", 12, "OPEN")) + `}}}}`, nil
		}
		return `{"data":{"repository":{"issue":{"subIssues":` +
			connPage("", node("x/y", 10, "CLOSED")) + `}}}}`, nil
	})
	got, err := gh.SubIssues(context.Background(), "o", "r", 9)
	if err != nil {
		t.Fatal(err)
	}
	want := []RelatedIssue{{Repo: "o/r", Number: 12, State: "OPEN"}, {Repo: "x/y", Number: 10, State: "CLOSED"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
	if len(*calls) != 2 || argValue((*calls)[1], "endCursor") != "c1" || argValue((*calls)[0], "number") != "9" {
		t.Errorf("calls = %v", *calls)
	}
}

func TestSubIssuesErrors(t *testing.T) {
	const schemaError = "Field 'subIssues' doesn't exist on type 'Issue'"
	tests := []struct {
		name string
		out  string
		err  error
		want error
	}{
		{name: "unsupported exit", err: errors.New("gh: " + schemaError), want: ErrUnsupported},
		{name: "unsupported exit with process status", err: errors.New("exit status 1: gh: " + schemaError + "\n"), want: ErrUnsupported},
		{name: "mixed errors on exit", err: errors.New("exit status 1: gh: " + schemaError + "\ngh: API rate limit exceeded"), want: ErrIncomplete},
		{name: "trailing error on same line", err: errors.New("exit status 1: gh: " + schemaError + "; gh: API rate limit exceeded"), want: ErrIncomplete},
		{name: "canceled with schema error", err: fmt.Errorf("%w: exit status 1: gh: %s", context.Canceled, schemaError), want: context.Canceled},
		{name: "deadline with schema error", err: fmt.Errorf("%w: exit status 1: gh: %s", context.DeadlineExceeded, schemaError), want: context.DeadlineExceeded},
		{name: "unsupported body", out: `{"errors":[{"type":"undefinedField","message":"Field 'subIssues' doesn't exist on type 'Issue'"}]}`, want: ErrUnsupported},
		{name: "unrelated undefined field", out: `{"errors":[{"type":"undefinedField","message":"Field 'state' doesn't exist on type 'Issue'"}]}`, want: ErrIncomplete},
		{name: "mixed errors", out: `{"errors":[{"message":"Field 'subIssues' doesn't exist on type 'Issue'"},{"message":"API rate limit exceeded"}]}`, want: ErrIncomplete},
		{name: "trailing error in JSON message", out: `{"errors":[{"message":"Field 'subIssues' doesn't exist on type 'Issue'; API rate limit exceeded"}]}`, want: ErrIncomplete},
		{name: "transient", err: errors.New("HTTP 502")},
		{name: "rate limit", out: `{"errors":[{"type":"RATE_LIMITED","message":"API rate limit exceeded"}]}`, want: ErrIncomplete},
		{name: "missing cursor", out: `{"data":{"repository":{"issue":{"subIssues":{"pageInfo":{"hasNextPage":true},"nodes":[]}}}}}`, want: ErrIncomplete},
		{name: "no data", out: `{"data":null}`, want: ErrIncomplete},
		{name: "missing issue", out: `{"data":{"repository":{"issue":null}}}`, want: ErrIncomplete},
		{name: "malformed", out: `{`, want: ErrIncomplete},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			gh, _ := routeGH(t, func([]string) (string, error) { return tc.out, tc.err })
			got, err := gh.SubIssues(context.Background(), "o", "r", 9)
			if err == nil || got != nil {
				t.Fatalf("got %v, %v; want error", got, err)
			}
			if tc.want != nil && !errors.Is(err, tc.want) {
				t.Errorf("err = %v, want %v", err, tc.want)
			}
			if !errors.Is(tc.want, ErrUnsupported) && errors.Is(err, ErrUnsupported) {
				t.Errorf("err = %v, unexpectedly wraps ErrUnsupported", err)
			}
			if tc.err != nil && !errors.Is(err, tc.err) {
				t.Errorf("err = %v, want original error %v preserved", err, tc.err)
			}
		})
	}
}

// blockerRoute serves REST open issues and per-issue blockedBy pages.
func blockerRoute(t *testing.T, issues []any, blockers func(number, cursor string) (string, error)) (*Client, *[][]string) {
	t.Helper()
	return routeGH(t, func(args []string) (string, error) {
		if isIssueList(args) {
			return restPage(t, args[1], issues), nil
		}
		return blockers(argValue(args, "number"), argValue(args, "endCursor"))
	})
}

func blockedByPage(conn string) string {
	return `{"data":{"repository":{"issue":{"blockedBy":` + conn + `}}}}`
}

// blockersOf lists the open issues and returns the blockers of each, or the
// error that makes selection defer the issue, keyed by issue number.
func blockersOf(t *testing.T, gh *Client) (map[int][]string, map[int]error) {
	t.Helper()
	ctx := context.Background()
	issues, err := gh.OpenIssues(ctx, "o", "r")
	if err != nil {
		t.Fatal(err)
	}
	openNums := make(map[int]bool, len(issues))
	for _, iss := range issues {
		openNums[iss.Number] = true
	}
	blockers := make(map[int][]string, len(issues))
	errs := make(map[int]error)
	for _, iss := range issues {
		blockers[iss.Number], _, errs[iss.Number] = gh.BlockingIssues(ctx, "o", "r", iss, openNums, quietLogger())
	}
	return blockers, errs
}

// TestBlockingIssuesLatePageTextBlocker checks that a textual blocker
// listed only on a later issue page still blocks a lower-numbered issue.
func TestBlockingIssuesLatePageTextBlocker(t *testing.T) {
	items := []any{
		restIssueItem(1, "open", "Blocked by #150"),
		restIssueItem(2, "open", ""),
	}
	for n := 3; n <= 150; n++ {
		items = append(items, restIssueItem(n, "open", ""))
	}
	gh, _ := blockerRoute(t, items, func(string, string) (string, error) { return blockedByPage(connPage("")), nil })
	blockers, errs := blockersOf(t, gh)
	if errs[1] != nil || errs[2] != nil {
		t.Fatal(errs)
	}
	if !reflect.DeepEqual(blockers[1], []string{"#150"}) || blockers[2] != nil {
		t.Errorf("blockers = %v, want #1 blocked by late-page #150 and #2 free", blockers)
	}
}

// TestBlockingIssuesLatePageNativeBlocker checks that blockedBy cursors
// are followed and that blockers in other repositories use their own state.
func TestBlockingIssuesLatePageNativeBlocker(t *testing.T) {
	items := []any{restIssueItem(1, "open", ""), restIssueItem(2, "open", ""), restIssueItem(3, "open", "")}
	gh, calls := blockerRoute(t, items, func(number, cursor string) (string, error) {
		switch {
		case number == "1" && cursor == "":
			return blockedByPage(connPage("p2", node("o/r", 3, "CLOSED"))), nil
		case number == "1" && cursor == "p2":
			return blockedByPage(connPage("", node("other/repo", 7, "OPEN"))), nil
		case number == "2":
			return blockedByPage(connPage("", node("other/repo", 8, "CLOSED"))), nil
		}
		return blockedByPage(connPage("")), nil
	})
	blockers, errs := blockersOf(t, gh)
	if errs[1] != nil || errs[2] != nil || errs[3] != nil {
		t.Fatal(errs)
	}
	if !reflect.DeepEqual(blockers[1], []string{"other/repo#7"}) || blockers[2] != nil || blockers[3] != nil {
		t.Errorf("blockers = %v, want only #1 blocked by other/repo#7", blockers)
	}
	var sawCursor bool
	for _, c := range *calls {
		if argValue(c, "endCursor") == "p2" {
			sawCursor = true
		}
	}
	if !sawCursor {
		t.Error("second blockedBy page was not requested")
	}
}

// TestBlockingIssuesIncompleteData checks that a transient or incomplete
// blockedBy result is an error (selection defers the issue), while an
// explicitly unsupported field falls back to body text.
func TestBlockingIssuesIncompleteData(t *testing.T) {
	items := []any{restIssueItem(1, "open", ""), restIssueItem(2, "open", ""), restIssueItem(3, "open", "Blocked by #2")}
	tests := []struct {
		name       string
		resp       func() (string, error)
		incomplete bool
	}{
		{name: "transient", resp: func() (string, error) { return "", errors.New("HTTP 502") }, incomplete: true},
		{name: "missing cursor", resp: func() (string, error) {
			return blockedByPage(`{"pageInfo":{"hasNextPage":true},"nodes":[]}`), nil
		}, incomplete: true},
		{name: "missing nodes", resp: func() (string, error) {
			return blockedByPage(`{"pageInfo":{"hasNextPage":false}}`), nil
		}, incomplete: true},
		{name: "graphql error", resp: func() (string, error) {
			return `{"errors":[{"message":"Something went wrong"}]}`, nil
		}, incomplete: true},
		{name: "unsupported", resp: func() (string, error) { return "", errUnsupportedBlockedBy }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			gh, _ := blockerRoute(t, items, func(number, _ string) (string, error) {
				if number == "1" {
					return tc.resp()
				}
				return blockedByPage(connPage("")), nil
			})
			blockers, errs := blockersOf(t, gh)
			if (errs[1] != nil) != tc.incomplete {
				t.Errorf("#1 error = %v, want incomplete=%v", errs[1], tc.incomplete)
			}
			if errs[2] != nil || errs[3] != nil {
				t.Fatal(errs)
			}
			if blockers[2] != nil || !reflect.DeepEqual(blockers[3], []string{"#2"}) {
				t.Errorf("blockers = %v, want #2 free and #3 blocked by #2", blockers)
			}
		})
	}
}

func TestBlockingIssuesCombinesSources(t *testing.T) {
	gh, _ := routeGH(t, func([]string) (string, error) {
		return blockedByPage(connPage("", node("o/r", 4, "OPEN"), node("O/R", 5, "OPEN"), node("z/z", 1, "OPEN"), node("a/a", 9, "OPEN"))), nil
	})
	iss := Issue{Number: 10, Body: "Blocked by #5\nBlocked by #6"}
	got, source, err := gh.BlockingIssues(context.Background(), "o", "r", iss, map[int]bool{5: true, 6: true}, quietLogger())
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"#4", "#5", "#6", "a/a#9", "z/z#1"}
	if !reflect.DeepEqual(got, want) || source != "body+graphql" {
		t.Errorf("got %v (%s), want %v (body+graphql)", got, source, want)
	}
}

// claimsRoute serves open PR pages and per-PR closing reference pages.
func claimsRoute(t *testing.T, pages map[string]string, refs map[string]string) (*Client, *[][]string) {
	t.Helper()
	return routeGH(t, func(args []string) (string, error) {
		q := argValue(args, "query")
		cursor := argValue(args, "endCursor")
		if strings.Contains(q, "pullRequest(number:") {
			out, ok := refs[argValue(args, "number")+"@"+cursor]
			if !ok {
				return "", errors.New("unexpected refs query")
			}
			return out, nil
		}
		out, ok := pages[cursor]
		if !ok {
			return "", errors.New("HTTP 502")
		}
		return out, nil
	})
}

func prNode(n int, body, branch, refs string) string {
	pr := fmt.Sprintf(`{"number":%d,"url":"https://github.com/o/r/pull/%d","body":%q,"headRefName":%q`, n, n, body, branch)
	if refs != "" {
		pr += `,"closingIssuesReferences":` + refs
	}
	return pr + "}"
}

func prPage(conn string) string {
	return `{"data":{"repository":{"pullRequests":` + conn + `}}}`
}

// TestOpenPRClaimedIssuesLatePages checks that claims on later PR pages and
// later closing reference pages are discovered, and that closing references
// to other repositories are ignored.
func TestOpenPRClaimedIssuesLatePages(t *testing.T) {
	pages := map[string]string{
		"": prPage(connPage("pr2",
			prNode(30, "", "misc", connPage("r2",
				`{"number":1,"repository":{"nameWithOwner":"o/r"}}`,
				`{"number":2,"repository":{"nameWithOwner":"other/repo"}}`,
			)),
		)),
		"pr2": prPage(connPage("",
			prNode(31, "", "feat/issue-77-late", connPage("")),
			prNode(29, "Closes #1", "x", connPage("")),
		)),
	}
	refs := map[string]string{
		"30@r2": `{"data":{"repository":{"pullRequest":{"closingIssuesReferences":` +
			connPage("", `{"number":40,"repository":{"nameWithOwner":"o/r"}}`) + `}}}}`,
	}
	gh, _ := claimsRoute(t, pages, refs)
	got, err := gh.OpenPRClaimedIssues(context.Background(), "o", "r")
	if err != nil {
		t.Fatal(err)
	}
	want := map[int]string{
		1:  "https://github.com/o/r/pull/29",
		40: "https://github.com/o/r/pull/30",
		77: "https://github.com/o/r/pull/31",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("claims = %v, want %v", got, want)
	}
}

// TestOpenPRClaimedIssuesIncomplete checks that a failed or incomplete page
// fails the whole claim query so the scheduler dispatches nothing.
func TestOpenPRClaimedIssuesIncomplete(t *testing.T) {
	first := prPage(connPage("pr2", prNode(30, "", "x", connPage(""))))
	tests := map[string]struct {
		pages map[string]string
		refs  map[string]string
	}{
		"late page fails": {pages: map[string]string{"": first}},
		"missing cursor": {pages: map[string]string{
			"": prPage(`{"pageInfo":{"hasNextPage":true},"nodes":[]}`),
		}},
		"no repository": {pages: map[string]string{"": `{"data":{"repository":null}}`}},
		"refs page fails": {pages: map[string]string{
			"": prPage(connPage("", prNode(30, "", "x", connPage("r2")))),
		}},
		"refs missing": {
			pages: map[string]string{"": prPage(connPage("", prNode(30, "", "x", connPage("r2"))))},
			refs:  map[string]string{"30@r2": `{"data":{"repository":{"pullRequest":null}}}`},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			gh, _ := claimsRoute(t, tc.pages, tc.refs)
			got, err := gh.OpenPRClaimedIssues(context.Background(), "o", "r")
			if err == nil || got != nil {
				t.Errorf("got %v, %v; want error without claims", got, err)
			}
		})
	}
}

// fieldObject puts a connection in an object. An empty value omits the field.
func fieldObject(field, value string) string {
	if value == "" {
		return "{}"
	}
	return fmt.Sprintf(`{%q:%s}`, field, value)
}

func incompleteConnectionPages() map[string]string {
	return map[string]string{
		"missing connection":    "",
		"null connection":       "null",
		"malformed connection":  "[]",
		"missing pageInfo":      `{"nodes":[]}`,
		"null pageInfo":         `{"pageInfo":null,"nodes":[]}`,
		"missing hasNextPage":   `{"pageInfo":{},"nodes":[]}`,
		"null hasNextPage":      `{"pageInfo":{"hasNextPage":null},"nodes":[]}`,
		"malformed hasNextPage": `{"pageInfo":{"hasNextPage":"false"},"nodes":[]}`,
		"missing nodes":         `{"pageInfo":{"hasNextPage":false}}`,
		"null nodes":            `{"pageInfo":{"hasNextPage":false},"nodes":null}`,
		"malformed nodes":       `{"pageInfo":{"hasNextPage":false},"nodes":{}}`,
		"null node":             connPage("", "null"),
	}
}

func TestOpenPRClaimedIssuesRejectsIncompleteConnections(t *testing.T) {
	tests := incompleteConnectionPages()
	tests["missing PR claim text"] = connPage("", `{"number":2,"url":"u","headRefName":"issue-9","closingIssuesReferences":`+connPage("")+`}`)
	tests["missing PR headRefName"] = connPage("", `{"number":2,"url":"u","body":"Fixes #9","closingIssuesReferences":`+connPage("")+`}`)
	tests["missing PR url"] = connPage("", `{"number":2,"body":"Fixes #9","headRefName":"issue-9","closingIssuesReferences":`+connPage("")+`}`)
	tests["blank PR url"] = connPage("", `{"number":2,"url":" ","body":"Fixes #9","headRefName":"issue-9","closingIssuesReferences":`+connPage("")+`}`)
	for name, page := range tests {
		for _, cursor := range []string{"", "p2"} {
			t.Run(fmt.Sprintf("%s/cursor_%q", name, cursor), func(t *testing.T) {
				pages := map[string]string{"": prPage(connPage("p2", prNode(1, "Fixes #8", "x", connPage(""))))}
				pages[cursor] = `{"data":{"repository":` + fieldObject("pullRequests", page) + `}}`
				gh, _ := claimsRoute(t, pages, nil)
				got, err := gh.OpenPRClaimedIssues(context.Background(), "o", "r")
				if got != nil || !errors.Is(err, ErrIncomplete) {
					t.Errorf("got %v, %v; want ErrIncomplete without claims", got, err)
				}
			})
		}
	}
}

func TestOpenPRClaimedIssuesRejectsIncompleteClosingReferences(t *testing.T) {
	tests := incompleteConnectionPages()
	tests["missing issue number"] = connPage("", `{"repository":{"nameWithOwner":"o/r"}}`)
	tests["missing issue repository"] = connPage("", `{"number":10}`)
	for name, page := range tests {
		t.Run(name+"/first", func(t *testing.T) {
			gh, calls := claimsRoute(t, map[string]string{
				"": prPage(connPage("", prNode(30, "Fixes #8", "issue-9", page))),
			}, nil)
			got, err := gh.OpenPRClaimedIssues(context.Background(), "o", "r")
			if got != nil || !errors.Is(err, ErrIncomplete) || len(*calls) != 1 {
				t.Errorf("got %v, %v after %d calls; want ErrIncomplete without claims after one call", got, err, len(*calls))
			}
		})
		t.Run(name+"/later", func(t *testing.T) {
			gh, calls := claimsRoute(t, map[string]string{
				"": prPage(connPage("", prNode(30, "Fixes #8", "issue-9",
					connPage("r2", `{"number":7,"repository":{"nameWithOwner":"o/r"}}`)))),
			}, map[string]string{
				"30@r2": `{"data":{"repository":{"pullRequest":` + fieldObject("closingIssuesReferences", page) + `}}}`,
			})
			got, err := gh.OpenPRClaimedIssues(context.Background(), "o", "r")
			if got != nil || !errors.Is(err, ErrIncomplete) || len(*calls) != 2 {
				t.Errorf("got %v, %v after %d calls; want ErrIncomplete without claims after two calls", got, err, len(*calls))
			}
		})
	}
}

func TestNativeIssueRelationshipsRejectIncompletePages(t *testing.T) {
	tests := incompleteConnectionPages()
	tests["missing issue state"] = connPage("", `{"number":12,"repository":{"nameWithOwner":"o/r"}}`)
	tests["invalid issue state"] = connPage("", node("o/r", 12, "UNKNOWN"))
	tests["missing issue repository"] = connPage("", `{"number":12,"state":"OPEN"}`)
	for _, field := range []string{"blockedBy", "subIssues"} {
		for name, page := range tests {
			t.Run(field+"/"+name, func(t *testing.T) {
				gh, _ := routeGH(t, func(args []string) (string, error) {
					if argValue(args, "endCursor") == "" {
						return `{"data":{"repository":{"issue":` + fieldObject(field, connPage("p2", node("o/r", 11, "CLOSED"))) + `}}}`, nil
					}
					return `{"data":{"repository":{"issue":` + fieldObject(field, page) + `}}}`, nil
				})
				got, err := gh.issueConnection(context.Background(), "o", "r", 9, field)
				if got != nil || !errors.Is(err, ErrIncomplete) {
					t.Errorf("got %v, %v; want ErrIncomplete without issues", got, err)
				}
			})
		}
	}
}

func TestSubIssuesRejectsUnsupportedErrorAfterFirstPage(t *testing.T) {
	tests := []struct {
		name string
		out  string
		err  error
	}{
		{name: "exit error", err: errors.New("gh: Field 'subIssues' doesn't exist on type 'Issue'")},
		{name: "JSON error", out: `{"errors":[{"message":"Field 'subIssues' doesn't exist on type 'Issue'"}]}`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			gh, _ := routeGH(t, func(args []string) (string, error) {
				if argValue(args, "endCursor") == "" {
					return `{"data":{"repository":{"issue":{"subIssues":` + connPage("p2", node("o/r", 11, "CLOSED")) + `}}}}`, nil
				}
				return tc.out, tc.err
			})
			got, err := gh.SubIssues(context.Background(), "o", "r", 9)
			if got != nil || !errors.Is(err, ErrIncomplete) || errors.Is(err, ErrUnsupported) {
				t.Errorf("got %v, %v; want ErrIncomplete without issues", got, err)
			}
		})
	}
}
