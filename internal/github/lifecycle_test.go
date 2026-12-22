package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"strings"
	"testing"
)

func stubGH(t *testing.T, out string, err error) (*Client, *[][]string) {
	t.Helper()
	var calls [][]string
	return NewClient(func(_ context.Context, args ...string) (string, error) {
		calls = append(calls, append([]string(nil), args...))
		return out, err
	}), &calls
}

func TestGetMilestone(t *testing.T) {
	raw := `{"number": 3, "title": "release/0.0.3", "description": "d", "state": "closed", "open_issues": 1, "closed_issues": 4}`
	gh, calls := stubGH(t, raw, nil)
	got, err := gh.GetMilestone(context.Background(), "o", "r", 3)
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
			gh, _ := stubGH(t, tc.out, tc.err)
			if _, err := gh.GetMilestone(context.Background(), "o", "r", 3); err == nil {
				t.Error("expected error")
			}
		})
	}
}

func TestCloseMilestone(t *testing.T) {
	gh, calls := stubGH(t, "{}", nil)
	if err := gh.CloseMilestone(context.Background(), "o", "r", 3); err != nil {
		t.Fatalf("CloseMilestone() error = %v", err)
	}
	want := []string{"api", "repos/o/r/milestones/3", "-X", "PATCH", "-f", "state=closed"}
	if len(*calls) != 1 || !reflect.DeepEqual((*calls)[0], want) {
		t.Errorf("gh args = %v, want %v", *calls, want)
	}

	gh, _ = stubGH(t, "", errors.New("boom"))
	if err := gh.CloseMilestone(context.Background(), "o", "r", 3); err == nil || !strings.Contains(err.Error(), "boom") {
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
	gh, calls := stubGH(t, "", nil)
	if err := gh.CloseIssueWithComment(context.Background(), "o", "r", 9, "All tasks done: #10, #11"); err != nil {
		t.Fatalf("CloseIssueWithComment() error = %v", err)
	}
	want := []string{"issue", "close", "9", "--repo", "o/r", "--comment", "All tasks done: #10, #11"}
	if len(*calls) != 1 || !reflect.DeepEqual((*calls)[0], want) {
		t.Errorf("gh args = %v, want %v", *calls, want)
	}

	gh, calls = stubGH(t, "", nil)
	if err := gh.CloseIssueWithComment(context.Background(), "o", "r", 9, "  "); err != nil {
		t.Fatalf("CloseIssueWithComment() error = %v", err)
	}
	want = []string{"issue", "close", "9", "--repo", "o/r"}
	if !reflect.DeepEqual((*calls)[0], want) {
		t.Errorf("gh args = %v, want %v", (*calls)[0], want)
	}

	gh, _ = stubGH(t, "", errors.New("boom"))
	if err := gh.CloseIssueWithComment(context.Background(), "o", "r", 9, "x"); err == nil || !strings.Contains(err.Error(), "#9") {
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

func TestParseArchiveBranch(t *testing.T) {
	tests := map[string]int{
		"spec/archive-milestone-3":                      3,
		"spec/archive-milestone-42":                     42,
		"spec/archive-milestone-":                       0,
		"spec/archive-milestone-0":                      0,
		"spec/archive-milestone--3":                     0,
		"spec/archive-milestone-+3":                     0,
		"spec/archive-milestone-03":                     0,
		"spec/archive-milestone-3-backup":               0,
		"spec/archive-milestone-3/repair":               0,
		"spec/archive-milestone-3 ":                     0,
		"spec/archive-milestone-３":                      0,
		"spec/archive-milestone-9999999999999999999999": 0,
		"Spec/archive-milestone-3":                      0,
		"refs/heads/spec/archive-milestone-3":           0,
	}
	for branch, want := range tests {
		if got := ParseArchiveBranch(branch); got != want {
			t.Errorf("ParseArchiveBranch(%q) = %d, want %d", branch, got, want)
		}
	}
}

func archivePRFixture(number int) map[string]any {
	return map[string]any{
		"id":       124800 + number,
		"number":   number,
		"html_url": fmt.Sprintf("https://github.com/O/R/pull/%d", number),
		"state":    "open",
		"title":    "Archive OpenSpec changes for release/0.0.3",
		"draft":    false,
		"head": map[string]any{
			"label": "O:spec/archive-milestone-3",
			"ref":   "spec/archive-milestone-3",
			"sha":   "36937dff7621c60412573fafa268f39a5cb2c7da",
			"repo":  map[string]any{"id": 6271, "full_name": "O/R"},
		},
		"base": map[string]any{
			"label": "O:main",
			"ref":   "main",
			"repo":  map[string]any{"id": 6271, "full_name": "O/R"},
		},
		"milestone": map[string]any{"id": 8309, "number": 3, "title": "release/0.0.3", "state": "open"},
	}
}

func TestFindOpenArchivePRRepositoryPaths(t *testing.T) {
	const repository = "Org/.GitHub"
	const prURL = "https://github.com/" + repository + "/pull/42"
	lookup := func(t *testing.T, head, base string) (ArchivePR, error) {
		t.Helper()
		pr := archivePRFixture(42)
		pr["html_url"] = prURL
		pr["head"].(map[string]any)["repo"] = map[string]any{"full_name": head}
		pr["base"].(map[string]any)["repo"] = map[string]any{"full_name": base}
		raw, err := json.Marshal([]any{pr})
		if err != nil {
			t.Fatal(err)
		}
		gh, _ := stubGH(t, string(raw), nil)
		return gh.FindOpenArchivePR(context.Background(), "org", ".github", 3)
	}

	if got, err := lookup(t, repository, repository); err != nil || got.URL != prURL {
		t.Fatalf("mixed-case repository: got %+v, %v, want %s", got, err, prURL)
	}
	for _, invalid := range []string{"./.github", "../.github", "org/.", "org/.."} {
		t.Run(invalid, func(t *testing.T) {
			if got, err := lookup(t, invalid, repository); got != (ArchivePR{}) || !errors.Is(err, ErrIncomplete) {
				t.Errorf("head %q: got %+v, %v, want incomplete lookup", invalid, got, err)
			}
			if got, err := lookup(t, repository, invalid); got != (ArchivePR{}) || !errors.Is(err, ErrIncomplete) {
				t.Errorf("base %q: got %+v, %v, want incomplete lookup", invalid, got, err)
			}
		})
	}
}

func TestFindOpenArchivePRIdentity(t *testing.T) {
	withRepo := func(ref string, repo any) map[string]any {
		return map[string]any{"ref": ref, "repo": repo}
	}
	const branch = "spec/archive-milestone-3"
	sameRepo := map[string]any{"full_name": "O/R"}
	tests := []struct {
		name     string
		override map[string]any
		wantURL  string
		wantErr  error
	}{
		{name: "verified", wantURL: "https://github.com/O/R/pull/42"},
		{name: "draft", override: map[string]any{"draft": true}, wantURL: "https://github.com/O/R/pull/42"},
		{name: "foreign head", override: map[string]any{"head": withRepo(branch, map[string]any{"full_name": "fork/r"})}},
		{name: "different milestone branch", override: map[string]any{"head": withRepo("spec/archive-milestone-4", sameRepo)}},
		{name: "noncanonical branch", override: map[string]any{"head": withRepo("spec/archive-milestone-03", sameRepo)}},
		{name: "missing head ref", override: map[string]any{"head": map[string]any{"repo": sameRepo}}, wantErr: ErrIncomplete},
		{name: "deleted head repo", override: map[string]any{"head": withRepo(branch, nil)}, wantErr: ErrArchivePRIdentity},
		{name: "missing head repo", override: map[string]any{"head": map[string]any{"ref": branch}}, wantErr: ErrIncomplete},
		{name: "missing head repo name", override: map[string]any{"head": withRepo(branch, map[string]any{"id": 6271})}, wantErr: ErrIncomplete},
		{name: "missing head SHA", override: map[string]any{"head": withRepo(branch, sameRepo)}, wantErr: ErrIncomplete},
		{name: "invalid head SHA", override: map[string]any{"head": map[string]any{"ref": branch, "repo": sameRepo, "sha": "abc123"}}, wantErr: ErrIncomplete},
		{name: "wrong base", override: map[string]any{"base": withRepo("release", sameRepo)}, wantErr: ErrArchivePRIdentity},
		{name: "missing base", override: map[string]any{"base": nil}, wantErr: ErrIncomplete},
		{name: "missing base repo", override: map[string]any{"base": map[string]any{"ref": "main"}}, wantErr: ErrIncomplete},
		{name: "null base repo", override: map[string]any{"base": withRepo("main", nil)}, wantErr: ErrIncomplete},
		{name: "missing base repo name", override: map[string]any{"base": withRepo("main", map[string]any{"id": 6271})}, wantErr: ErrIncomplete},
		{name: "wrong base repo", override: map[string]any{"base": withRepo("main", map[string]any{"full_name": "fork/r"})}, wantErr: ErrArchivePRIdentity},
		{name: "wrong milestone", override: map[string]any{"milestone": map[string]any{"number": 4}}, wantErr: ErrArchivePRIdentity},
		{
			name: "wrong milestone with invalid base repo",
			override: map[string]any{
				"base":      withRepo("main", map[string]any{"full_name": "o/.."}),
				"milestone": map[string]any{"number": 4},
			},
			wantErr: ErrArchivePRIdentity,
		},
		{name: "no milestone", override: map[string]any{"milestone": nil}, wantErr: ErrArchivePRIdentity},
		{name: "milestone number missing", override: map[string]any{"milestone": map[string]any{"title": "release/0.0.3"}}, wantErr: ErrIncomplete},
		{name: "closed", override: map[string]any{"state": "closed"}, wantErr: ErrArchivePRIdentity},
		{name: "missing state", override: map[string]any{"state": nil}, wantErr: ErrIncomplete},
		{name: "missing PR number", override: map[string]any{"number": nil}, wantErr: ErrIncomplete},
		{name: "missing URL", override: map[string]any{"html_url": ""}, wantErr: ErrIncomplete},
		{name: "wrong URL number", override: map[string]any{"html_url": "https://github.com/O/R/pull/43"}, wantErr: ErrArchivePRIdentity},
		{name: "wrong URL repo", override: map[string]any{"html_url": "https://github.com/O/other/pull/42"}, wantErr: ErrArchivePRIdentity},
		{name: "wrong URL host", override: map[string]any{"html_url": "https://example.com/O/R/pull/42"}, wantErr: ErrArchivePRIdentity},
		{name: "URL with credentials and a query", override: map[string]any{"html_url": "https://fake-user:fake-password@github.com/O/R/pull/42?token=fake-query"}, wantErr: ErrArchivePRIdentity},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pr := archivePRFixture(42)
			maps.Copy(pr, tt.override)
			raw, err := json.Marshal([]any{pr})
			if err != nil {
				t.Fatal(err)
			}
			gh, _ := stubGH(t, string(raw), nil)
			got, err := gh.FindOpenArchivePR(context.Background(), "o", "r", 3)
			var want ArchivePR
			if tt.wantURL != "" {
				want = ArchivePR{
					URL: tt.wantURL, Number: 42, Branch: branch, MilestoneNumber: 3,
					HeadSHA: "36937dff7621c60412573fafa268f39a5cb2c7da",
				}
			}
			if got != want || !errors.Is(err, tt.wantErr) {
				t.Errorf("FindOpenArchivePR() = %+v, %v, want %+v, %v", got, err, want, tt.wantErr)
			}
			if err != nil && (strings.Contains(err.Error(), "fake-password") || strings.Contains(err.Error(), "fake-query")) {
				t.Error("error contains data from the invalid URL")
			}
		})
	}
}
