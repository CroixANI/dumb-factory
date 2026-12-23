package github

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"dumb-factory/internal/testcmd"
)

//go:embed testdata/open-pr-claims.json
var openPRClaimsJSON string

//go:embed testdata/issue-milestones.json
var issueMilestonesJSON string

//go:embed testdata/claimed-issues.json
var claimedIssuesJSON string

func TestParseOpenPRClaims(t *testing.T) {
	raw := []byte(openPRClaimsJSON)

	got, err := ParseOpenPRClaims(raw)
	if err != nil {
		t.Fatalf("ParseOpenPRClaims() error = %v", err)
	}
	want := map[int]string{
		7:   "https://github.com/o/r/pull/20",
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
	raw := []byte(issueMilestonesJSON)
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

var errUnsupportedBlockedBy = errors.New("exit status 1: gh: Field 'blockedBy' doesn't exist on type 'Issue'")

func isIssueList(args []string) bool {
	return len(args) >= 2 && args[0] == "api" && strings.HasPrefix(args[1], "repos/o/r/issues?")
}

func fakeGH(t *testing.T, issueJSON string) (*Client, *[][]string) {
	t.Helper()
	var calls [][]string
	return NewClient(func(_ context.Context, args ...string) (string, error) {
		calls = append(calls, args)
		if isIssueList(args) {
			return issueJSON, nil
		}
		return "", errUnsupportedBlockedBy
	}), &calls
}

//go:embed testdata/issues.json
var testIssueList string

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

func TestOpenIssues(t *testing.T) {
	gh, calls := fakeGH(t, testIssueList)
	got, err := gh.OpenIssues(context.Background(), "o", "r")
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

func TestDiscoveryPassesContextToGH(t *testing.T) {
	type key struct{}
	ctx := context.WithValue(context.Background(), key{}, "discovery")
	gh := NewClient(func(got context.Context, args ...string) (string, error) {
		if got.Value(key{}) != "discovery" {
			t.Errorf("gh %v ran without the caller context", args)
		}
		if isIssueList(args) {
			return testIssueList, nil
		}
		return emptyConnections, nil
	})

	if _, err := gh.OpenIssues(ctx, "o", "r"); err != nil {
		t.Fatalf("OpenIssues: %v", err)
	}
	if _, _, err := gh.BlockingIssues(ctx, "o", "r", Issue{Number: 1}, nil, quietLogger()); err != nil {
		t.Fatalf("BlockingIssues: %v", err)
	}
	if _, err := gh.OpenPRClaimedIssues(ctx, "o", "r"); err != nil {
		t.Fatalf("OpenPRClaimedIssues: %v", err)
	}
}

func TestGHErrorsPropagate(t *testing.T) {
	gh := NewClient(func(context.Context, ...string) (string, error) { return "", errors.New("boom") })

	if _, err := gh.OpenIssues(context.Background(), "o", "r"); err == nil {
		t.Error("OpenIssues: expected error")
	}
	if _, _, err := gh.DispatchState(context.Background(), "o", "r", 1); err == nil {
		t.Error("DispatchState: expected error")
	}
	if _, err := gh.OpenPRClaimedIssues(context.Background(), "o", "r"); err == nil {
		t.Error("OpenPRClaimedIssues: expected error")
	}
}

//go:embed testdata/empty-connections.json
var emptyConnections string

func TestOpenPRClaimedIssuesArgs(t *testing.T) {
	var got []string
	gh := NewClient(func(_ context.Context, args ...string) (string, error) {
		got = args
		return claimedIssuesJSON, nil
	})

	claims, err := gh.OpenPRClaimedIssues(context.Background(), "o", "r")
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

//go:embed testdata/manual-and-draft-claims.json
var manualAndDraftClaims string

func TestMain(m *testing.M) {
	testcmd.Dispatch(func(c testcmd.Command) int {
		if c.Mode != "open-pr-claims" || c.Arg(0) != "api" || c.Arg(1) != "graphql" ||
			!strings.Contains(argValue(c.Args, "query"), "pullRequests(states: OPEN") ||
			argValue(c.Args, "owner") != "O" || argValue(c.Args, "repo") != "R" {
			return 1
		}
		switch argValue(c.Args, "endCursor") {
		case "":
			fmt.Print(manualAndDraftClaims)
		case "next":
			if len(c.Data) == 0 {
				return 1
			}
			fmt.Print(c.Data[0])
		default:
			return 1
		}
		return 0
	})
	os.Exit(m.Run())
}

func TestOpenPRClaims(t *testing.T) {
	dir := t.TempDir()
	later := prPage(connPage("", prNode(21, "Resolves #12", "manual", connPage(""))))
	testcmd.Install(t, filepath.Join(dir, "gh"), "open-pr-claims", later)
	t.Setenv("PATH", dir)

	got, err := OpenPRClaims(context.Background(), "O", "R")
	if err != nil {
		t.Fatal(err)
	}
	want := []OpenPRClaim{
		{Repo: "o/r", Number: 20, URL: "https://github.com/o/r/pull/20", Issues: []int{9, 10, 11}},
		{Repo: "o/r", Number: 21, URL: "https://github.com/o/r/pull/21", Issues: []int{9, 12}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("OpenPRClaims = %+v, want %+v", got, want)
	}
}

func TestOpenPRClaimsDiscardsFailedPage(t *testing.T) {
	dir := t.TempDir()
	testcmd.Install(t, filepath.Join(dir, "gh"), "open-pr-claims")
	t.Setenv("PATH", dir)
	got, err := OpenPRClaims(context.Background(), "O", "R")
	if err == nil || got != nil {
		t.Errorf("OpenPRClaims = %+v, %v, want error without partial claims", got, err)
	}
}
