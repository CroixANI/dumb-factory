package github

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

func TestFailedCI(t *testing.T) {
	const run = `{"id":7,"run_attempt":2,"workflow_id":4,"head_sha":"abc","head_branch":"work","head_repository":{"full_name":"o/r"},"event":"pull_request","pull_requests":[{"number":9}],"status":"completed","conclusion":"failure"}`
	s := PRSnapshot{Number: 9, HeadSHA: "abc", HeadRefName: "work"}
	for _, tc := range []struct {
		name, runs    string
		count         int
		step, blocked bool
	}{
		{"failed test", run, 1, true, false}, {"billing", run, 1, false, true},
		{"no runner and unreadable annotations", run, 1, false, true},
		{"wrong sha", strings.Replace(run, "abc", "def", 1), 1, false, false},
		{"wrong PR", strings.Replace(run, "number\":9", "number\":8", 1), 1, false, false},
		{"pending", strings.Replace(run, "completed", "in_progress", 1), 1, false, false},
		{"new green run", run + "," + strings.NewReplacer("id\":7", "id\":8", "failure", "success").Replace(run), 2, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := NewClient(func(_ context.Context, args ...string) (string, error) {
				switch strings.Join(args, " ") {
				case "api repos/o/r/actions/runs?event=pull_request&head_sha=abc&per_page=100":
					return fmt.Sprintf(`{"total_count":%d,"workflow_runs":[%s]}`, tc.count, tc.runs), nil
				case "api repos/o/r/actions/runs/7/attempts/2/jobs?per_page=100":
					if tc.step {
						return `{"total_count":1,"jobs":[{"id":42,"name":"linux","conclusion":"failure","steps":[{"name":"test","conclusion":"failure"}]}]}`, nil
					}
					return `{"total_count":1,"jobs":[{"id":42,"conclusion":"failure","steps":[]}]}`, nil
				case "run view 7 --repo o/r --job 42 --log-failed":
					return "TestBad", nil
				case "api repos/o/r/check-runs/42/annotations":
					if tc.name == "no runner and unreadable annotations" {
						return "", fmt.Errorf("HTTP 403")
					}
					return `[{"message":"recent account payments have failed or your spending limit needs to be increased"}]`, nil
				}
				t.Fatalf("unexpected %q", args)
				return "", nil
			})
			f, err := c.FailedCI(context.Background(), "o/r", s)
			if err != nil || (f != nil) != (tc.step || tc.blocked) {
				t.Fatal(f, err)
			}
			if f != nil && (f.Blocked != tc.blocked || f.Infrastructure == tc.step || tc.step && !strings.Contains(f.Evidence, "TestBad")) {
				t.Fatal(f)
			}
		})
	}
}
