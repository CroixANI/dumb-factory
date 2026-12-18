package github

import (
	"context"
	"errors"
	"reflect"
	"testing"
)

func TestSubIssuesLaterPageFailureDiscardsPartialResults(t *testing.T) {
	lost := errors.New("later page unavailable")
	calls := routeGH(t, func(args []string) (string, error) {
		if argValue(args, "endCursor") == "" {
			return `{"data":{"repository":{"issue":{"subIssues":` +
				connPage("next", node("o/r", 12, "CLOSED")) + `}}}}`, nil
		}
		return "", lost
	})
	got, err := SubIssues(context.Background(), "o", "r", 9)
	if got != nil || !errors.Is(err, lost) {
		t.Fatalf("SubIssues = %v, %v; want error without partial results", got, err)
	}
	if len(*calls) != 2 || argValue((*calls)[1], "endCursor") != "next" {
		t.Fatalf("expected second page request: %v", *calls)
	}
}

func TestNextWorkableIssuesDefersOnLaterBlockerPageFailure(t *testing.T) {
	items := []any{restIssueItem(1, "open", ""), restIssueItem(2, "open", "")}
	calls := blockerRoute(t, items, func(number, cursor string) (string, error) {
		if number == "1" {
			if cursor == "" {
				return blockedByPage(connPage("next", node("o/r", 3, "CLOSED"))), nil
			}
			return "", errors.New("later page unavailable")
		}
		return blockedByPage(connPage("")), nil
	})
	got, err := NextWorkableIssues(context.Background(), "o", "r", FilterOptions{Logger: quietLogger()}, 2)
	if err != nil || !reflect.DeepEqual(issueNumbers(got), []int{2}) {
		t.Fatalf("selected %v, error %v; want only issue 2", issueNumbers(got), err)
	}
	for _, call := range *calls {
		if argValue(call, "number") == "1" && argValue(call, "endCursor") == "next" {
			return
		}
	}
	t.Fatalf("later blocker page was not requested: %v", *calls)
}
