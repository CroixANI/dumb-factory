package github

import (
	"context"
	_ "embed"
	"reflect"
	"strings"
	"testing"
)

//go:embed testdata/open-prs-detailed.json
var openPRsDetailed string

func TestOpenPRsReportHoldStateFromOneListRead(t *testing.T) {
	calls, query := 0, ""
	list, err := NewClient(func(_ context.Context, args ...string) (string, error) {
		calls++
		query = strings.Join(args, " ")
		return openPRsDetailed, nil
	}).OpenPRs(context.Background(), "O", "R")
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Errorf("gh calls = %d, want one list read", calls)
	}
	for _, field := range []string{"title", "isDraft", "isCrossRepository", "viewerDidAuthor", "headRefOid", "baseRefName", "labels(first: 100)",
		"updatedAt", "baseRefOid", "mergeable", "reviewRequests(first: 1)", "latestOpinionatedReviews(first: 100)"} {
		if !strings.Contains(query, field) {
			t.Errorf("query lacks %s", field)
		}
	}
	want := []OpenPR{
		{Number: 20, URL: "https://github.com/o/r/pull/20", Title: "Add <b>", HeadRef: "feat/issue-9-x", HeadSHA: "abc", BaseRef: "main",
			Draft: true, ViewerAuthored: true, Labels: []string{"agent:claude", "automation-stopped"}, Issues: []int{9},
			UpdatedAt: "2026-12-31T10:00:00Z", BaseSHA: "ba5e", Mergeable: "MERGEABLE", ReviewRequests: 1, ReviewStates: []string{"APPROVED"}},
		{Number: 21, URL: "https://github.com/o/r/pull/21", Title: "Archive", HeadRef: "spec/archive", HeadSHA: "def", BaseRef: "main",
			CrossRepository: true, Labels: []string{}},
	}
	if !list.Detailed() || !reflect.DeepEqual(list.PRs, want) {
		t.Errorf("PRs = %+v, want %+v", list.PRs, want)
	}
	if !list.PRs[0].HasLabel("Automation-Stopped") || list.PRs[1].HasLabel("automation-stopped") {
		t.Error("label lookup must ignore case and other PRs")
	}
	if claims := []OpenPRClaim{{Repo: "o/r", Number: 20, URL: "https://github.com/o/r/pull/20", Issues: []int{9}}}; !reflect.DeepEqual(list.Claims, claims) {
		t.Errorf("claims = %+v, want %+v", list.Claims, claims)
	}
}

func TestOpenPRsKeepClaimsWithoutHoldState(t *testing.T) {
	list, err := NewClient(func(context.Context, ...string) (string, error) { return claimedIssuesJSON, nil }).OpenPRs(context.Background(), "o", "r")
	if err != nil || len(list.Claims) == 0 || list.Detailed() {
		t.Errorf("list = %+v, %v; want claims without details", list, err)
	}
	empty, err := NewClient(func(context.Context, ...string) (string, error) { return prPage(connPage("")), nil }).OpenPRs(context.Background(), "o", "r")
	if err != nil || !empty.Detailed() || len(empty.PRs) != 0 {
		t.Errorf("empty list = %+v, %v; want a complete empty list", empty, err)
	}
}
