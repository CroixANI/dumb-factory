package github

import (
	"context"
	"errors"
	"reflect"
	"testing"
)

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
