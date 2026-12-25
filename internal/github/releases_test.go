package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"
)

func releaseItem(id int) map[string]any {
	return map[string]any{
		"id": id, "tag_name": "release/0.0." + strconv.Itoa(id), "draft": false, "prerelease": false,
		"created_at": "2026-12-01T10:00:00Z", "published_at": "2026-12-01T10:05:00Z",
		"html_url": "https://github.com/o/r/releases/tag/release/0.0." + strconv.Itoa(id), "body": "secret notes",
	}
}

func runItem(id, attempt int) map[string]any {
	return map[string]any{
		"id": id, "run_attempt": attempt, "workflow_id": 9, "path": ".github/workflows/release.yml",
		"name": "Release", "display_title": "Release | release/0.0.1", "event": "push",
		"head_branch": "release/0.0.1", "head_sha": "abc", "status": "completed", "conclusion": "failure",
		"created_at": "2026-12-01T10:00:00Z", "run_started_at": "2026-12-01T10:00:05Z",
		"updated_at": "2026-12-01T10:03:00Z", "html_url": "https://github.com/o/r/actions/runs/" + strconv.Itoa(id),
	}
}

func runsPage(t *testing.T, total int, items []any) string {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"total_count": total, "workflow_runs": items})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestListReleasesPaginates(t *testing.T) {
	var all []any
	for i := 1; i <= 150; i++ {
		all = append(all, releaseItem(i))
	}
	c, calls := routeGH(t, func(args []string) (string, error) {
		if args[0] != "api" || !strings.HasPrefix(args[1], "repos/o/r/releases?") {
			return "", fmt.Errorf("unexpected gh call %v", args)
		}
		return restPage(t, args[1], all), nil
	})
	got, err := c.ListReleases(context.Background(), "o", "r")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 150 || len(*calls) != 2 {
		t.Fatalf("got %d releases in %d calls", len(got), len(*calls))
	}
	last := got[149]
	if last.ID != 150 || last.Tag != "release/0.0.150" || last.PublishedAt == nil ||
		!last.PublishedAt.Equal(time.Date(2026, 12, 1, 10, 5, 0, 0, time.UTC)) {
		t.Errorf("last release = %+v", last)
	}
}

func TestListReleasesRejectsInvalidAndFailedPages(t *testing.T) {
	c, _ := routeGH(t, func([]string) (string, error) { return `[{"id": 1, "tag_name": ""}]`, nil })
	if got, err := c.ListReleases(context.Background(), "o", "r"); !errors.Is(err, ErrIncomplete) || got != nil {
		t.Errorf("invalid release = %+v, %v", got, err)
	}
	var all []any
	for i := 1; i <= 100; i++ {
		all = append(all, releaseItem(i))
	}
	c, _ = routeGH(t, func(args []string) (string, error) {
		if restQuery(t, args[1]).Get("page") == "2" {
			return "", errors.New("exit status 1: gh: Resource not accessible by integration (HTTP 403)")
		}
		return restPage(t, args[1], all), nil
	})
	got, err := c.ListReleases(context.Background(), "o", "r")
	if !errors.Is(err, ErrForbidden) || got != nil {
		t.Errorf("failed second page = %d releases, %v", len(got), err)
	}
}

func TestListWorkflowRunsPaginatesObjectPages(t *testing.T) {
	var all []any
	for i := 1; i <= 120; i++ {
		all = append(all, runItem(i, 1+i%2))
	}
	c, calls := routeGH(t, func(args []string) (string, error) {
		path, _, _ := strings.Cut(args[1], "?")
		if path != "repos/o/r/actions/workflows/release.yml/runs" {
			return "", fmt.Errorf("unexpected gh call %v", args)
		}
		page, _ := strconv.Atoi(restQuery(t, args[1]).Get("page"))
		start, end := min((page-1)*restPerPage, len(all)), min(page*restPerPage, len(all))
		return runsPage(t, len(all), all[start:end]), nil
	})
	got, err := c.ListWorkflowRuns(context.Background(), "o", "r", ReleaseWorkflowFile)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 120 || len(*calls) != 2 {
		t.Fatalf("got %d runs in %d calls", len(got), len(*calls))
	}
	r := got[0]
	if r.RunID != 1 || r.Attempt != 2 || r.WorkflowID != 9 || r.DisplayTitle != "Release | release/0.0.1" ||
		r.HeadBranch != "release/0.0.1" || r.Conclusion != "failure" || r.StartedAt == nil {
		t.Errorf("first run = %+v", r)
	}
}

func TestListWorkflowRunsDetectsIncompleteListings(t *testing.T) {
	full := make([]any, 0, restPerPage)
	for i := 1; i <= restPerPage; i++ {
		full = append(full, runItem(i, 1))
	}
	tests := map[string]func(page int) string{
		"missing total": func(int) string { return `{"workflow_runs": []}` },
		"missing list":  func(int) string { return `{"total_count": 0}` },
		"short read":    func(int) string { return runsPage(t, 3, []any{runItem(1, 1)}) },
		"invalid run":   func(int) string { return runsPage(t, 1, []any{map[string]any{"id": 4, "run_attempt": 1}}) },
		"no id":         func(int) string { return runsPage(t, 1, []any{map[string]any{"run_attempt": 1}}) },
		"shifted page": func(page int) string {
			if page == 1 {
				return runsPage(t, 101, full)
			}
			return runsPage(t, 102, []any{runItem(100, 1)})
		},
	}
	for name, page := range tests {
		t.Run(name, func(t *testing.T) {
			c, _ := routeGH(t, func(args []string) (string, error) {
				n, _ := strconv.Atoi(restQuery(t, args[1]).Get("page"))
				return page(n), nil
			})
			got, err := c.ListWorkflowRuns(context.Background(), "o", "r", ReleaseWorkflowFile)
			if !errors.Is(err, ErrIncomplete) || got != nil {
				t.Errorf("ListWorkflowRuns = %d runs, %v", len(got), err)
			}
		})
	}
}

func TestListWorkflowRunsReportsMissingWorkflow(t *testing.T) {
	c, _ := routeGH(t, func([]string) (string, error) {
		return "", errors.New("exit status 1: gh: Not Found (HTTP 404)")
	})
	_, err := c.ListWorkflowRuns(context.Background(), "o", "r", ReleaseWorkflowFile)
	if !errors.Is(err, ErrNotFound) || !strings.Contains(err.Error(), "Not Found (HTTP 404)") {
		t.Errorf("err = %v", err)
	}
}

func TestGetWorkflowRunAttempt(t *testing.T) {
	c, calls := routeGH(t, func([]string) (string, error) {
		raw, err := json.Marshal(runItem(7, 1))
		return string(raw), err
	})
	got, err := c.GetWorkflowRunAttempt(context.Background(), "o", "r", 7, 1)
	if err != nil || got.RunID != 7 || got.Attempt != 1 {
		t.Fatalf("attempt = %+v, %v", got, err)
	}
	if (*calls)[0][1] != "repos/o/r/actions/runs/7/attempts/1" {
		t.Errorf("calls = %v", *calls)
	}
	if _, err := c.GetWorkflowRunAttempt(context.Background(), "o", "r", 7, 2); !errors.Is(err, ErrIncomplete) {
		t.Errorf("mismatched attempt err = %v", err)
	}
	c, _ = routeGH(t, func([]string) (string, error) { return "{", nil })
	if _, err := c.GetWorkflowRunAttempt(context.Background(), "o", "r", 7, 1); !errors.Is(err, ErrIncomplete) {
		t.Errorf("undecodable attempt err = %v", err)
	}
	c, _ = routeGH(t, func([]string) (string, error) { return "", errors.New("exit status 1: gh: Not Found (HTTP 404)") })
	if _, err := c.GetWorkflowRunAttempt(context.Background(), "o", "r", 7, 1); !errors.Is(err, ErrNotFound) {
		t.Errorf("expired attempt err = %v", err)
	}
}

func TestClassifyAPIError(t *testing.T) {
	tests := []struct {
		msg  string
		want error
	}{
		{"exit status 1: gh: API rate limit exceeded for user ID 1. (HTTP 403)", ErrRateLimited},
		{"exit status 1: gh: You have exceeded a secondary rate limit (HTTP 403)", ErrRateLimited},
		{"exit status 1: gh: Too Many Requests (HTTP 429)", ErrRateLimited},
		{"exit status 1: gh: Resource not accessible by integration (HTTP 403)", ErrForbidden},
		{"exit status 1: gh: Bad credentials (HTTP 401)", ErrForbidden},
		{"exit status 1: gh: Not Found (HTTP 404)", ErrNotFound},
		{"exit status 1: gh: Server Error (HTTP 500)", nil},
	}
	kinds := []error{ErrRateLimited, ErrForbidden, ErrNotFound}
	for _, tt := range tests {
		base := errors.New(tt.msg)
		got := classifyAPIError(base)
		if got.Error() != tt.msg || !errors.Is(got, base) {
			t.Errorf("%q: classified error %q lost the original", tt.msg, got)
		}
		for _, kind := range kinds {
			if errors.Is(got, kind) != errors.Is(tt.want, kind) {
				t.Errorf("%q: errors.Is(%v) = %v", tt.msg, kind, errors.Is(got, kind))
			}
		}
	}
	canceled := fmt.Errorf("gh: Not Found (HTTP 404): %w", context.Canceled)
	if errors.Is(classifyAPIError(canceled), ErrNotFound) {
		t.Error("cancellation classified as a GitHub response")
	}
	if classifyAPIError(nil) != nil {
		t.Error("nil error classified")
	}
}
