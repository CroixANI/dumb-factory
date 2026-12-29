package github

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func featureIssueJSON(t *testing.T, mutate func(map[string]any)) string {
	t.Helper()
	item := map[string]any{
		"number": 7, "title": "Feature", "body": "openspec/changes/demo", "state": "closed",
		"state_reason": "completed", "labels": []any{map[string]any{"name": "type:feature"}}, "milestone": nil,
	}
	if mutate != nil {
		mutate(item)
	}
	raw, err := json.Marshal(item)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestParseFeatureIssue(t *testing.T) {
	got, err := ParseFeatureIssue([]byte(featureIssueJSON(t, nil)), 7)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != "CLOSED" || got.StateReason != "completed" || got.Milestone != nil || got.IsPullRequest || !got.HasLabel("type:feature") {
		t.Fatalf("parsed %+v", got)
	}

	withMilestone, err := ParseFeatureIssue([]byte(featureIssueJSON(t, func(m map[string]any) {
		m["milestone"] = map[string]any{"number": 3, "title": "release/0.1.0"}
		m["state_reason"] = "NOT_PLANNED"
		m["body"] = nil
		m["pull_request"] = map[string]any{"url": "x"}
	})), 7)
	if err != nil {
		t.Fatal(err)
	}
	if withMilestone.MilestoneTitle() != "release/0.1.0" || withMilestone.StateReason != "not_planned" || withMilestone.Body != "" || !withMilestone.IsPullRequest {
		t.Fatalf("parsed %+v", withMilestone)
	}

	nullReason, err := ParseFeatureIssue([]byte(featureIssueJSON(t, func(m map[string]any) { m["state_reason"] = nil })), 7)
	if err != nil || nullReason.StateReason != "" {
		t.Fatalf("null reason = %+v, %v", nullReason, err)
	}
}

func TestParseFeatureIssueRejectsIncompleteEvidence(t *testing.T) {
	for name, mutate := range map[string]func(map[string]any){
		"missing close reason": func(m map[string]any) { delete(m, "state_reason") },
		"missing milestone":    func(m map[string]any) { delete(m, "milestone") },
		"missing labels":       func(m map[string]any) { delete(m, "labels") },
		"null labels":          func(m map[string]any) { m["labels"] = nil },
		"missing body":         func(m map[string]any) { delete(m, "body") },
		"other issue":          func(m map[string]any) { m["number"] = 8 },
		"unknown state":        func(m map[string]any) { m["state"] = "merged" },
	} {
		t.Run(name, func(t *testing.T) {
			_, err := ParseFeatureIssue([]byte(featureIssueJSON(t, mutate)), 7)
			if !errors.Is(err, ErrIncomplete) {
				t.Fatalf("err = %v, want ErrIncomplete", err)
			}
		})
	}
	if _, err := ParseFeatureIssue([]byte("null"), 7); !errors.Is(err, ErrIncomplete) {
		t.Fatalf("null response err = %v", err)
	}
}

func TestGetFeatureIssueReadsRESTIssue(t *testing.T) {
	gh, calls := routeGH(t, func([]string) (string, error) { return featureIssueJSON(t, nil), nil })
	if _, err := gh.GetFeatureIssue(context.Background(), "o", "r", 7); err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 1 || strings.Join((*calls)[0], " ") != "api repos/o/r/issues/7" {
		t.Fatalf("calls = %v", *calls)
	}
	if _, err := gh.GetFeatureIssue(context.Background(), "o", "r", 0); err == nil {
		t.Fatal("expected invalid number error")
	}
}

func milestoneEvidenceItem(n int, title string, open, closed any) map[string]any {
	return map[string]any{
		"number": n, "title": title, "description": "notes for " + title,
		"state": "open", "open_issues": open, "closed_issues": closed,
	}
}

func TestListOpenReleaseMilestonesVerifiedFollowsPages(t *testing.T) {
	var items []any
	for n := 150; n >= 1; n-- {
		title := "other"
		if n%50 == 0 {
			title = "release/0." + strings.Repeat("1", n/50)
		}
		items = append(items, milestoneEvidenceItem(n, title, 1, 2))
	}
	gh, calls := routeGH(t, func(args []string) (string, error) {
		if !strings.HasPrefix(args[1], "repos/o/r/milestones?state=open&") {
			t.Errorf("unexpected path %s", args[1])
		}
		return restPage(t, args[1], items), nil
	})
	got, err := gh.ListOpenReleaseMilestonesVerified(context.Background(), "o", "r")
	if err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 2 || len(got) != 3 || got[0].Number != 50 || got[2].Number != 150 {
		t.Fatalf("milestones = %+v after %d calls", got, len(*calls))
	}
	if got[0].Description != "notes for release/0.1" || got[0].OpenIssues != 1 || got[0].ClosedIssues != 2 {
		t.Fatalf("first milestone = %+v", got[0])
	}
}

func TestListOpenReleaseMilestonesVerifiedRejectsInvalidMilestones(t *testing.T) {
	for name, item := range map[string]map[string]any{
		"missing open count":   milestoneEvidenceItem(3, "release/0.1", nil, 1),
		"missing closed count": milestoneEvidenceItem(3, "other", 1, nil),
		"closed state": func() map[string]any {
			m := milestoneEvidenceItem(3, "release/0.1", 0, 1)
			m["state"] = "closed"
			return m
		}(),
	} {
		t.Run(name, func(t *testing.T) {
			gh, _ := routeGH(t, func(args []string) (string, error) { return restPage(t, args[1], []any{item}), nil })
			if _, err := gh.ListOpenReleaseMilestonesVerified(context.Background(), "o", "r"); !errors.Is(err, ErrIncomplete) {
				t.Fatalf("err = %v, want ErrIncomplete", err)
			}
		})
	}
}

func milestoneIssueItem(n int, title string, pr bool) map[string]any {
	item := restIssueItem(n, "closed", "body")
	item["milestone"] = map[string]any{"title": title}
	if pr {
		item["pull_request"] = map[string]any{"url": "x"}
	}
	return item
}

func TestListMilestoneIssuesVerifiedCountsAllItems(t *testing.T) {
	var items []any
	for n := 1; n <= 130; n++ {
		items = append(items, milestoneIssueItem(n, "release/0.1", n%10 == 0))
	}
	gh, calls := routeGH(t, func(args []string) (string, error) {
		if q := restQuery(t, args[1]); q.Get("milestone") != "4" || q.Get("state") != "all" {
			t.Errorf("unexpected query %s", args[1])
		}
		return restPage(t, args[1], items), nil
	})
	ms := MilestoneInfo{Number: 4, Title: "release/0.1", OpenIssues: 30, ClosedIssues: 100}
	got, err := gh.ListMilestoneIssuesVerified(context.Background(), "o", "r", ms)
	if err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 2 || len(got) != 117 || got[0].State != "CLOSED" {
		t.Fatalf("got %d issues after %d calls", len(got), len(*calls))
	}

	ms.ClosedIssues = 101
	if _, err := gh.ListMilestoneIssuesVerified(context.Background(), "o", "r", ms); !errors.Is(err, ErrIncomplete) {
		t.Fatalf("short listing err = %v, want ErrIncomplete", err)
	}
}

func TestListMilestoneIssuesVerifiedRejectsForeignItems(t *testing.T) {
	gh, _ := routeGH(t, func(args []string) (string, error) {
		return restPage(t, args[1], []any{milestoneIssueItem(1, "release/0.2", false)}), nil
	})
	ms := MilestoneInfo{Number: 4, Title: "release/0.1", ClosedIssues: 1}
	if _, err := gh.ListMilestoneIssuesVerified(context.Background(), "o", "r", ms); !errors.Is(err, ErrIncomplete) {
		t.Fatalf("err = %v, want ErrIncomplete", err)
	}
	if _, err := gh.ListMilestoneIssuesVerified(context.Background(), "o", "r", MilestoneInfo{}); err == nil {
		t.Fatal("expected invalid milestone error")
	}
}
