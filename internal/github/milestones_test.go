package github

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

func milestoneFixture(number int, title string) map[string]any {
	return map[string]any{
		"number": number, "title": title, "state": "closed", "open_issues": 0, "closed_issues": 3,
		"closed_at": "2026-12-02T10:00:00Z", "html_url": "https://github.com/Example-Org/Widget-App/milestone/" + strconv.Itoa(number),
		"description": "private notes",
	}
}

func assignedIssue(number int) map[string]any {
	return map[string]any{"number": number, "state": "closed"}
}

func assignedPullRequest(number int, mergedAt any) map[string]any {
	return map[string]any{"number": number, "state": "closed", "pull_request": map[string]any{
		"html_url": "https://github.com/Example-Org/Widget-App/pull/" + strconv.Itoa(number), "merged_at": mergedAt,
	}}
}

func TestListReleaseMilestonesPaginatesAndKeepsReleases(t *testing.T) {
	var all []any
	for i := 1; i <= 120; i++ {
		title := "backlog " + strconv.Itoa(i)
		if i > 90 {
			title = "release/0.0." + strconv.Itoa(i) + " Notes"
		}
		all = append(all, milestoneFixture(i, title))
	}
	all[119].(map[string]any)["state"], all[119].(map[string]any)["closed_at"] = "open", nil
	c, calls := routeGH(t, func(args []string) (string, error) {
		if len(args) != 2 || !strings.HasPrefix(args[1], "repos/Example-Org/Widget-App/milestones?state=all&") {
			return "", fmt.Errorf("unexpected gh call %v", args)
		}
		return restPage(t, args[1], all), nil
	})
	got, err := c.ListReleaseMilestones(context.Background(), "Example-Org", "Widget-App")
	if err != nil || len(got) != 30 || len(*calls) != 2 {
		t.Fatalf("got %d milestones in %d calls, %v", len(got), len(*calls), err)
	}
	closedAt := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	want := ReleaseMilestone{
		Number: 91, Title: "release/0.0.91 Notes", State: "closed", ClosedIssues: 3, ClosedAt: &closedAt,
		URL: "https://github.com/Example-Org/Widget-App/milestone/91",
	}
	if !reflect.DeepEqual(got[0], want) {
		t.Errorf("first milestone = %+v, want %+v", got[0], want)
	}
	if last := got[29]; last.State != "open" || last.ClosedAt != nil {
		t.Errorf("open milestone = %+v", last)
	}
}

func TestListReleaseMilestonesRejectsIncompleteListings(t *testing.T) {
	for _, key := range []string{"number", "title", "state", "open_issues", "closed_issues"} {
		item := milestoneFixture(4, "release/0.0.4")
		delete(item, key)
		c, _ := routeGH(t, func(args []string) (string, error) {
			return restPage(t, args[1], []any{milestoneFixture(3, "release/0.0.3"), item}), nil
		})
		if got, err := c.ListReleaseMilestones(context.Background(), "o", "r"); !errors.Is(err, ErrIncomplete) || got != nil {
			t.Errorf("milestone without %s = %+v, %v", key, got, err)
		}
	}
	var all []any
	for i := 1; i <= 100; i++ {
		all = append(all, milestoneFixture(i, "release/0.0."+strconv.Itoa(i)))
	}
	c, _ := routeGH(t, failedSecondPage(t, all, "gh: API rate limit exceeded (HTTP 403)"))
	if got, err := c.ListReleaseMilestones(context.Background(), "o", "r"); !errors.Is(err, ErrRateLimited) || got != nil {
		t.Errorf("failed second page = %d milestones, %v", len(got), err)
	}
}

func failedSecondPage(t *testing.T, all []any, message string) func([]string) (string, error) {
	return func(args []string) (string, error) {
		if restQuery(t, args[1]).Get("page") == "2" {
			return "", errors.New("exit status 1: " + message)
		}
		return restPage(t, args[1], all), nil
	}
}

func TestListMergedMilestonePullRequestsPaginatesAndSkipsOtherItems(t *testing.T) {
	var all []any
	for i := 1; i <= 130; i++ {
		switch i % 3 {
		case 0:
			all = append(all, assignedIssue(i))
		case 1:
			all = append(all, assignedPullRequest(i, "2026-12-01T10:00:00Z"))
		default:
			all = append(all, assignedPullRequest(i, nil))
		}
	}
	c, calls := routeGH(t, func(args []string) (string, error) {
		q := restQuery(t, args[1])
		if !strings.HasPrefix(args[1], "repos/Example-Org/Widget-App/issues?") || q.Get("state") != "all" ||
			q.Get("milestone") != "7" || q.Get("sort") != "created" || q.Get("direction") != "asc" {
			return "", fmt.Errorf("unexpected gh call %v", args)
		}
		return restPage(t, args[1], all), nil
	})
	got, err := c.ListMergedMilestonePullRequests(context.Background(), "Example-Org", "Widget-App", 7, 130)
	if err != nil || len(got) != 44 || len(*calls) != 2 {
		t.Fatalf("got %d pull requests in %d calls, %v", len(got), len(*calls), err)
	}
	want := MergedPullRequest{Number: 130, URL: "https://github.com/Example-Org/Widget-App/pull/130", MergedAt: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)}
	if got[43] != want {
		t.Errorf("last pull request = %+v, want %+v", got[43], want)
	}
}

func TestListMergedMilestonePullRequestsReportsAnEmptyRelease(t *testing.T) {
	for name, items := range map[string][]any{"no items": {}, "nothing merged": {assignedIssue(1), assignedPullRequest(2, nil)}} {
		c, _ := routeGH(t, func(args []string) (string, error) { return restPage(t, args[1], items), nil })
		got, err := c.ListMergedMilestonePullRequests(context.Background(), "o", "r", 7, len(items))
		if err != nil || got == nil || len(got) != 0 {
			t.Errorf("%s = %#v, %v, want a known empty list", name, got, err)
		}
	}
}

func TestListMergedMilestonePullRequestsRejectsIncompleteReads(t *testing.T) {
	merged := assignedPullRequest(1, "2026-12-01T10:00:00Z")
	withoutMergedAt := map[string]any{"number": 2, "pull_request": map[string]any{"html_url": "https://github.com/o/r/pull/2"}}
	withoutLink := map[string]any{"number": 2, "pull_request": map[string]any{"merged_at": "2026-12-01T10:00:00Z"}}
	cases := map[string]struct {
		items    []any
		assigned int
	}{
		"missing merged_at": {[]any{merged, withoutMergedAt}, 2},
		"invalid merged_at": {[]any{merged, assignedPullRequest(2, "yesterday")}, 2},
		"missing link":      {[]any{merged, withoutLink}, 2},
		"missing number":    {[]any{merged, map[string]any{"state": "open"}}, 2},
		"short read":        {[]any{merged}, 2},
		"repeated item":     {[]any{merged, merged}, 2},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			c, _ := routeGH(t, func(args []string) (string, error) { return restPage(t, args[1], tc.items), nil })
			got, err := c.ListMergedMilestonePullRequests(context.Background(), "o", "r", 7, tc.assigned)
			if !errors.Is(err, ErrIncomplete) || got != nil {
				t.Errorf("read = %+v, %v", got, err)
			}
		})
	}
	var all []any
	for i := 1; i <= 100; i++ {
		all = append(all, assignedPullRequest(i, "2026-12-01T10:00:00Z"))
	}
	c, _ := routeGH(t, failedSecondPage(t, all, "gh: Server Error (HTTP 500)"))
	if got, err := c.ListMergedMilestonePullRequests(context.Background(), "o", "r", 7, 101); err == nil || got != nil {
		t.Errorf("failed second page = %d pull requests, %v", len(got), err)
	}
}
