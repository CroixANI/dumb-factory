package github

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestBlockedByInBody(t *testing.T) {
	open := map[int]bool{
		2: true,
		5: true,
		9: true,
	}

	tests := []struct {
		name string
		body string
		want []int
	}{
		{
			name: "no blockers",
			body: "Regular task description without dependencies.",
			want: nil,
		},
		{
			name: "single open blocker",
			body: "### Dependencies\nBlocked by #5\n",
			want: []int{5},
		},
		{
			name: "case insensitive and multiple blockers with closed and duplicates",
			body: "blocked by #9\nBlocked   by #2\nBlocked by #99\nBLOCKED BY #2",
			want: []int{2, 9},
		},
		{
			name: "only closed blockers",
			body: "Blocked by #1\nBlocked by #3",
			want: nil,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := BlockedByInBody(tc.body, open)
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("BlockedByInBody() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestIssueDiscoveryCallOrder(t *testing.T) {
	const issues = `[
  {"number":11,"labels":[{"name":"agent:ready"}]},
  {"number":10,"labels":[{"name":"agent:ready"}]},
  {"number":9,"labels":[{"name":"Agent:Ready"}]},
  {"number":8,"labels":[{"name":"agent:ready"}]},
  {"number":7,"labels":[{"name":"agent:ready"}]},
  {"number":6,"labels":[{"name":"agent:ready"}]},
  {"number":5,"labels":[{"name":"agent:ready"}]},
  {"number":4,"labels":[{"name":"agent:ready"}],"body":"Blocked by #1"},
  {"number":3,"labels":[{"name":"type:task"}]},
  {"number":2,"labels":[{"name":"TYPE:FEATURE"}]},
  {"number":1,"labels":[{"name":"type:feature"}]}
]`
	tests := []struct {
		name   string
		merged map[int]int
		limit  int
		calls  []string
		want   []int
		counts []int
	}{
		{
			name:   "fresh verification and reopen after merge",
			merged: map[int]int{8: 1, 9: 1},
			limit:  2,
			calls: []string{
				"list", "blockers 4", "blockers 5", "blockers 6", "verify 6",
				"blockers 7", "verify 7", "blockers 8", "verify 8",
				"blockers 9", "verify 9", "blockers 10", "verify 10",
			},
			want:   []int{9, 10},
			counts: []int{2, 1},
		},
		{
			name:   "empty merge history still verifies fresh state",
			merged: map[int]int{},
			limit:  1,
			calls: []string{
				"list", "blockers 4", "blockers 5", "blockers 6", "verify 6",
				"blockers 7", "verify 7", "blockers 8", "verify 8",
			},
			want:   []int{8},
			counts: []int{1},
		},
		{
			name:   "nil merge history skips fresh verification",
			limit:  1,
			calls:  []string{"list", "blockers 4", "blockers 5", "blockers 6"},
			want:   []int{6},
			counts: []int{0},
		},
		{name: "negative limit", limit: -1},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var calls []string
			routeGH(t, func(args []string) (string, error) {
				if isIssueList(args) {
					calls = append(calls, "list")
					return issues, nil
				}
				number := argValue(args, "number")
				query := argValue(args, "query")
				switch {
				case strings.Contains(query, "blockedBy"):
					calls = append(calls, "blockers "+number)
					if number == "5" {
						return "", errors.New("blocker read failed")
					}
					return blockedByPage(connPage("")), nil
				case strings.Contains(query, "timelineItems"):
					calls = append(calls, "verify "+number)
					if number == "6" {
						return `{"data":{"repository":{"issue":null}}}`, nil
					}
					state, count := "OPEN", 1
					if number == "7" {
						state = "CLOSED"
					}
					if number == "9" {
						count = 2
					}
					return fmt.Sprintf(`{"data":{"repository":{"issue":{"number":%s,"state":%q,"timelineItems":{"totalCount":%d}}}}}`,
						number, state, count), nil
				default:
					t.Fatalf("unexpected gh call: %v", args)
					return "", nil
				}
			})
			var logs bytes.Buffer
			logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
			got, err := NextWorkableIssues(context.Background(), "o", "r", FilterOptions{
				RequiredLabel: " agent:ready ", Exclude: map[int]bool{1: true}, Merged: tc.merged, Logger: logger,
			}, tc.limit)
			if err != nil {
				t.Fatal(err)
			}
			if tc.limit < 1 && got != nil {
				t.Errorf("selected %v, want nil for nonpositive limit", got)
			}
			if nums := issueNumbers(got); !slices.Equal(nums, tc.want) {
				t.Errorf("selected %v, want %v", nums, tc.want)
			}
			var counts []int
			for _, iss := range got {
				counts = append(counts, iss.ReopenCount)
			}
			if !slices.Equal(counts, tc.counts) {
				t.Errorf("reopen counts = %v, want %v", counts, tc.counts)
			}
			if !slices.Equal(calls, tc.calls) {
				t.Errorf("gh calls = %v, want %v", calls, tc.calls)
			}
			if tc.limit > 0 {
				for _, want := range []string{
					`level=DEBUG msg="skipping excluded issue" issue=1`,
					`level=DEBUG msg="skipping issue" issue=2 title="" labels=[TYPE:FEATURE] reason="parent feature (type:feature)"`,
					`level=DEBUG msg="skipping issue" issue=3 title="" labels=[type:task] reason="missing required label agent:ready"`,
					`level=INFO msg="skipping blocked issue" issue=4 title="" blocked_by=[#1] source=body`,
					`level=WARN msg="blocker data incomplete; deferring issue" issue=5`,
				} {
					if !strings.Contains(logs.String(), want) {
						t.Errorf("missing log %q in:\n%s", want, logs.String())
					}
				}
			}
		})
	}
}

func TestMergeUniqueInts(t *testing.T) {
	got := mergeUniqueInts([]int{5, 2}, []int{2, 9, 5})
	want := []int{2, 5, 9}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("mergeUniqueInts() = %v, want %v", got, want)
	}
}
