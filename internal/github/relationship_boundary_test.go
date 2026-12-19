package github

import (
	"context"
	"errors"
	"testing"
)

func TestSubIssuesLaterPageFailureDiscardsPartialResults(t *testing.T) {
	lost := errors.New("later page unavailable")
	gh, calls := routeGH(t, func(args []string) (string, error) {
		if argValue(args, "endCursor") == "" {
			return `{"data":{"repository":{"issue":{"subIssues":` +
				connPage("next", node("o/r", 12, "CLOSED")) + `}}}}`, nil
		}
		return "", lost
	})
	got, err := gh.SubIssues(context.Background(), "o", "r", 9)
	if got != nil || !errors.Is(err, lost) {
		t.Fatalf("SubIssues = %v, %v; want error without partial results", got, err)
	}
	if len(*calls) != 2 || argValue((*calls)[1], "endCursor") != "next" {
		t.Fatalf("expected second page request: %v", *calls)
	}
}

// TestBlockingIssuesLaterPageFailureIsIncomplete checks that a failed later
// blockedBy page is returned as an error, not as a partial blocker list, so
// selection defers the issue.
func TestBlockingIssuesLaterPageFailureIsIncomplete(t *testing.T) {
	items := []any{restIssueItem(1, "open", ""), restIssueItem(2, "open", "")}
	gh, calls := blockerRoute(t, items, func(number, cursor string) (string, error) {
		if number == "1" {
			if cursor == "" {
				return blockedByPage(connPage("next", node("o/r", 3, "CLOSED"))), nil
			}
			return "", errors.New("later page unavailable")
		}
		return blockedByPage(connPage("")), nil
	})
	issues, err := gh.OpenIssues(context.Background(), "o", "r")
	if err != nil {
		t.Fatal(err)
	}
	openNums := map[int]bool{1: true, 2: true}
	if _, _, err := gh.BlockingIssues(context.Background(), "o", "r", issues[0], openNums, quietLogger()); err == nil {
		t.Fatal("issue 1: expected incomplete blocker data error")
	}
	if got, _, err := gh.BlockingIssues(context.Background(), "o", "r", issues[1], openNums, quietLogger()); err != nil || got != nil {
		t.Fatalf("issue 2 blockers = %v, %v; want none", got, err)
	}
	for _, call := range *calls {
		if argValue(call, "number") == "1" && argValue(call, "endCursor") == "next" {
			return
		}
	}
	t.Fatalf("later blocker page was not requested: %v", *calls)
}
