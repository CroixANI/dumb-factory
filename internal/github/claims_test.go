package github

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"reflect"
	"strings"
	"testing"
)

func TestParseOpenPRClaims(t *testing.T) {
	raw := []byte(`[
  {"number": 21, "url": "https://github.com/o/r/pull/21", "body": "", "headRefName": "feature-x",
   "closingIssuesReferences": [{"number": 7}, {"number": 8}]},
  {"number": 22, "url": "https://github.com/o/r/pull/22", "body": "Some text\nCloses #10\nfixes #11 and RESOLVES #12\nresolved: #13", "headRefName": "misc",
   "closingIssuesReferences": []},
  {"number": 23, "url": "https://github.com/o/r/pull/23", "body": "Refs #30, mentions issue 31", "headRefName": "feat/issue-100-slug",
   "closingIssuesReferences": null},
  {"number": 24, "url": "https://github.com/o/r/pull/24", "body": "", "headRefName": "fix/Issue-42",
   "closingIssuesReferences": []},
  {"number": 25, "url": "https://github.com/o/r/pull/25", "body": "", "headRefName": "tissue-50-x",
   "closingIssuesReferences": []},
  {"number": 20, "url": "https://github.com/o/r/pull/20", "body": "Closes #7", "headRefName": "x",
   "closingIssuesReferences": []}
]`)

	got, err := ParseOpenPRClaims(raw)
	if err != nil {
		t.Fatalf("ParseOpenPRClaims() error = %v", err)
	}
	want := map[int]string{
		7:   "https://github.com/o/r/pull/20", // lowest-numbered PR wins
		8:   "https://github.com/o/r/pull/21",
		10:  "https://github.com/o/r/pull/22",
		11:  "https://github.com/o/r/pull/22",
		12:  "https://github.com/o/r/pull/22",
		13:  "https://github.com/o/r/pull/22",
		100: "https://github.com/o/r/pull/23",
		42:  "https://github.com/o/r/pull/24",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("ParseOpenPRClaims() = %v, want %v", got, want)
	}
}

func TestParseOpenPRClaimsDigitBoundaries(t *testing.T) {
	tests := []struct {
		name   string
		body   string
		branch string
		claim  int
		notIn  []int
	}{
		{name: "branch issue-100 does not claim #10", branch: "feat/issue-100-x", claim: 100, notIn: []int{10, 1}},
		{name: "branch issue-10 bounded at end", branch: "issue-10", claim: 10, notIn: []int{1, 100}},
		{name: "body Closes #100 does not claim #10", body: "Closes #100", claim: 100, notIn: []int{10, 1}},
		{name: "body closes #10 does not claim #100", body: "closes #10.", claim: 10, notIn: []int{100, 1}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := json.Marshal([]map[string]any{{
				"number":                  1,
				"url":                     "u",
				"body":                    tc.body,
				"headRefName":             tc.branch,
				"closingIssuesReferences": []any{},
			}})
			if err != nil {
				t.Fatal(err)
			}
			got, err := ParseOpenPRClaims(raw)
			if err != nil {
				t.Fatalf("ParseOpenPRClaims() error = %v", err)
			}
			if got[tc.claim] != "u" {
				t.Errorf("expected #%d claimed, got %v", tc.claim, got)
			}
			for _, n := range tc.notIn {
				if _, ok := got[n]; ok {
					t.Errorf("issue #%d unexpectedly claimed: %v", n, got)
				}
			}
		})
	}
}

func TestParseOpenPRClaimsEmptyAndInvalid(t *testing.T) {
	for _, raw := range []string{"", "  ", "[]"} {
		got, err := ParseOpenPRClaims([]byte(raw))
		if err != nil || len(got) != 0 {
			t.Errorf("ParseOpenPRClaims(%q) = %v, %v; want empty, nil", raw, got, err)
		}
	}
	if _, err := ParseOpenPRClaims([]byte("{not json")); err == nil {
		t.Error("ParseOpenPRClaims(invalid) expected error")
	}
}

func TestIssueMilestoneUnmarshal(t *testing.T) {
	raw := []byte(`[
  {"number": 1, "title": "a", "milestone": {"number": 3, "title": "release/0.0.2", "description": "", "dueOn": null}},
  {"number": 2, "title": "b", "milestone": null},
  {"number": 3, "title": "c"}
]`)
	var issues []Issue
	if err := json.Unmarshal(raw, &issues); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if issues[0].Milestone == nil || issues[0].Milestone.Title != "release/0.0.2" {
		t.Errorf("issue 1 milestone = %+v", issues[0].Milestone)
	}
	if got := issues[0].MilestoneTitle(); got != "release/0.0.2" {
		t.Errorf("MilestoneTitle() = %q", got)
	}
	for _, iss := range issues[1:] {
		if iss.Milestone != nil || iss.MilestoneTitle() != "" {
			t.Errorf("issue %d: expected no milestone, got %+v", iss.Number, iss.Milestone)
		}
	}
}

// errUnsupportedBlockedBy is gh's failure when the GraphQL schema lacks
// Issue.blockedBy.
var errUnsupportedBlockedBy = errors.New("exit status 1: gh: Field 'blockedBy' doesn't exist on type 'Issue'")

// isIssueList reports whether args request the REST issue listing.
func isIssueList(args []string) bool {
	return len(args) >= 2 && args[0] == "api" && strings.HasPrefix(args[1], "repos/o/r/issues?")
}

// fakeGH replaces ghRunner for the duration of a test. The issue listing
// returns issueJSON as a single page; GraphQL reports blockedBy as
// unsupported so body-text blockers are used.
func fakeGH(t *testing.T, issueJSON string) *[][]string {
	t.Helper()
	var calls [][]string
	orig := ghRunner
	ghRunner = func(_ context.Context, args ...string) (string, error) {
		calls = append(calls, args)
		if isIssueList(args) {
			return issueJSON, nil
		}
		return "", errUnsupportedBlockedBy
	}
	t.Cleanup(func() { ghRunner = orig })
	return &calls
}

const testIssueList = `[
  {"number": 5, "title": "five", "body": "", "state": "OPEN", "labels": []},
  {"number": 1, "title": "feature", "body": "", "state": "OPEN", "labels": [{"name": "type:feature"}]},
  {"number": 3, "title": "three", "body": "Blocked by #2", "state": "OPEN", "labels": []},
  {"number": 2, "title": "two", "body": "", "state": "OPEN", "labels": [], "milestone": {"title": "release/0.0.2"}},
  {"number": 4, "title": "four", "body": "Blocked by #99", "state": "OPEN", "labels": []}
]`

func quietLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func issueNumbers(issues []Issue) []int {
	nums := make([]int, 0, len(issues))
	for _, iss := range issues {
		nums = append(nums, iss.Number)
	}
	return nums
}

// TestOpenIssues checks that the open issue listing starts at the first page
// of the open state and decodes Milestones.
func TestOpenIssues(t *testing.T) {
	calls := fakeGH(t, testIssueList)
	got, err := OpenIssues(context.Background(), "o", "r")
	if err != nil {
		t.Fatalf("OpenIssues() error = %v", err)
	}
	if nums := issueNumbers(got); !reflect.DeepEqual(nums, []int{5, 1, 3, 2, 4}) {
		t.Errorf("OpenIssues() = %v, want API order [5 1 3 2 4]", nums)
	}
	for _, iss := range got {
		if iss.Number == 2 && iss.MilestoneTitle() != "release/0.0.2" {
			t.Errorf("MilestoneTitle() = %q, want release/0.0.2", iss.MilestoneTitle())
		}
	}
	first := strings.Join((*calls)[0], " ")
	if !strings.Contains(first, "repos/o/r/issues?state=open&") || !strings.Contains(first, "page=1") {
		t.Errorf("unexpected first gh call: %s", first)
	}
}

// TestDiscoveryPassesContextToGH checks that every discovery query receives
// the caller's context so cancellation reaches the gh process.
func TestDiscoveryPassesContextToGH(t *testing.T) {
	type key struct{}
	ctx := context.WithValue(context.Background(), key{}, "discovery")
	orig := ghRunner
	ghRunner = func(got context.Context, args ...string) (string, error) {
		if got.Value(key{}) != "discovery" {
			t.Errorf("gh %v ran without the caller context", args)
		}
		if isIssueList(args) {
			return testIssueList, nil
		}
		return emptyConnections, nil
	}
	t.Cleanup(func() { ghRunner = orig })

	if _, err := OpenIssues(ctx, "o", "r"); err != nil {
		t.Fatalf("OpenIssues: %v", err)
	}
	if _, _, err := BlockingIssues(ctx, "o", "r", Issue{Number: 1}, nil, quietLogger()); err != nil {
		t.Fatalf("BlockingIssues: %v", err)
	}
	if _, err := OpenPRClaimedIssues(ctx, "o", "r"); err != nil {
		t.Fatalf("OpenPRClaimedIssues: %v", err)
	}
}

func TestGHErrorsPropagate(t *testing.T) {
	orig := ghRunner
	ghRunner = func(context.Context, ...string) (string, error) { return "", errors.New("boom") }
	t.Cleanup(func() { ghRunner = orig })

	if _, err := OpenIssues(context.Background(), "o", "r"); err == nil {
		t.Error("OpenIssues: expected error")
	}
	if _, _, err := DispatchState(context.Background(), "o", "r", 1); err == nil {
		t.Error("DispatchState: expected error")
	}
	if _, err := OpenPRClaimedIssues(context.Background(), "o", "r"); err == nil {
		t.Error("OpenPRClaimedIssues: expected error")
	}
}

// emptyConnections is a GraphQL response with empty blockedBy and
// pullRequests connections.
const emptyConnections = `{"data":{"repository":{
  "issue":{"blockedBy":{"pageInfo":{"hasNextPage":false},"nodes":[]}},
  "pullRequests":{"pageInfo":{"hasNextPage":false},"nodes":[]}}}}`

func TestOpenPRClaimedIssuesArgs(t *testing.T) {
	var got []string
	orig := ghRunner
	ghRunner = func(_ context.Context, args ...string) (string, error) {
		got = args
		return `{"data":{"repository":{"pullRequests":{"pageInfo":{"hasNextPage":false},"nodes":[
		  {"number": 3, "url": "u3", "body": "Fixes #9", "headRefName": "x",
		   "closingIssuesReferences": {"pageInfo":{"hasNextPage":false},"nodes":[]}}]}}}}`, nil
	}
	t.Cleanup(func() { ghRunner = orig })

	claims, err := OpenPRClaimedIssues(context.Background(), "o", "r")
	if err != nil {
		t.Fatalf("OpenPRClaimedIssues() error = %v", err)
	}
	if claims[9] != "u3" {
		t.Errorf("claims = %v, want #9 -> u3", claims)
	}
	if len(got) < 4 || got[0] != "api" || got[1] != "graphql" ||
		!strings.Contains(got[3], "pullRequests(states: OPEN") ||
		!strings.Contains(strings.Join(got, " "), "-F owner=o -F repo=r") {
		t.Errorf("gh args = %v", got)
	}
	for _, a := range got {
		if strings.HasPrefix(a, "endCursor=") {
			t.Errorf("first page must not send a cursor: %v", got)
		}
	}
}
