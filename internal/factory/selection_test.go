package factory

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"

	"dumb-factory/internal/github"
)

// fakeSource is an offline IssueSource that records every read in order.
type fakeSource struct {
	issues   []github.Issue
	listErr  error
	blockers func(ctx context.Context, issue github.Issue, openNums map[int]bool) ([]string, string, error)
	state    func(ctx context.Context, number int) (int, bool, error)
	calls    []string
}

func (f *fakeSource) OpenIssues(context.Context) ([]github.Issue, error) {
	f.calls = append(f.calls, "list")
	if f.listErr != nil {
		return nil, f.listErr
	}
	return slices.Clone(f.issues), nil
}

func (f *fakeSource) BlockingIssues(ctx context.Context, issue github.Issue, openNums map[int]bool, _ *slog.Logger) ([]string, string, error) {
	f.calls = append(f.calls, fmt.Sprintf("blockers %d", issue.Number))
	if f.blockers == nil {
		return nil, "", nil
	}
	return f.blockers(ctx, issue, openNums)
}

func (f *fakeSource) DispatchState(ctx context.Context, number int) (int, bool, error) {
	f.calls = append(f.calls, fmt.Sprintf("verify %d", number))
	if f.state == nil {
		return 0, true, nil
	}
	return f.state(ctx, number)
}

func quietLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func issueNumbers(issues []github.Issue) []int {
	nums := make([]int, 0, len(issues))
	for _, iss := range issues {
		nums = append(nums, iss.Number)
	}
	return nums
}

func labeled(number int, body string, labels ...string) github.Issue {
	iss := github.Issue{Number: number, Body: body}
	for _, l := range labels {
		iss.Labels = append(iss.Labels, github.Label{Name: l})
	}
	return iss
}

// bodyBlockers fakes the adapter's textual blockers: "Blocked by #N" of an
// open issue.
func bodyBlockers(_ context.Context, issue github.Issue, openNums map[int]bool) ([]string, string, error) {
	var refs []string
	for _, n := range github.BlockedByInBody(issue.Body, openNums) {
		refs = append(refs, fmt.Sprintf("#%d", n))
	}
	if len(refs) == 0 {
		return nil, "", nil
	}
	return refs, "body", nil
}

func TestSelectIssues(t *testing.T) {
	// Listed out of order on purpose: selection ranks by issue number.
	list := []github.Issue{
		labeled(5, ""),
		labeled(1, "", "type:feature"),
		labeled(3, "Blocked by #2"),
		labeled(2, ""),
		labeled(4, "Blocked by #99"),
	}
	tests := []struct {
		name    string
		limit   int
		exclude map[int]bool
		want    []int
	}{
		{name: "limit 1", limit: 1, want: []int{2}},
		{name: "limit larger than eligible", limit: 10, want: []int{2, 4, 5}},
		{name: "limit 2", limit: 2, want: []int{2, 4}},
		{name: "exclude lowest", limit: 2, exclude: map[int]bool{2: true}, want: []int{4, 5}},
		{name: "exclude all", limit: 5, exclude: map[int]bool{2: true, 4: true, 5: true}, want: []int{}},
		{name: "zero limit", limit: 0, want: []int{}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			src := &fakeSource{issues: list, blockers: bodyBlockers}
			got, err := SelectIssues(context.Background(), src, SelectOptions{Logger: quietLogger(), Exclude: tc.exclude}, tc.limit)
			if err != nil {
				t.Fatalf("SelectIssues() error = %v", err)
			}
			if nums := issueNumbers(got); !reflect.DeepEqual(nums, tc.want) {
				t.Errorf("SelectIssues() = %v, want %v", nums, tc.want)
			}
			if tc.limit > 0 {
				if len(src.calls) == 0 || src.calls[0] != "list" {
					t.Errorf("first read = %v, want the issue listing", src.calls)
				}
			} else if len(src.calls) != 0 {
				t.Errorf("zero limit should not read GitHub, got %v", src.calls)
			}
		})
	}
}

// TestSelectIssuesStopsOnCancellation checks that shutdown during a blocker
// query returns the cancellation instead of a partial selection that could be
// dispatched.
func TestSelectIssuesStopsOnCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	src := &fakeSource{
		issues: []github.Issue{labeled(1, ""), labeled(2, ""), labeled(3, "")},
		blockers: func(ctx context.Context, _ github.Issue, _ map[int]bool) ([]string, string, error) {
			cancel() // shutdown arrives while the first blocker query runs
			return nil, "", ctx.Err()
		},
	}
	got, err := SelectIssues(ctx, src, SelectOptions{Logger: quietLogger()}, 3)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if got != nil {
		t.Errorf("returned %v after cancellation, want nil", issueNumbers(got))
	}
	if want := []string{"list", "blockers 1"}; !slices.Equal(src.calls, want) {
		t.Errorf("reads = %v, want to stop after the first blocker query: %v", src.calls, want)
	}
}

// TestSelectIssuesStopsOnCancellationDuringVerification checks that a
// cancellation during fresh-state verification is returned, not treated as an
// unverified issue.
func TestSelectIssuesStopsOnCancellationDuringVerification(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	src := &fakeSource{
		issues: []github.Issue{labeled(1, ""), labeled(2, "")},
		state: func(ctx context.Context, _ int) (int, bool, error) {
			cancel()
			return 0, false, ctx.Err()
		},
	}
	got, err := SelectIssues(ctx, src, SelectOptions{Logger: quietLogger(), Merged: map[int]int{}}, 2)
	if !errors.Is(err, context.Canceled) || got != nil {
		t.Fatalf("SelectIssues = %v, %v; want nil, context.Canceled", issueNumbers(got), err)
	}
	if want := []string{"list", "blockers 1", "verify 1"}; !slices.Equal(src.calls, want) {
		t.Errorf("reads = %v, want %v", src.calls, want)
	}
}

func TestSelectIssuesListErrorPropagates(t *testing.T) {
	lost := errors.New("boom")
	src := &fakeSource{listErr: lost}
	got, err := SelectIssues(context.Background(), src, SelectOptions{Logger: quietLogger()}, 2)
	if !errors.Is(err, lost) || got != nil {
		t.Errorf("SelectIssues = %v, %v; want nil and the listing error", issueNumbers(got), err)
	}
	if want := []string{"list"}; !slices.Equal(src.calls, want) {
		t.Errorf("reads = %v, want %v", src.calls, want)
	}
}

// TestSelectIssuesDefersOnIncompleteBlockers checks that a failed blocker
// read defers only that issue and selection continues with the next one.
func TestSelectIssuesDefersOnIncompleteBlockers(t *testing.T) {
	src := &fakeSource{
		issues: []github.Issue{labeled(1, ""), labeled(2, "")},
		blockers: func(_ context.Context, issue github.Issue, _ map[int]bool) ([]string, string, error) {
			if issue.Number == 1 {
				return nil, "", errors.New("later page unavailable")
			}
			return nil, "", nil
		},
	}
	got, err := SelectIssues(context.Background(), src, SelectOptions{Logger: quietLogger()}, 2)
	if err != nil || !reflect.DeepEqual(issueNumbers(got), []int{2}) {
		t.Fatalf("selected %v, error %v; want only issue 2", issueNumbers(got), err)
	}
}

// TestSelectIssuesCallOrder checks lazy reads, verification after merges,
// reopen counts, exclusions, the label requirement and the decision logs.
func TestSelectIssuesCallOrder(t *testing.T) {
	list := []github.Issue{
		labeled(11, "", "agent:ready"),
		labeled(10, "", "agent:ready"),
		labeled(9, "", "Agent:Ready"),
		labeled(8, "", "agent:ready"),
		labeled(7, "", "agent:ready"),
		labeled(6, "", "agent:ready"),
		labeled(5, "", "agent:ready"),
		labeled(4, "Blocked by #1", "agent:ready"),
		labeled(3, "", "type:task"),
		labeled(2, "", "TYPE:FEATURE"),
		labeled(1, "", "type:feature"),
	}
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
			src := &fakeSource{
				issues: list,
				blockers: func(ctx context.Context, issue github.Issue, openNums map[int]bool) ([]string, string, error) {
					if issue.Number == 5 {
						return nil, "", errors.New("blocker read failed")
					}
					return bodyBlockers(ctx, issue, openNums)
				},
				state: func(_ context.Context, number int) (int, bool, error) {
					switch number {
					case 6:
						return 0, false, github.ErrIncomplete
					case 7:
						return 1, false, nil
					case 9:
						return 2, true, nil
					}
					return 1, true, nil
				},
			}
			var logs bytes.Buffer
			logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
			got, err := SelectIssues(context.Background(), src, SelectOptions{
				Repo: "o/r", RequiredLabel: " agent:ready ", Exclude: map[int]bool{1: true}, Merged: tc.merged, Logger: logger,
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
			if !slices.Equal(src.calls, tc.calls) {
				t.Errorf("reads = %v, want %v", src.calls, tc.calls)
			}
			if tc.limit > 0 {
				for _, want := range []string{
					`level=DEBUG msg="fetched open issues" repo=o/r open_count=11`,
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

// TestGitHubIssuesSelection runs selection through the production adapter
// against a fake gh executable, so no network or credentials are involved.
func TestGitHubIssuesSelection(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake gh is a shell script")
	}
	dir := t.TempDir()
	const script = `#!/bin/sh
case "$*" in
 "api repos/o/r/issues?"*) echo '[{"number":3,"state":"open"},{"number":2,"state":"open"},{"number":1,"state":"open","body":"Blocked by #2"}]' ;;
 *blockedBy*) echo '{"data":{"repository":{"issue":{"blockedBy":{"pageInfo":{"hasNextPage":false},"nodes":[]}}}}}' ;;
 *timelineItems*)
  case "$*" in
   *number=2*) echo '{"data":{"repository":{"issue":{"number":2,"state":"OPEN","timelineItems":{"totalCount":0}}}}}' ;;
   *number=3*) echo '{"data":{"repository":{"issue":{"number":3,"state":"OPEN","timelineItems":{"totalCount":4}}}}}' ;;
   *) exit 1 ;;
  esac ;;
 *) exit 1 ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	got, err := SelectIssues(context.Background(), GitHubIssues{Owner: "o", Repo: "r"},
		SelectOptions{Repo: "o/r", Logger: quietLogger(), Merged: map[int]int{3: 4}}, 3)
	if err != nil {
		t.Fatal(err)
	}
	// #1 is blocked by #2, and #3 was merged at reopen count 4 with no new reopen.
	if nums := issueNumbers(got); !slices.Equal(nums, []int{2}) {
		t.Errorf("selected %v, want [2]", nums)
	}
}

func TestApprovalBeforeAllocation(t *testing.T) {
	labels := []github.Label{{Name: github.ApprovalLabel}}
	src := &fakeSource{issues: []github.Issue{{Number: 1}, {Number: 2, Labels: labels}, {Number: 3, Labels: labels}}}
	opts := SelectOptions{Logger: quietLogger(), Approve: func(_ context.Context, i github.Issue) error {
		if i.Number == 2 {
			return errors.New("approval revoked")
		}
		return nil
	}}
	got, err := SelectIssues(context.Background(), src, opts, 1)
	if err != nil || !slices.Equal(issueNumbers(got), []int{3}) || !slices.Equal(src.calls, []string{"list", "blockers 3"}) {
		t.Fatalf("selection %v calls %v err %v", got, src.calls, err)
	}
}
