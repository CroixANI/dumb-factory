package github

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
)

// stubGH replaces ghRunner with a fake that records the args of every call
// and returns out/err.
func stubGH(t *testing.T, out string, err error) *[][]string {
	t.Helper()
	var calls [][]string
	orig := ghRunner
	ghRunner = func(_ context.Context, args ...string) (string, error) {
		calls = append(calls, append([]string(nil), args...))
		return out, err
	}
	t.Cleanup(func() { ghRunner = orig })
	return &calls
}

func TestGetMilestone(t *testing.T) {
	raw := `{"number": 3, "title": "release/0.0.3", "description": "d", "state": "closed", "open_issues": 1, "closed_issues": 4}`
	calls := stubGH(t, raw, nil)
	got, err := GetMilestone(context.Background(), "o", "r", 3)
	if err != nil {
		t.Fatalf("GetMilestone() error = %v", err)
	}
	want := MilestoneInfo{Number: 3, Title: "release/0.0.3", Description: "d", State: "closed", OpenIssues: 1, ClosedIssues: 4}
	if got != want {
		t.Errorf("got %+v, want %+v", got, want)
	}
	wantArgs := []string{"api", "repos/o/r/milestones/3"}
	if len(*calls) != 1 || !reflect.DeepEqual((*calls)[0], wantArgs) {
		t.Errorf("gh args = %v, want %v", *calls, wantArgs)
	}
}

func TestGetMilestoneErrors(t *testing.T) {
	cases := map[string]struct {
		out string
		err error
	}{
		"gh failure":     {"", errors.New("boom")},
		"empty output":   {"", nil},
		"not json":       {"not json", nil},
		"other number":   {`{"number": 4, "title": "release/x", "state": "open"}`, nil},
		"missing state":  {`{"number": 3, "title": "release/x"}`, nil},
		"missing number": {`{"title": "release/x", "state": "open"}`, nil},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			stubGH(t, tc.out, tc.err)
			if _, err := GetMilestone(context.Background(), "o", "r", 3); err == nil {
				t.Error("expected error")
			}
		})
	}
}

func TestCloseMilestone(t *testing.T) {
	calls := stubGH(t, "{}", nil)
	if err := CloseMilestone(context.Background(), "o", "r", 3); err != nil {
		t.Fatalf("CloseMilestone() error = %v", err)
	}
	want := []string{"api", "repos/o/r/milestones/3", "-X", "PATCH", "-f", "state=closed"}
	if len(*calls) != 1 || !reflect.DeepEqual((*calls)[0], want) {
		t.Errorf("gh args = %v, want %v", *calls, want)
	}

	stubGH(t, "", errors.New("boom"))
	if err := CloseMilestone(context.Background(), "o", "r", 3); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Errorf("expected wrapped error, got %v", err)
	}
}

func TestExtractFeatureChildTasks(t *testing.T) {
	tests := []struct {
		name       string
		feature    Issue
		repoIssues []Issue
		subIssues  []int
		want       []int
	}{
		{
			name:    "checklist items",
			feature: Issue{Number: 9, Body: "## Tasks\n- [ ] #11\n- [x] #10\n  - [X] #12 nested\n* [ ] #13\nSee #14 for context\n"},
			want:    []int{10, 11, 12, 13},
		},
		{
			name:    "part of references",
			feature: Issue{Number: 9},
			repoIssues: []Issue{
				{Number: 10, Body: "Part of #9"},
				{Number: 11, Body: "### Parent Feature\n\npart   of #9\n"},
				{Number: 12, Body: "Part of #90"},
				{Number: 13, Body: "Part of #8"},
			},
			want: []int{10, 11},
		},
		{
			name:      "sub-issues",
			feature:   Issue{Number: 9},
			subIssues: []int{12, 10, 10},
			want:      []int{10, 12},
		},
		{
			name:       "combined sources deduplicated",
			feature:    Issue{Number: 9, Body: "- [x] #10\n- [ ] #11"},
			repoIssues: []Issue{{Number: 11, Body: "Part of #9"}, {Number: 12, Body: "Part of #9"}},
			subIssues:  []int{10, 13},
			want:       []int{10, 11, 12, 13},
		},
		{
			name:       "self reference excluded",
			feature:    Issue{Number: 9, Body: "- [ ] #9\nPart of #9"},
			repoIssues: []Issue{{Number: 9, Body: "- [ ] #9\nPart of #9"}},
			subIssues:  []int{9},
			want:       nil,
		},
		{
			name:    "empty feature",
			feature: Issue{Number: 9, Body: "Draft feature, tasks TBD."},
			want:    nil,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := ExtractFeatureChildTasks(tc.feature, tc.repoIssues, tc.subIssues)
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("ExtractFeatureChildTasks() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestCloseIssueWithComment(t *testing.T) {
	calls := stubGH(t, "", nil)
	if err := CloseIssueWithComment(context.Background(), "o", "r", 9, "All tasks done: #10, #11"); err != nil {
		t.Fatalf("CloseIssueWithComment() error = %v", err)
	}
	want := []string{"issue", "close", "9", "--repo", "o/r", "--comment", "All tasks done: #10, #11"}
	if len(*calls) != 1 || !reflect.DeepEqual((*calls)[0], want) {
		t.Errorf("gh args = %v, want %v", *calls, want)
	}

	calls = stubGH(t, "", nil)
	if err := CloseIssueWithComment(context.Background(), "o", "r", 9, "  "); err != nil {
		t.Fatalf("CloseIssueWithComment() error = %v", err)
	}
	want = []string{"issue", "close", "9", "--repo", "o/r"}
	if !reflect.DeepEqual((*calls)[0], want) {
		t.Errorf("gh args = %v, want %v", (*calls)[0], want)
	}

	stubGH(t, "", errors.New("boom"))
	if err := CloseIssueWithComment(context.Background(), "o", "r", 9, "x"); err == nil || !strings.Contains(err.Error(), "#9") {
		t.Errorf("expected wrapped error, got %v", err)
	}
}

func TestExtractOpenSpecChanges(t *testing.T) {
	tests := []struct {
		name  string
		texts []string
		want  []string
	}{
		{
			name:  "none",
			texts: []string{"", "no references here"},
			want:  nil,
		},
		{
			name: "dedup across texts and sorted",
			texts: []string{
				"- Change: `openspec/changes/milestone-lifecycle-automation/`",
				"see openspec/changes/parallel-worker-slots/design.md and openspec/changes/milestone-lifecycle-automation/tasks.md",
			},
			want: []string{"milestone-lifecycle-automation", "parallel-worker-slots"},
		},
		{
			name:  "case normalized",
			texts: []string{"OpenSpec/Changes/Foo-Bar", "openspec/changes/foo-bar"},
			want:  []string{"foo-bar"},
		},
		{
			name:  "archive ignored",
			texts: []string{"openspec/changes/archive/2026-01-01-old/ and openspec/changes/ARCHIVE and openspec/changes/new-one"},
			want:  []string{"new-one"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := ExtractOpenSpecChanges(tc.texts...)
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("ExtractOpenSpecChanges() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestArchiveBranchName(t *testing.T) {
	if got := ArchiveBranchName(3); got != "spec/archive-milestone-3" {
		t.Errorf("ArchiveBranchName(3) = %q", got)
	}
}
