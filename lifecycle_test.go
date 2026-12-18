package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/factory"
	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
)

// fakeLifecycle records lifecycle side effects and serves canned responses.
type fakeLifecycle struct {
	issues          []github.Issue
	related         map[int][]github.RelatedIssue
	subIssueErr     map[int]error
	milestones      []github.MilestoneInfo
	milestoneIssues map[string][]github.Issue
	// milestoneIssuesErr fails every Milestone issue listing.
	milestoneIssuesErr error
	existing           map[string]bool
	openArchivePR      string
	archiveErr         error
	archiveURL         string
	outcome            runner.PROutcome
	// refreshed overrides getMilestone results by number; otherwise the
	// listed milestone is returned.
	refreshed  map[int]github.MilestoneInfo
	refreshErr error
	// keepAfterMerge lists changes still on origin/main after a merge; every
	// other existing change is removed when an archive PR merges.
	keepAfterMerge map[string]bool
	// afterMerge, when set, mutates state after an archive PR merges.
	afterMerge func()
	// issuesErr fails listMilestoneIssues after the given number of calls.
	issuesErrAfter int
	issuesErr      error
	issuesCalls    int
	// syncErr fails syncOriginMain after the given number of calls.
	syncErrAfter int
	syncErr      error
	// onArchive, when set, replaces the canned archive result and receives
	// the post-pause recheck.
	onArchive func(ctx context.Context, resume archiveResumeFunc) (github.ArchivePR, error)

	closedIssues     map[int]string
	closedMilestones []int
	syncs            int
	archiveRuns      int
	archiveChanges   []string
	waited           []string
}

func (f *fakeLifecycle) manager(t *testing.T, features, milestone, archive bool) *lifecycleManager {
	t.Helper()
	f.closedIssues = map[int]string{}
	return &lifecycleManager{
		autoCloseFeatures:   features,
		autoCloseMilestone:  milestone,
		autoArchiveOpenSpec: archive,
		poll:                time.Minute,
		logger:              discardLogger(),
		owner:               "o",
		repo:                "r",
		now:                 func() time.Time { return time.Unix(1000, 0) },
		deps: lifecycleDeps{
			listAllIssues: func(context.Context) ([]github.Issue, error) { return f.issues, nil },
			subIssues: func(_ context.Context, n int) ([]github.RelatedIssue, error) {
				if err := f.subIssueErr[n]; err != nil {
					return nil, err
				}
				if s, ok := f.related[n]; ok {
					return s, nil
				}
				return nil, fmt.Errorf("subIssues: %w", github.ErrUnsupported)
			},
			closeIssue: func(_ context.Context, n int, comment string) error {
				f.closedIssues[n] = comment
				return nil
			},
			listMilestones: func(context.Context) ([]github.MilestoneInfo, error) { return f.milestones, nil },
			getMilestone: func(_ context.Context, n int) (github.MilestoneInfo, error) {
				if f.refreshErr != nil {
					return github.MilestoneInfo{}, f.refreshErr
				}
				if ms, ok := f.refreshed[n]; ok {
					return ms, nil
				}
				for _, ms := range f.milestones {
					if ms.Number == n {
						return ms, nil
					}
				}
				return github.MilestoneInfo{}, errors.New("not found")
			},
			listMilestoneIssues: func(_ context.Context, ms github.MilestoneInfo) ([]github.Issue, error) {
				f.issuesCalls++
				if f.milestoneIssuesErr != nil {
					return nil, f.milestoneIssuesErr
				}
				if f.issuesErr != nil && f.issuesCalls > f.issuesErrAfter {
					return nil, f.issuesErr
				}
				if issues, ok := f.milestoneIssues[ms.Title]; ok {
					return issues, nil
				}
				// Default: one closed task so the milestone stays complete.
				return []github.Issue{task(100, "CLOSED", "")}, nil
			},
			closeMilestone: func(_ context.Context, n int) error {
				f.closedMilestones = append(f.closedMilestones, n)
				return nil
			},
			syncOriginMain: func(context.Context) error {
				f.syncs++
				if f.syncErr != nil && f.syncs > f.syncErrAfter {
					return f.syncErr
				}
				return nil
			},
			changeExists: func(_ context.Context, name string) (bool, error) {
				return f.existing[name], nil
			},
			listOpenPRs: func(context.Context) ([]github.PullRequest, error) { return nil, nil },
			findArchivePR: func(_ context.Context, n int) (github.ArchivePR, error) {
				return testArchivePR(f.openArchivePR, n), nil
			},
			runArchive: func(ctx context.Context, ms github.MilestoneInfo, changes []string, resume archiveResumeFunc) (github.ArchivePR, error) {
				f.archiveRuns++
				f.archiveChanges = changes
				if f.onArchive != nil {
					return f.onArchive(ctx, resume)
				}
				return testArchivePR(f.archiveURL, ms.Number), f.archiveErr
			},
			waitForMerge: func(_ context.Context, pr github.ArchivePR) runner.PROutcome {
				f.waited = append(f.waited, pr.URL)
				if f.outcome == runner.PRMerged {
					for name := range f.existing {
						if !f.keepAfterMerge[name] {
							delete(f.existing, name)
						}
					}
					if f.afterMerge != nil {
						f.afterMerge()
					}
				}
				return f.outcome
			},
		},
	}
}

func testArchivePR(prURL string, milestone int) github.ArchivePR {
	if prURL == "" {
		return github.ArchivePR{}
	}
	_, number, err := runner.ParsePRURL(prURL)
	if err != nil {
		panic(err)
	}
	return github.ArchivePR{
		URL: prURL, Number: number, Branch: github.ArchiveBranchName(milestone),
		HeadSHA: publishedSHA(0), MilestoneNumber: milestone,
	}
}

func feature(n int, state, body string) github.Issue {
	return github.Issue{Number: n, State: state, Body: body, Labels: []github.Label{{Name: featureLabel}}}
}

func task(n int, state, body string) github.Issue {
	return github.Issue{Number: n, State: state, Body: body, Labels: []github.Label{{Name: "type:task"}}}
}

func TestLifecycleFeatureAutoClose(t *testing.T) {
	f := &fakeLifecycle{
		issues: []github.Issue{
			feature(9, "OPEN", "- [x] #10\n"),
			task(10, "CLOSED", ""),
			task(11, "CLOSED", "Part of #9"),
			task(12, "CLOSED", ""),
		},
		related: map[int][]github.RelatedIssue{9: {{Repo: "o/r", Number: 12, State: "CLOSED"}}},
	}
	m := f.manager(t, true, false, false)
	if !m.onIdle(context.Background()).Changed {
		t.Fatal("onIdle should report a state change")
	}
	comment, ok := f.closedIssues[9]
	if !ok {
		t.Fatalf("feature #9 not closed: %v", f.closedIssues)
	}
	for _, want := range []string{"#10", "#11", "#12"} {
		if !strings.Contains(comment, want) {
			t.Errorf("comment missing %s: %q", want, comment)
		}
	}
	if len(f.closedIssues) != 1 {
		t.Errorf("unexpected closures: %v", f.closedIssues)
	}
}

// TestLifecycleFeatureSubIssueFailureKeepsOpen checks that a transient
// sub-issue query failure defers closure even when textual children are all
// closed, while an unsupported relationship falls back to textual children.
func TestLifecycleFeatureSubIssueFailureKeepsOpen(t *testing.T) {
	issues := []github.Issue{
		feature(9, "OPEN", "- [x] #10\n"),
		task(10, "CLOSED", ""),
	}

	f := &fakeLifecycle{issues: issues, subIssueErr: map[int]error{9: errors.New("HTTP 502")}}
	m := f.manager(t, true, false, false)
	if m.onIdle(context.Background()).Changed || len(f.closedIssues) != 0 {
		t.Errorf("feature closed despite failed sub-issue query: %v", f.closedIssues)
	}

	f = &fakeLifecycle{issues: issues, subIssueErr: map[int]error{9: fmt.Errorf("x: %w", github.ErrIncomplete)}}
	m = f.manager(t, true, false, false)
	if m.onIdle(context.Background()).Changed || len(f.closedIssues) != 0 {
		t.Errorf("feature closed despite incomplete sub-issues: %v", f.closedIssues)
	}

	f = &fakeLifecycle{issues: issues} // default: unsupported
	m = f.manager(t, true, false, false)
	if !m.onIdle(context.Background()).Changed || f.closedIssues[9] == "" {
		t.Errorf("feature with unsupported sub-issues and closed textual children not closed: %v", f.closedIssues)
	}
}

// TestLifecycleFeatureLatePageChildKeepsOpen checks that a child discovered
// only on a late issue page ("Part of #F") or as a native sub-issue keeps the
// Feature open, and that a sub-issue in another repository is judged by its
// own state rather than by a same-numbered local issue.
func TestLifecycleFeatureLatePageChildKeepsOpen(t *testing.T) {
	issues := []github.Issue{feature(9, "OPEN", "- [x] #10\n"), task(10, "CLOSED", "")}
	for n := 11; n < 260; n++ {
		issues = append(issues, task(n, "CLOSED", ""))
	}
	issues = append(issues, task(260, "OPEN", "Part of #9"))
	f := &fakeLifecycle{issues: issues, related: map[int][]github.RelatedIssue{9: {}}}
	m := f.manager(t, true, false, false)
	if m.onIdle(context.Background()).Changed || len(f.closedIssues) != 0 {
		t.Errorf("feature closed with open late-page child: %v", f.closedIssues)
	}

	f = &fakeLifecycle{
		issues: []github.Issue{feature(9, "OPEN", "- [x] #10\n"), task(10, "CLOSED", ""), task(12, "CLOSED", "")},
		related: map[int][]github.RelatedIssue{9: {
			{Repo: "O/R", Number: 10, State: "CLOSED"},
			{Repo: "other/repo", Number: 12, State: "OPEN"},
		}},
	}
	m = f.manager(t, true, false, false)
	if m.onIdle(context.Background()).Changed || len(f.closedIssues) != 0 {
		t.Errorf("feature closed with open cross-repository sub-issue: %v", f.closedIssues)
	}

	f.related[9][1].State = "CLOSED"
	m = f.manager(t, true, false, false)
	if !m.onIdle(context.Background()).Changed {
		t.Fatal("feature with all children closed should close")
	}
	if c := f.closedIssues[9]; !strings.Contains(c, "\n- other/repo#12\n") || strings.Contains(c, "\n- #12\n") {
		t.Errorf("comment should list the qualified foreign sub-issue only: %q", c)
	}
}

func TestLifecycleFeatureOpenChildKeepsOpen(t *testing.T) {
	f := &fakeLifecycle{
		issues: []github.Issue{
			feature(9, "OPEN", "- [x] #10\n- [ ] #11\n"),
			task(10, "CLOSED", ""),
			task(11, "OPEN", ""),
		},
	}
	m := f.manager(t, true, false, false)
	if m.onIdle(context.Background()).Changed {
		t.Error("onIdle should not report a change")
	}
	if len(f.closedIssues) != 0 {
		t.Errorf("feature closed with open child: %v", f.closedIssues)
	}
}

func TestLifecycleFeatureUnknownChildKeepsOpen(t *testing.T) {
	f := &fakeLifecycle{issues: []github.Issue{feature(9, "OPEN", "- [x] #500\n")}}
	m := f.manager(t, true, false, false)
	m.onIdle(context.Background())
	if len(f.closedIssues) != 0 {
		t.Errorf("feature closed with unknown child: %v", f.closedIssues)
	}
}

func TestLifecycleFeatureConflictingLocalChildStateKeepsOpen(t *testing.T) {
	cases := map[string]struct {
		rest   []github.Issue
		native string
	}{
		"native open":    {[]github.Issue{task(10, "CLOSED", "")}, "OPEN"},
		"listed open":    {[]github.Issue{task(10, "OPEN", "")}, "CLOSED"},
		"listed unknown": {[]github.Issue{task(10, "", "")}, "CLOSED"},
		"listed absent":  {nil, "CLOSED"},
		"native unknown": {[]github.Issue{task(10, "CLOSED", "")}, ""},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f := &fakeLifecycle{
				issues: append([]github.Issue{feature(9, "OPEN", "")}, tc.rest...),
				related: map[int][]github.RelatedIssue{9: {
					{Repo: "o/r", Number: 10, State: tc.native},
				}},
			}
			m := f.manager(t, true, false, false)
			if got := m.onIdle(context.Background()); got != (factory.IdleResult{}) || len(f.closedIssues) != 0 {
				t.Fatalf("onIdle = %+v, closed issues = %v", got, f.closedIssues)
			}
		})
	}
}

func TestLifecycleFeatureWithOnlyForeignChildren(t *testing.T) {
	for _, tc := range []struct {
		name   string
		states []string
		close  bool
	}{
		{name: "all closed", states: []string{"CLOSED", "CLOSED"}, close: true},
		{name: "one open", states: []string{"CLOSED", "OPEN"}},
		{name: "one unknown", states: []string{"CLOSED", ""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeLifecycle{
				issues: []github.Issue{feature(9, "OPEN", ""), task(10, "CLOSED", "")},
				related: map[int][]github.RelatedIssue{9: {
					{Repo: "other/repo", Number: 10, State: tc.states[0]},
					{Repo: "other/tools", Number: 10, State: tc.states[1]},
				}},
			}
			m := f.manager(t, true, false, false)
			got := m.onIdle(context.Background())
			comment, closed := f.closedIssues[9]
			if got != (factory.IdleResult{Changed: tc.close}) || closed != tc.close {
				t.Fatalf("onIdle = %+v, closed issues = %v", got, f.closedIssues)
			}
			if closed && !strings.Contains(comment, "\n- other/repo#10\n- other/tools#10\n\n") {
				t.Errorf("comment should list both foreign children: %q", comment)
			}
		})
	}
}

func TestLifecycleFeatureDeduplicatesChildrenByRepositoryAndNumber(t *testing.T) {
	for _, duplicateState := range []string{"CLOSED", "OPEN"} {
		t.Run(duplicateState, func(t *testing.T) {
			f := &fakeLifecycle{
				issues: []github.Issue{
					feature(9, "OPEN", "- [x] #10\n"), task(10, "CLOSED", "Part of #9"),
				},
				related: map[int][]github.RelatedIssue{9: {
					{Repo: "o/r", Number: 10, State: "CLOSED"},
					{Repo: "O/R", Number: 10, State: "CLOSED"},
					{Repo: "Other/Tools", Number: 10, State: "CLOSED"},
					{Repo: "Other/Repo", Number: 10, State: duplicateState},
					{Repo: "other/repo", Number: 10, State: "CLOSED"},
				}},
			}
			m := f.manager(t, true, false, false)
			wantClosed := duplicateState == "CLOSED"
			got := m.onIdle(context.Background())
			comment, closed := f.closedIssues[9]
			if got != (factory.IdleResult{Changed: wantClosed}) || closed != wantClosed {
				t.Fatalf("onIdle = %+v, closed issues = %v", got, f.closedIssues)
			}
			if closed && !strings.Contains(comment, "\n\n- #10\n- other/repo#10\n- other/tools#10\n\n") {
				t.Errorf("comment should list each child once in order: %q", comment)
			}
		})
	}
}

func TestLifecycleEmptyDraftFeatureSkipped(t *testing.T) {
	f := &fakeLifecycle{
		issues: []github.Issue{
			feature(9, "OPEN", "Draft, no tasks yet"),
			feature(8, "CLOSED", "- [x] #10"),
			task(10, "CLOSED", ""),
		},
	}
	m := f.manager(t, true, false, false)
	if m.onIdle(context.Background()).Changed {
		t.Error("onIdle should not report a change")
	}
	if len(f.closedIssues) != 0 {
		t.Errorf("unexpected closures: %v", f.closedIssues)
	}
}

const testMilestoneTitle = "release/0.0.3"

func completeMilestone() github.MilestoneInfo {
	return github.MilestoneInfo{
		Number:       2,
		Title:        testMilestoneTitle,
		Description:  "See openspec/changes/lifecycle-auto/",
		State:        "open",
		OpenIssues:   0,
		ClosedIssues: 4,
	}
}

func TestLifecycleMilestoneArchiveMergedCloses(t *testing.T) {
	f := &fakeLifecycle{
		milestones: []github.MilestoneInfo{completeMilestone()},
		milestoneIssues: map[string][]github.Issue{
			testMilestoneTitle: {
				feature(9, "CLOSED", "Change: openspec/changes/other-change/"),
				task(10, "CLOSED", "openspec/changes/task-only/ (ignored: not a feature)"),
			},
		},
		existing:   map[string]bool{"lifecycle-auto": true, "other-change": true, "task-only": true},
		archiveURL: "https://github.com/o/r/pull/50",
		outcome:    runner.PRMerged,
	}
	m := f.manager(t, false, true, true)
	if !m.onIdle(context.Background()).Changed {
		t.Fatal("onIdle should report a state change")
	}
	if f.syncs != 2 {
		t.Errorf("origin/main refreshed %d times, want 2 (resolve and verify)", f.syncs)
	}
	if f.archiveRuns != 1 {
		t.Fatalf("archive runs = %d, want 1", f.archiveRuns)
	}
	if want := []string{"lifecycle-auto", "other-change"}; !reflect.DeepEqual(f.archiveChanges, want) {
		t.Errorf("archive changes = %v, want %v", f.archiveChanges, want)
	}
	if !reflect.DeepEqual(f.waited, []string{f.archiveURL}) {
		t.Errorf("waited on %v", f.waited)
	}
	if !reflect.DeepEqual(f.closedMilestones, []int{2}) {
		t.Errorf("closed milestones = %v, want [2]", f.closedMilestones)
	}
}

func TestLifecycleExistingArchivePRReused(t *testing.T) {
	f := &fakeLifecycle{
		milestones:    []github.MilestoneInfo{completeMilestone()},
		existing:      map[string]bool{"lifecycle-auto": true},
		openArchivePR: "https://github.com/o/r/pull/42",
		outcome:       runner.PRMerged,
	}
	m := f.manager(t, false, true, true)
	env := startTeleEnv(t, 1, nil)
	m.tele = env.tele
	m.onIdle(context.Background())
	if f.archiveRuns != 0 {
		t.Errorf("archive coder ran %d times despite an open archive PR", f.archiveRuns)
	}
	if !reflect.DeepEqual(f.waited, []string{"https://github.com/o/r/pull/42"}) {
		t.Errorf("waited on %v", f.waited)
	}
	if !reflect.DeepEqual(f.closedMilestones, []int{2}) {
		t.Errorf("closed milestones = %v, want [2]", f.closedMilestones)
	}
	runs := env.runs()
	if len(runs) != 1 || runs[0].Kind != store.KindArchive {
		t.Fatalf("runs = %+v, want one archive run", runs)
	}
	if got, want := runs[0].Branch, "spec/archive-milestone-2"; got != want {
		t.Errorf("archive run branch = %q, want %q", got, want)
	}
}

func TestLifecycleArchiveRestart(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake gh requires /bin/sh")
	}
	const script = `#!/bin/sh
set -eu
printf '%s\n' "$*" >> "$ARCHIVE_CALLS"
case "$1 $2" in
  "api repos/o/r/milestones?state=open&"*) printf '[%s]\n' "$ARCHIVE_MILESTONE" ;;
  "api repos/o/r/milestones/2")
    if [ "$#" -eq 2 ]; then printf '%s\n' "$ARCHIVE_MILESTONE"
    else [ "$*" = "api repos/o/r/milestones/2 -X PATCH -f state=closed" ]; fi ;;
  "api repos/o/r/pulls?state=open&"*) printf '%s\n' "$ARCHIVE_PULLS" ;;
  "api repos/o/r/issues?state=all&milestone=2&"*) printf '%s\n' "$ARCHIVE_ISSUES" ;;
  "pr view") printf '%s\n' "$ARCHIVE_SNAPSHOT" ;;
  *) exit 1 ;;
esac
`
	const issue = `{"number":10,"state":"closed","title":"Complete release work","labels":[]}`
	const openIssue = `,{"number":11,"state":"open","title":"Finish release work","labels":[]}`
	const prIssue = `,{"number":42,"state":%q,"title":"Archive OpenSpec","pull_request":{"url":"https://api.github.com/repos/o/r/pulls/42"}}`
	msJSON := func(open, closed int) string {
		return fmt.Sprintf(`{"number":2,"title":"release/0.0.3","state":"open",
			"description":"openspec/changes/lifecycle-auto/","open_issues":%d,"closed_issues":%d}`, open, closed)
	}
	pr := testArchivePR("https://github.com/o/r/pull/42", 2)
	pulls := fmt.Sprintf(`[{"number":42,"html_url":%q,"state":"open","draft":false,
		"head":{"ref":%q,"sha":%q,"repo":{"full_name":"o/r"}},
		"base":{"ref":"main","repo":{"full_name":"o/r"}},
		"milestone":{"number":2,"title":"release/0.0.3","state":"open"}}]`, pr.URL, pr.Branch, pr.HeadSHA)
	for _, tt := range []struct {
		name        string
		openCount   int
		change      func(*runner.PRSnapshot)
		labels      string
		newIssue    bool
		external    bool
		reopen      bool
		wantWait    bool
		wantChanged bool
		wantFailed  bool
	}{
		{name: "PR excluded from count", wantWait: true, wantChanged: true},
		{name: "PR included in count", openCount: 1, wantWait: true, wantChanged: true},
		{name: "merge remains observable without labels", labels: "null", wantWait: true, wantChanged: true},
		{name: "external head alone cannot close a milestone", external: true, wantWait: true, wantFailed: true},
		{name: "actual open issue despite matching PR", openCount: 1, newIssue: true},
		{name: "head moved before repair", openCount: 1, wantWait: true, wantFailed: true,
			change: func(s *runner.PRSnapshot) { s.State, s.HeadSHA = "OPEN", publishedSHA(1) }},
		{name: "branch moved before repair", wantWait: true, wantFailed: true,
			change: func(s *runner.PRSnapshot) { s.State, s.HeadRefName = "OPEN", github.ArchiveBranchName(3) }},
		{name: "milestone moved before repair", openCount: 1, wantWait: true, wantFailed: true,
			change: func(s *runner.PRSnapshot) { s.State, s.MilestoneNumber = "OPEN", 3 }},
		{name: "milestone missing before repair", wantWait: true, wantFailed: true,
			change: func(s *runner.PRSnapshot) { s.State, s.MilestoneNumber = "OPEN", 0 }},
		{name: "URL missing before repair", wantWait: true, wantFailed: true,
			change: func(s *runner.PRSnapshot) { s.State, s.URL = "OPEN", "" }},
		{name: "different head merged", wantWait: true, wantFailed: true,
			change: func(s *runner.PRSnapshot) { s.HeadSHA = publishedSHA(1) }},
		{name: "issue reopens during final verification", openCount: 1, reopen: true, wantWait: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", dir)
			callsFile := filepath.Join(dir, "calls")
			t.Setenv("ARCHIVE_CALLS", callsFile)
			t.Setenv("ARCHIVE_MILESTONE", msJSON(tt.openCount, 1))
			t.Setenv("ARCHIVE_PULLS", pulls)
			issues := issue + fmt.Sprintf(prIssue, "open")
			if tt.newIssue {
				issues += openIssue
			}
			t.Setenv("ARCHIVE_ISSUES", "["+issues+"]")
			s := runner.PRSnapshot{URL: pr.URL, State: "MERGED", HeadRefName: pr.Branch, HeadSHA: pr.HeadSHA, MilestoneNumber: 2}
			if tt.change != nil {
				tt.change(&s)
			}
			milestone := "null"
			if s.MilestoneNumber > 0 {
				milestone = fmt.Sprintf(`{"number":%d,"title":"release/0.0.3"}`, s.MilestoneNumber)
			}
			labels := tt.labels
			if labels == "" {
				labels = `[{"name":"agent:claude"}]`
			}
			t.Setenv("ARCHIVE_SNAPSHOT", fmt.Sprintf(`{"number":42,"url":%q,"state":%q,"isDraft":false,
				"isCrossRepository":false,"baseRefName":"main","headRefName":%q,"headRefOid":%q,
				"headRepository":{"name":"r"},"headRepositoryOwner":{"login":"o"},
				"mergeable":"CONFLICTING","labels":%s,"milestone":%s}`,
				s.URL, s.State, s.HeadRefName, s.HeadSHA, labels, milestone))

			cfg := &config.Config{Repo: "o/r", AutoCloseMilestone: true, AutoArchiveOpenSpec: true}
			repair := &publishedRepair{
				prepare: func(context.Context, int, string) (string, string, func(), error) {
					t.Fatal("repair prepared for an archive whose identity changed")
					return "", "", nil, nil
				},
			}
			registry := newPRRegistry()
			if tt.external {
				state := registry.acquire(pr.URL)
				state.externalHead, state.externalHeadBranch = pr.HeadSHA, pr.Branch
				registry.release(pr.URL)
			}
			m := newLifecycleManager(cfg, "o", "r", dir, dir, time.Minute, nil, discardLogger(), registry, repair, nil)
			m.deps.runArchive = func(context.Context, github.MilestoneInfo, []string, archiveResumeFunc) (github.ArchivePR, error) {
				t.Fatal("coder launched for an existing archive PR")
				return github.ArchivePR{}, nil
			}
			wait := m.deps.waitForMerge
			m.deps.waitForMerge = func(ctx context.Context, got github.ArchivePR) runner.PROutcome {
				if got != pr {
					t.Fatalf("waiting on %+v, want the verified REST identity %+v", got, pr)
				}
				outcome := wait(ctx, got)
				if outcome == runner.PRMerged {
					t.Setenv("ARCHIVE_MILESTONE", msJSON(0, 1+tt.openCount))
					t.Setenv("ARCHIVE_ISSUES", "["+issue+fmt.Sprintf(prIssue, "closed")+"]")
				}
				return outcome
			}
			m.deps.syncOriginMain = func(context.Context) error {
				if tt.reopen {
					t.Setenv("ARCHIVE_MILESTONE", msJSON(1, 1))
					t.Setenv("ARCHIVE_ISSUES", "["+issue+openIssue+"]")
				}
				return nil
			}
			m.deps.changeExists = func(context.Context, string) (bool, error) { return false, nil }
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if got, want := m.onIdle(ctx), (factory.IdleResult{Changed: tt.wantChanged, Failed: tt.wantFailed}); got != want {
				t.Errorf("onIdle = %+v, want %+v", got, want)
			}
			if tt.external {
				state := registry.acquire(pr.URL)
				defer registry.release(pr.URL)
				if state == nil || state.expectedHead != "" || state.externalHead != pr.HeadSHA {
					t.Fatalf("registry state = %+v, want the external head held without a factory head", state)
				}
			}
			raw, err := os.ReadFile(callsFile)
			if err != nil {
				t.Fatal(err)
			}
			calls := string(raw)
			views, patches := strings.Count(calls, "pr view "), strings.Count(calls, " -X PATCH ")
			if views > 1 || (views == 1) != tt.wantWait || patches > 1 || (patches == 1) != tt.wantChanged ||
				strings.Contains(calls, "pr comment ") || strings.Contains(calls, "pr edit ") || strings.Contains(calls, "pr create ") {
				t.Errorf("unexpected GitHub calls:\n%s", calls)
			}
		})
	}
}

func TestArchiveRepairEligibility(t *testing.T) {
	for _, tt := range []struct {
		name        string
		change      func(*runner.PRSnapshot)
		published   bool
		wantAllowed bool
	}{
		{name: "attributed Ready PR", wantAllowed: true},
		{name: "missing attribution", change: func(s *runner.PRSnapshot) { s.Labels = nil }},
		{name: "empty agent name", change: func(s *runner.PRSnapshot) { s.Labels = []string{"agent: "} }},
		{name: "incomplete labels", change: func(s *runner.PRSnapshot) { s.LabelsComplete = false }},
		{name: "draft", change: func(s *runner.PRSnapshot) { s.IsDraft = true }},
		{name: "unknown draft status", change: func(s *runner.PRSnapshot) { s.DraftKnown = false }},
		{name: "manual hold", change: func(s *runner.PRSnapshot) { s.Labels = append(s.Labels, needsHumanReviewLabel) }},
		{name: "operational stop", change: func(s *runner.PRSnapshot) { s.Labels = append(s.Labels, automationStoppedLabel) }},
		{name: "closed", change: func(s *runner.PRSnapshot) { s.State = "CLOSED" }},
		{name: "host publication without attribution", published: true, wantAllowed: true,
			change: func(s *runner.PRSnapshot) { s.Labels = nil }},
		{name: "host publication with unavailable labels", published: true,
			change: func(s *runner.PRSnapshot) { s.LabelsComplete = false }},
		{name: "host publication on hold", published: true,
			change: func(s *runner.PRSnapshot) { s.Labels = []string{needsHumanReviewLabel} }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := runner.PRSnapshot{State: "OPEN", DraftKnown: true, LabelsComplete: true, Labels: []string{"agent:claude"}}
			if tt.change != nil {
				tt.change(&s)
			}
			pr := github.ArchivePR{PublishedByHost: tt.published}
			if got := archiveRepairEligible(pr, s); got != tt.wantAllowed {
				t.Errorf("eligible = %v, want %v", got, tt.wantAllowed)
			}
		})
	}
}

func TestArchiveMonitorRechecksEscalationWrites(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake gh requires /bin/sh")
	}
	const script = `#!/bin/sh
set -eu
printf '%s %s\n' "$1" "$2" >> "$ARCHIVE_CALLS"
case "$1 $2" in
  "pr view")
    if [ -n "$ARCHIVE_TERMINAL" ] && [ -f "$ARCHIVE_VIEWED" ]; then
      printf '%s\n' "$ARCHIVE_TERMINAL"
    elif [ -f "$ARCHIVE_COMMENTED" ] && [ -n "$ARCHIVE_AFTER_COMMENT" ]; then
      printf '%s\n' "$ARCHIVE_AFTER_COMMENT"
    else
      printf '%s\n' "$ARCHIVE_SNAPSHOT"
    fi
    : > "$ARCHIVE_VIEWED" ;;
  "pr comment") : > "$ARCHIVE_COMMENTED" ;;
  "label list") printf '[]\n' ;;
  "label create"|"pr edit") ;;
  *) exit 1 ;;
esac
`
	pr := testArchivePR(testPRURL, 2)
	const attributed = `[{"name":"agent:claude"}]`
	const held = `[{"name":"agent:claude"},{"name":"needs-human-review"}]`
	snapshotJSON := func(milestone int, labels string) string {
		return fmt.Sprintf(`{"number":%d,"url":%q,"state":"OPEN","isDraft":false,"isCrossRepository":false,
			"baseRefName":"main","headRefName":%q,"headRefOid":%q,"headRepository":{"name":"r"},
			"headRepositoryOwner":{"login":"o"},"mergeable":"CONFLICTING","milestone":{"number":%d},"labels":%s}`,
			pr.Number, pr.URL, pr.Branch, pr.HeadSHA, milestone, labels)
	}
	verified := snapshotJSON(2, attributed)
	for _, tt := range []struct {
		name         string
		duringRepair string
		afterComment string
		draft        bool
		wantCalls    string
	}{
		{name: "eligible for both writes", wantCalls: "pr view\npr view\npr comment\nlabel list\nlabel create\npr view\npr edit\n"},
		{name: "manual hold added during repair", duringRepair: snapshotJSON(2, held), wantCalls: "pr view\npr view\n"},
		{name: "milestone changed during repair", duringRepair: snapshotJSON(3, attributed), wantCalls: "pr view\npr view\n"},
		{name: "attribution removed during repair", duringRepair: snapshotJSON(2, "[]"), wantCalls: "pr view\npr view\n"},
		{name: "attribution replaced during repair", duringRepair: snapshotJSON(2, `[{"name":"agent:codex"}]`), wantCalls: "pr view\npr view\n"},
		{name: "hold added after comment", afterComment: snapshotJSON(2, held), wantCalls: "pr view\npr view\npr comment\nlabel list\nlabel create\npr view\n"},
		{name: "attribution replaced after comment", afterComment: snapshotJSON(2, `[{"name":"agent:codex"}]`), wantCalls: "pr view\npr view\npr comment\nlabel list\nlabel create\npr view\n"},
		{name: "recovered Draft is observed until merge", draft: true, wantCalls: "pr view\npr view\n"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			calls := filepath.Join(dir, "calls")
			t.Setenv("PATH", dir)
			t.Setenv("ARCHIVE_CALLS", calls)
			t.Setenv("ARCHIVE_COMMENTED", filepath.Join(dir, "commented"))
			t.Setenv("ARCHIVE_VIEWED", filepath.Join(dir, "viewed"))
			t.Setenv("ARCHIVE_AFTER_COMMENT", tt.afterComment)
			initial, terminal := verified, ""
			wantOutcome, wantAttempts := runner.PRClosed, 1
			if tt.draft {
				initial = strings.Replace(verified, `"isDraft":false`, `"isDraft":true`, 1)
				terminal = strings.Replace(verified, `"state":"OPEN"`, `"state":"MERGED"`, 1)
				wantOutcome, wantAttempts = runner.PRMerged, 0
			}
			t.Setenv("ARCHIVE_SNAPSHOT", initial)
			t.Setenv("ARCHIVE_TERMINAL", terminal)
			e := newRepairEnv(pr.HeadSHA, pr.HeadSHA)
			e.coderBranch, e.publishedBranch = pr.Branch, pr.Branch
			e.coderErr = errors.New("repair failed")
			e.onCoder = func(context.Context) {
				if tt.duringRepair != "" {
					t.Setenv("ARCHIVE_SNAPSHOT", tt.duringRepair)
				}
			}
			repair := &publishedRepair{
				repo:   "o/r",
				logger: discardLogger(),
				prepare: func(context.Context, int, string) (string, string, func(), error) {
					return dir, pr.HeadSHA, func() {}, nil
				},
				newRepairer: func(_, _, prURL, _, _ string, _ *slog.Logger) *conflictRepairer {
					r := e.repairer(prURL)
					r.branch = pr.Branch
					r.snapshot = func(ctx context.Context, repo, url string) (runner.PRSnapshot, error) {
						s, err := e.snapshot(ctx, repo, url)
						s.Labels = []string{"agent:claude"}
						return s, err
					}
					return r
				},
			}
			ctx, cancel := context.WithTimeout(context.Background(), minMonitorRetry+5*time.Second)
			defer cancel()
			if got := waitForArchiveMerge(ctx, "o/r", pr, time.Millisecond, discardLogger(), newPRRegistry(), repair); got != wantOutcome {
				t.Errorf("archive wait = %v, want %v", got, wantOutcome)
			}
			if len(e.coderPrompts) != wantAttempts || len(e.pushes) != 0 {
				t.Errorf("coder attempts = %d, pushes = %v, want %d attempts and no push", len(e.coderPrompts), e.pushes, wantAttempts)
			}
			raw, err := os.ReadFile(calls)
			if err != nil {
				t.Fatal(err)
			}
			if got := string(raw); got != tt.wantCalls {
				t.Errorf("GitHub calls = %q, want %q", got, tt.wantCalls)
			}
		})
	}
}

func TestWaitForArchiveMergeObservesExternalHead(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake gh requires /bin/sh")
	}
	const script = `#!/bin/sh
set -eu
printf '%s %s\n' "$1" "$2" >> "$ARCHIVE_CALLS"
case "$1 $2" in
  "pr view")
    if [ -f "$ARCHIVE_COMMENTED" ]; then
      printf '%s\n' "$ARCHIVE_AFTER_COMMENT"
    elif [ -f "$ARCHIVE_VIEWED" ]; then
      printf '%s\n' "$ARCHIVE_BEFORE_COMMENT"
    else
      : > "$ARCHIVE_VIEWED"
      printf '%s\n' "$ARCHIVE_SNAPSHOT"
    fi ;;
  "pr comment") : > "$ARCHIVE_COMMENTED" ;;
  "label list") printf '[]\n' ;;
  "label create"|"pr edit") ;;
  "api repos/o/r/git/ref/heads/spec%2Farchive-milestone-2") printf '%s\n' "$ARCHIVE_BRANCH_HEAD" ;;
  *) exit 1 ;;
esac
`
	pr := testArchivePR(testPRURL, 2)
	expected, external := pr.HeadSHA, publishedSHA(1)
	const attributed = `[{"name":"agent:claude"}]`
	const held = `[{"name":"agent:claude"},{"name":"needs-human-review"}]`
	const stopped = `[{"name":"agent:claude"},{"name":"automation-stopped"}]`
	snapshot := func(head, state, labels string) string {
		return fmt.Sprintf(`{"number":%d,"url":%q,"state":%q,"isDraft":false,"isCrossRepository":false,
			"baseRefName":"main","headRefName":%q,"headRefOid":%q,"headRepository":{"name":"r"},
			"headRepositoryOwner":{"login":"o"},"mergeable":"CONFLICTING","milestone":{"number":2},"labels":%s}`,
			pr.Number, pr.URL, state, pr.Branch, head, labels)
	}
	conflict := snapshot(external, "OPEN", attributed)
	rollback := snapshot(expected, "OPEN", attributed)
	const confirmRef = "api repos/o/r/git/ref/heads/spec%2Farchive-milestone-2\n"
	const writes = "pr view\npr comment\nlabel list\nlabel create\npr view\npr edit\n"
	for _, tc := range []struct {
		name, discovery, ref, initial, beforeComment, afterComment string
		wantCalls, reenter                                         string
		want                                                       runner.PROutcome
		attempted                                                  bool
	}{
		{name: "external discovery", discovery: external, initial: conflict, wantCalls: "pr view\n" + writes + "pr view\n",
			want: runner.PRClosed, reenter: snapshot(external, "OPEN", stopped), attempted: true},
		{name: "stale discovery", discovery: expected, initial: conflict, wantCalls: "pr view\n" + writes,
			want: runner.PRClosed, attempted: true},
		{name: "hold after comment", discovery: external, initial: conflict, afterComment: snapshot(external, "OPEN", held),
			wantCalls: "pr view\npr view\npr comment\nlabel list\nlabel create\npr view\npr view\n", want: runner.PRClosed, reenter: conflict, attempted: true},
		{name: "head changed before comment", discovery: external, initial: conflict, beforeComment: rollback,
			wantCalls: "pr view\npr view\n", want: runner.PRClosed},
		{name: "head changed after comment", discovery: external, initial: conflict, afterComment: rollback,
			wantCalls: "pr view\npr view\npr comment\nlabel list\nlabel create\npr view\n", want: runner.PRClosed, attempted: true},
		{name: "held external conflict", discovery: external, initial: snapshot(external, "OPEN", held),
			wantCalls: "pr view\n", want: runner.PRCanceled},
		{name: "merged external head", discovery: external, initial: snapshot(external, "MERGED", attributed),
			wantCalls: "pr view\n", want: runner.PRClosed},
		{name: "merged expected head", discovery: external, initial: snapshot(expected, "MERGED", attributed),
			wantCalls: "pr view\n", want: runner.PRMerged},
		{name: "stale expected snapshot", discovery: expected, ref: external, initial: rollback,
			wantCalls: "pr view\n" + confirmRef, want: runner.PRCanceled},
		{name: "confirmed rollback", discovery: expected, ref: expected, initial: rollback,
			wantCalls: "pr view\n" + confirmRef + writes, want: runner.PRClosed, attempted: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			calls := filepath.Join(dir, "calls")
			t.Setenv("PATH", dir)
			t.Setenv("ARCHIVE_CALLS", calls)
			t.Setenv("ARCHIVE_VIEWED", filepath.Join(dir, "viewed"))
			t.Setenv("ARCHIVE_COMMENTED", filepath.Join(dir, "commented"))
			t.Setenv("ARCHIVE_SNAPSHOT", tc.initial)
			t.Setenv("ARCHIVE_BRANCH_HEAD", tc.ref)
			before := tc.initial
			if tc.beforeComment != "" {
				before = tc.beforeComment
			}
			after := tc.initial
			if tc.afterComment != "" {
				after = tc.afterComment
			}
			t.Setenv("ARCHIVE_BEFORE_COMMENT", before)
			t.Setenv("ARCHIVE_AFTER_COMMENT", after)

			registry := newPRRegistry()
			state := registry.acquire(pr.URL)
			state.expectedHead, state.externalHead, state.externalHeadBranch = expected, external, pr.Branch
			registry.release(pr.URL)
			discovered := pr
			discovered.HeadSHA = tc.discovery
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if tc.want == runner.PRCanceled {
				ctx, cancel = context.WithTimeout(ctx, time.Second)
				defer cancel()
			}
			// No repair dependencies are supplied: the external hold must block repair.
			if got := waitForArchiveMerge(ctx, "o/r", discovered, time.Minute, discardLogger(), registry, nil); got != tc.want {
				t.Fatalf("archive wait = %v, want %v", got, tc.want)
			}
			state = registry.acquire(pr.URL)
			if state.expectedHead != expected || state.externalHeadReported != tc.attempted {
				t.Errorf("unexpected repair state: %+v", state)
			}
			registry.release(pr.URL)
			if tc.reenter != "" {
				t.Setenv("ARCHIVE_AFTER_COMMENT", tc.reenter)
				if got := waitForArchiveMerge(ctx, "o/r", discovered, time.Minute, discardLogger(), registry, nil); got != runner.PRClosed {
					t.Errorf("archive wait after report = %v, want escalation", got)
				}
			}
			raw, err := os.ReadFile(calls)
			if err != nil {
				t.Fatal(err)
			}
			if got := string(raw); got != tc.wantCalls {
				t.Errorf("GitHub calls = %q, want %q", got, tc.wantCalls)
			}
		})
	}
}

func TestLifecycleIncompleteMilestonesShareOnePRListing(t *testing.T) {
	first := completeMilestone()
	first.OpenIssues = 1
	second := first
	second.Number++
	third := second
	third.Number++
	third.OpenIssues = 2
	f := &fakeLifecycle{milestones: []github.MilestoneInfo{first, second, third}}
	m := f.manager(t, false, true, true)
	var listings int
	m.deps.listOpenPRs = func(context.Context) ([]github.PullRequest, error) {
		listings++
		return []github.PullRequest{{HeadRef: github.ArchiveBranchName(third.Number)}}, nil
	}
	m.deps.getMilestone = func(context.Context, int) (github.MilestoneInfo, error) {
		t.Fatal("unexpected per-milestone request for an ordinary incomplete milestone")
		return github.MilestoneInfo{}, nil
	}
	if got := m.onIdle(context.Background()); got != (factory.IdleResult{}) || listings != 1 {
		t.Fatalf("onIdle = %+v, open PR listings = %d, want one listing without changes", got, listings)
	}
}

func TestLifecycleArchiveFailureKeepsMilestoneOpenWithCooldown(t *testing.T) {
	cases := map[string]*fakeLifecycle{
		"pr closed":    {archiveURL: "https://github.com/o/r/pull/50", outcome: runner.PRClosed},
		"coder failed": {archiveErr: errors.New("coder failed")},
	}
	for name, f := range cases {
		t.Run(name, func(t *testing.T) {
			f.milestones = []github.MilestoneInfo{completeMilestone()}
			f.existing = map[string]bool{"lifecycle-auto": true}
			m := f.manager(t, false, true, true)
			current := time.Unix(1000, 0)
			m.now = func() time.Time { return current }

			if m.onIdle(context.Background()).Changed {
				t.Error("onIdle should not report a change")
			}
			if len(f.closedMilestones) != 0 {
				t.Fatalf("milestone closed after failed archive: %v", f.closedMilestones)
			}
			if until := m.cooldowns[2]; !until.Equal(current.Add(m.poll)) {
				t.Errorf("cooldown = %v, want %v", until, current.Add(m.poll))
			}

			// Within cooldown: the milestone is skipped entirely.
			runs, waits := f.archiveRuns, len(f.waited)
			m.onIdle(context.Background())
			if f.archiveRuns != runs || len(f.waited) != waits {
				t.Errorf("milestone retried during cooldown (runs=%d waits=%d)", f.archiveRuns, len(f.waited))
			}

			// After cooldown it is retried; a merge now closes it.
			current = current.Add(m.poll)
			f.archiveErr = nil
			f.archiveURL = "https://github.com/o/r/pull/51"
			f.outcome = runner.PRMerged
			if !m.onIdle(context.Background()).Changed {
				t.Error("retry after cooldown should close milestone")
			}
			if !reflect.DeepEqual(f.closedMilestones, []int{2}) {
				t.Errorf("closed milestones = %v, want [2]", f.closedMilestones)
			}
		})
	}
}

// TestLifecycleArchiveReferencesIncompleteKeepsOpen checks that a failed or
// incomplete Milestone issue listing (which may hide archive references on a
// later page) leaves the Milestone open without archiving or closing.
func TestLifecycleArchiveReferencesIncompleteKeepsOpen(t *testing.T) {
	f := &fakeLifecycle{
		milestones:         []github.MilestoneInfo{completeMilestone()},
		existing:           map[string]bool{},
		milestoneIssuesErr: fmt.Errorf("page 3: %w", github.ErrIncomplete),
	}
	m := f.manager(t, false, true, true)
	if m.onIdle(context.Background()).Changed {
		t.Error("onIdle should not report a change")
	}
	if len(f.closedMilestones) != 0 || f.archiveRuns != 0 || f.syncs != 0 {
		t.Errorf("acted on incomplete milestone issues: closed=%v runs=%d syncs=%d",
			f.closedMilestones, f.archiveRuns, f.syncs)
	}
	if _, ok := m.cooldowns[2]; !ok {
		t.Error("milestone not placed on cooldown after incomplete listing")
	}
}

// TestLifecycleArchiveReferenceOnLatePage checks that an OpenSpec change
// referenced only by a Feature far down the Milestone issue list is archived.
func TestLifecycleArchiveReferenceOnLatePage(t *testing.T) {
	ms := completeMilestone()
	ms.Description = ""
	var issues []github.Issue
	for n := 1; n < 250; n++ {
		issues = append(issues, task(n, "CLOSED", ""))
	}
	issues = append(issues, feature(250, "CLOSED", "openspec/changes/late-change"))
	f := &fakeLifecycle{
		milestones:      []github.MilestoneInfo{ms},
		milestoneIssues: map[string][]github.Issue{ms.Title: issues},
		existing:        map[string]bool{"late-change": true},
		archiveURL:      "https://github.com/o/r/pull/50",
		outcome:         runner.PRMerged,
	}
	m := f.manager(t, false, true, true)
	if !m.onIdle(context.Background()).Changed {
		t.Fatal("onIdle should report a state change")
	}
	if !reflect.DeepEqual(f.archiveChanges, []string{"late-change"}) {
		t.Errorf("archived %v, want [late-change]", f.archiveChanges)
	}
}

func TestLifecycleAlreadyArchivedClosesDirectly(t *testing.T) {
	f := &fakeLifecycle{
		milestones: []github.MilestoneInfo{completeMilestone()},
		existing:   map[string]bool{},
	}
	m := f.manager(t, false, true, true)
	if !m.onIdle(context.Background()).Changed {
		t.Fatal("onIdle should report a state change")
	}
	if f.archiveRuns != 0 || len(f.waited) != 0 {
		t.Errorf("archive attempted for already-archived changes")
	}
	if !reflect.DeepEqual(f.closedMilestones, []int{2}) {
		t.Errorf("closed milestones = %v, want [2]", f.closedMilestones)
	}
}

func TestLifecycleArchiveDisabledClosesDirectly(t *testing.T) {
	f := &fakeLifecycle{
		milestones: []github.MilestoneInfo{completeMilestone()},
		existing:   map[string]bool{"lifecycle-auto": true},
	}
	m := f.manager(t, false, true, false)
	if !m.onIdle(context.Background()).Changed {
		t.Fatal("onIdle should report a state change")
	}
	if f.syncs != 0 || f.archiveRuns != 0 || len(f.waited) != 0 {
		t.Errorf("archive flow ran with auto_archive_openspec=false")
	}
	if !reflect.DeepEqual(f.closedMilestones, []int{2}) {
		t.Errorf("closed milestones = %v, want [2]", f.closedMilestones)
	}
}

func TestLifecycleIneligibleMilestonesSkipped(t *testing.T) {
	f := &fakeLifecycle{
		milestones: []github.MilestoneInfo{
			{Number: 1, Title: "Backlog", State: "open", ClosedIssues: 3},
			{Number: 2, Title: testMilestoneTitle, State: "open", OpenIssues: 1, ClosedIssues: 3},
			{Number: 3, Title: "release/0.0.4", State: "open"},
		},
	}
	m := f.manager(t, false, true, false)
	if m.onIdle(context.Background()).Changed {
		t.Error("onIdle should not report a change")
	}
	if len(f.closedMilestones) != 0 {
		t.Errorf("closed ineligible milestones: %v", f.closedMilestones)
	}
}

func TestLifecycleSkipsMilestoneWithClosedOrMissingListedState(t *testing.T) {
	for _, state := range []string{"closed", ""} {
		t.Run(fmt.Sprintf("state=%q", state), func(t *testing.T) {
			ms := completeMilestone()
			ms.State = state
			f := &fakeLifecycle{
				milestones: []github.MilestoneInfo{ms},
				existing:   map[string]bool{"lifecycle-auto": true},
				archiveURL: "https://github.com/o/r/pull/50",
				outcome:    runner.PRMerged,
			}
			m := f.manager(t, false, true, true)
			m.deps.getMilestone = func(context.Context, int) (github.MilestoneInfo, error) {
				t.Fatal("unexpected Milestone refresh for an ineligible listing")
				return github.MilestoneInfo{}, nil
			}
			if got := m.onIdle(context.Background()); got != (factory.IdleResult{}) {
				t.Errorf("onIdle = %+v, want zero result", got)
			}
			if f.issuesCalls != 0 || f.syncs != 0 || f.archiveRuns != 0 || len(f.closedMilestones) != 0 {
				t.Errorf("unexpected work: issue listings=%d, syncs=%d, archive runs=%d, closed Milestones=%v",
					f.issuesCalls, f.syncs, f.archiveRuns, f.closedMilestones)
			}
		})
	}
}

func TestLifecycleSkipsArchiveWhenInitialMilestoneIssuesAreIneligible(t *testing.T) {
	cases := map[string][]github.Issue{
		"new open task": {task(10, "CLOSED", ""), task(11, "OPEN", "")},
		"missing state": {task(10, "CLOSED", ""), task(11, "", "")},
		"empty list":    {},
	}
	for name, issues := range cases {
		t.Run(name, func(t *testing.T) {
			ms := completeMilestone()
			f := &fakeLifecycle{
				milestones:      []github.MilestoneInfo{ms},
				milestoneIssues: map[string][]github.Issue{ms.Title: issues},
				existing:        map[string]bool{"lifecycle-auto": true},
			}
			m := f.manager(t, false, true, true)
			m.deps.findArchivePR = func(context.Context, int) (github.ArchivePR, error) {
				t.Fatal("unexpected archive PR lookup for an ineligible issue list")
				return github.ArchivePR{}, nil
			}
			if got := m.onIdle(context.Background()); got != (factory.IdleResult{}) || len(m.cooldowns) != 0 {
				t.Errorf("onIdle = %+v, cooldowns = %v, want a skip", got, m.cooldowns)
			}
			if f.issuesCalls != 1 || f.syncs != 0 || f.archiveRuns != 0 || len(f.closedMilestones) != 0 {
				t.Errorf("issue listings=%d, syncs=%d, archive runs=%d, closed Milestones=%v",
					f.issuesCalls, f.syncs, f.archiveRuns, f.closedMilestones)
			}
		})
	}
}

func TestLifecycleRefreshesNextMilestoneBeforeArchive(t *testing.T) {
	for _, state := range []string{"closed", "open"} {
		t.Run(state, func(t *testing.T) {
			first := completeMilestone()
			second := completeMilestone()
			second.Number++
			second.Title = "release/0.0.4"
			second.Description = "openspec/changes/stale-change/"
			fresh := second
			fresh.State = state
			fresh.Description = "openspec/changes/fresh-change/"
			f := &fakeLifecycle{
				milestones:     []github.MilestoneInfo{first, second},
				existing:       map[string]bool{"lifecycle-auto": true, "stale-change": true, "fresh-change": true},
				keepAfterMerge: map[string]bool{"stale-change": true, "fresh-change": true},
				archiveURL:     "https://github.com/o/r/pull/50",
				outcome:        runner.PRMerged,
			}
			f.afterMerge = func() {
				if f.archiveRuns == 1 {
					f.refreshed = map[int]github.MilestoneInfo{second.Number: fresh}
				} else {
					delete(f.existing, "fresh-change")
				}
			}
			m := f.manager(t, false, true, true)
			runArchive := m.deps.runArchive
			m.deps.runArchive = func(ctx context.Context, ms github.MilestoneInfo, changes []string, resume archiveResumeFunc) (github.ArchivePR, error) {
				if ms.Number == second.Number && (ms != fresh || !reflect.DeepEqual(changes, []string{"fresh-change"})) {
					t.Errorf("second archive received Milestone %+v and changes %v, want fresh details and references", ms, changes)
				}
				return runArchive(ctx, ms, changes, resume)
			}
			wantClosed := []int{first.Number}
			wantRuns := 1
			if state == "open" {
				wantClosed = append(wantClosed, second.Number)
				wantRuns++
			}
			if got := m.onIdle(context.Background()); got != (factory.IdleResult{Changed: true}) || len(m.cooldowns) != 0 {
				t.Errorf("onIdle = %+v, cooldowns = %v", got, m.cooldowns)
			}
			if !reflect.DeepEqual(f.closedMilestones, wantClosed) || f.archiveRuns != wantRuns || f.issuesCalls != 3*wantRuns {
				t.Errorf("closed Milestones = %v, archive runs = %d, issue listings = %d, want %v, %d, %d",
					f.closedMilestones, f.archiveRuns, f.issuesCalls, wantClosed, wantRuns, 3*wantRuns)
			}
		})
	}
}

func TestLifecycleRecheckSkipsChangedMilestone(t *testing.T) {
	closed := completeMilestone()
	closed.State = "closed"
	renamed := completeMilestone()
	renamed.Title = "release/0.0.9"
	untitled := completeMilestone()
	untitled.Title = "Backlog"
	reopened := completeMilestone()
	reopened.OpenIssues = 1
	empty := completeMilestone()
	empty.ClosedIssues = 0

	cases := map[string]struct {
		refreshed *github.MilestoneInfo
		issues    []github.Issue
	}{
		"milestone closed":     {refreshed: &closed},
		"renamed":              {refreshed: &renamed},
		"lost release title":   {refreshed: &untitled},
		"open issue count":     {refreshed: &reopened},
		"no closed issues":     {refreshed: &empty},
		"new open issue":       {issues: []github.Issue{task(10, "CLOSED", ""), task(11, "OPEN", "")}},
		"no closed issue seen": {issues: []github.Issue{}},
	}
	for name, tc := range cases {
		for _, archive := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/archive=%v", name, archive), func(t *testing.T) {
				f := &fakeLifecycle{
					milestones: []github.MilestoneInfo{completeMilestone()},
					milestoneIssues: map[string][]github.Issue{
						testMilestoneTitle: {task(10, "CLOSED", "")},
					},
					existing:   map[string]bool{"lifecycle-auto": true},
					archiveURL: "https://github.com/o/r/pull/50",
					outcome:    runner.PRMerged,
				}
				apply := func() {
					if tc.refreshed != nil {
						f.refreshed = map[int]github.MilestoneInfo{2: *tc.refreshed}
					}
					if tc.issues != nil {
						f.milestoneIssues = map[string][]github.Issue{testMilestoneTitle: tc.issues}
					}
				}
				if archive {
					// The state changes while waiting for the archive merge.
					f.afterMerge = apply
				} else {
					apply()
				}
				m := f.manager(t, false, true, archive)
				if m.onIdle(context.Background()).Changed {
					t.Error("onIdle should not report a change")
				}
				if len(f.closedMilestones) != 0 {
					t.Errorf("closed changed milestone: %v", f.closedMilestones)
				}
				if archive && f.archiveRuns != 1 {
					t.Errorf("archive runs = %d, want 1", f.archiveRuns)
				}
				if _, ok := m.cooldowns[2]; ok {
					t.Error("ineligible milestone should not be placed on cooldown")
				}
			})
		}
	}
}

func TestLifecycleRefreshFailureKeepsMilestoneOpen(t *testing.T) {
	cases := map[string]func(f *fakeLifecycle){
		"milestone refresh": func(f *fakeLifecycle) { f.afterMerge = func() { f.refreshErr = errors.New("api down") } },
		"issue refresh":     func(f *fakeLifecycle) { f.issuesErrAfter, f.issuesErr = 1, errors.New("api down") },
		"origin/main fetch": func(f *fakeLifecycle) { f.syncErrAfter, f.syncErr = 1, errors.New("fetch failed") },
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			f := &fakeLifecycle{
				milestones: []github.MilestoneInfo{completeMilestone()},
				existing:   map[string]bool{"lifecycle-auto": true},
				archiveURL: "https://github.com/o/r/pull/50",
				outcome:    runner.PRMerged,
			}
			setup(f)
			m := f.manager(t, false, true, true)
			if m.onIdle(context.Background()).Changed {
				t.Error("onIdle should not report a change")
			}
			if len(f.closedMilestones) != 0 {
				t.Errorf("milestone closed on refresh failure: %v", f.closedMilestones)
			}
			if f.archiveRuns != 1 {
				t.Errorf("archive runs = %d, want 1", f.archiveRuns)
			}
			if _, ok := m.cooldowns[2]; !ok {
				t.Error("refresh failure should place milestone on cooldown")
			}
		})
	}
}

func TestLifecycleRefreshUnavailableKeepsMilestoneOpen(t *testing.T) {
	f := &fakeLifecycle{milestones: []github.MilestoneInfo{completeMilestone()}}
	m := f.manager(t, false, true, false)
	m.deps.getMilestone = nil
	if m.onIdle(context.Background()).Changed || len(f.closedMilestones) != 0 {
		t.Errorf("milestone closed without refresh: %v", f.closedMilestones)
	}
}

func TestLifecycleRemainingChangeAfterArchiveKeepsMilestoneOpen(t *testing.T) {
	f := &fakeLifecycle{
		milestones: []github.MilestoneInfo{completeMilestone()},
		milestoneIssues: map[string][]github.Issue{
			testMilestoneTitle: {feature(9, "CLOSED", "openspec/changes/other-change/")},
		},
		existing:       map[string]bool{"lifecycle-auto": true, "other-change": true},
		keepAfterMerge: map[string]bool{"other-change": true},
		archiveURL:     "https://github.com/o/r/pull/50",
		outcome:        runner.PRMerged,
	}
	f.afterMerge = func() {
		// Removing a reference after the merge still requires verifying it.
		delete(f.milestoneIssues, testMilestoneTitle)
	}
	m := f.manager(t, false, true, true)
	if m.onIdle(context.Background()).Changed {
		t.Error("onIdle should not report a change")
	}
	if len(f.closedMilestones) != 0 {
		t.Errorf("milestone closed with remaining change: %v", f.closedMilestones)
	}
	if f.syncs != 2 {
		t.Errorf("origin/main refreshed %d times, want 2", f.syncs)
	}
	if _, ok := m.cooldowns[2]; !ok {
		t.Error("remaining change should place milestone on cooldown")
	}
}

func TestLifecycleNewChangeAfterArchiveKeepsMilestoneOpen(t *testing.T) {
	f := &fakeLifecycle{
		milestones: []github.MilestoneInfo{completeMilestone()},
		existing:   map[string]bool{"lifecycle-auto": true},
		archiveURL: "https://github.com/o/r/pull/50",
		outcome:    runner.PRMerged,
	}
	f.afterMerge = func() {
		// A new Feature referencing another active change is added while
		// waiting for the archive merge.
		f.existing["new-change"] = true
		f.milestoneIssues = map[string][]github.Issue{
			testMilestoneTitle: {feature(12, "CLOSED", "openspec/changes/new-change/")},
		}
	}
	m := f.manager(t, false, true, true)
	if m.onIdle(context.Background()).Changed || len(f.closedMilestones) != 0 {
		t.Errorf("milestone closed with new active change: %v", f.closedMilestones)
	}
	if _, ok := m.cooldowns[2]; !ok {
		t.Error("new active change should place milestone on cooldown")
	}
}

func TestLifecycleFinalRecheckDefersNewReferences(t *testing.T) {
	for _, source := range []string{"milestone", "feature"} {
		t.Run(source, func(t *testing.T) {
			f := &fakeLifecycle{
				milestones: []github.MilestoneInfo{completeMilestone()},
				existing:   map[string]bool{"lifecycle-auto": true},
				archiveURL: "https://github.com/o/r/pull/50",
				outcome:    runner.PRMerged,
			}
			m := f.manager(t, false, true, true)
			syncMain := m.deps.syncOriginMain
			m.deps.syncOriginMain = func(ctx context.Context) error {
				err := syncMain(ctx)
				if f.syncs == 2 {
					// The set being verified is already fixed. Replace the
					// reference so comparing only the counts would miss it.
					const ref = "openspec/changes/late-change/"
					f.existing["late-change"] = true
					f.milestones[0].Description = ""
					if source == "milestone" {
						f.milestones[0].Description = ref
					} else {
						f.milestoneIssues = map[string][]github.Issue{
							testMilestoneTitle: {feature(12, "CLOSED", ref)},
						}
					}
				}
				return err
			}
			if got := m.onIdle(context.Background()); got.Changed || got.Failed || len(f.closedMilestones) != 0 {
				t.Fatalf("expected deferral, got %+v, closed %v", got, f.closedMilestones)
			}
			if !m.onIdle(context.Background()).Changed || !reflect.DeepEqual(f.archiveChanges, []string{"late-change"}) {
				t.Fatalf("expected archive of late change before closure, got %v", f.archiveChanges)
			}
		})
	}
}

func TestLifecycleNewReferenceWithoutArchiveIsVerified(t *testing.T) {
	listed := completeMilestone() // references lifecycle-auto, already archived
	fresh := listed
	fresh.Description = "See openspec/changes/lifecycle-auto/ and openspec/changes/late-change/"
	f := &fakeLifecycle{
		milestones: []github.MilestoneInfo{listed},
		existing:   map[string]bool{"late-change": true},
	}
	m := f.manager(t, false, true, true)
	syncMain := m.deps.syncOriginMain
	m.deps.syncOriginMain = func(ctx context.Context) error {
		err := syncMain(ctx)
		if f.syncs == 1 {
			f.refreshed = map[int]github.MilestoneInfo{listed.Number: fresh}
		}
		return err
	}
	if m.onIdle(context.Background()).Changed || len(f.closedMilestones) != 0 {
		t.Errorf("milestone closed with newly referenced active change: %v", f.closedMilestones)
	}
	if f.syncs != 2 {
		t.Errorf("origin/main refreshed %d times, want 2", f.syncs)
	}

	// Once the late change is archived the milestone closes.
	delete(f.existing, "late-change")
	m.now = func() time.Time { return time.Unix(1000, 0).Add(m.poll) }
	if !m.onIdle(context.Background()).Changed {
		t.Fatal("onIdle should close the milestone after the late change is archived")
	}
	if !reflect.DeepEqual(f.closedMilestones, []int{2}) {
		t.Errorf("closed milestones = %v, want [2]", f.closedMilestones)
	}
}

func TestLifecycleDisabledDoesNothing(t *testing.T) {
	f := &fakeLifecycle{
		issues:     []github.Issue{feature(9, "OPEN", "- [x] #10"), task(10, "CLOSED", "")},
		milestones: []github.MilestoneInfo{completeMilestone()},
	}
	m := f.manager(t, false, false, true)
	if m.enabled() {
		t.Error("manager should be disabled")
	}
	if m.onIdle(context.Background()).Changed || len(f.closedIssues) != 0 || len(f.closedMilestones) != 0 {
		t.Error("disabled manager changed state")
	}
}

func TestBuildArchivePrompt(t *testing.T) {
	dir := t.TempDir()
	skill := filepath.Join(dir, ".agents", "skills", "archive-milestone")
	if err := os.MkdirAll(skill, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skill, "SKILL.md"), []byte("ARCHIVE SKILL"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := buildArchivePrompt(&config.Config{}, dir, completeMilestone(), []string{"a", "b"})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"ARCHIVE SKILL", "## Milestone #2", "**Title:** release/0.0.3",
		"spec/archive-milestone-2", "**Date:** ", "`openspec/changes/a/`", "`openspec/changes/b/`",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("prompt missing %q:\n%s", want, got)
		}
	}
	if _, err := buildArchivePrompt(&config.Config{ArchiveSkill: "missing.md"}, dir, completeMilestone(), nil); err == nil {
		t.Error("expected error for missing skill file")
	}
}

func TestPoolOnIdleRunsOnlyWhenIdle(t *testing.T) {
	gh := &fakeGitHub{issues: []int{1}}
	var idleCalls atomic.Int32
	var working atomic.Bool
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	p := newTestPool(gh, 1, false, func(_ context.Context, _ int, issue github.Issue) factory.WorkResult {
		working.Store(true)
		time.Sleep(30 * time.Millisecond)
		gh.closeIssue(issue.Number)
		working.Store(false)
		return factory.WorkMerged
	})
	p.OnIdle = func(context.Context) factory.IdleResult {
		if working.Load() {
			t.Error("onIdle called while a worker is active")
		}
		if idleCalls.Add(1) >= 2 {
			cancel()
		}
		return factory.IdleResult{}
	}
	waitDone(t, runPool(ctx, t, p))
	if idleCalls.Load() < 2 {
		t.Errorf("onIdle calls = %d, want >= 2", idleCalls.Load())
	}
}

func TestPoolOnIdleChangeReevaluatesImmediately(t *testing.T) {
	gh := &fakeGitHub{}
	var calls atomic.Int32
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p := newTestPool(gh, 1, false, func(context.Context, int, github.Issue) factory.WorkResult { return factory.WorkMerged })
	p.Poll = time.Hour // a sleep would hang the test
	p.OnIdle = func(context.Context) factory.IdleResult {
		if calls.Add(1) == 3 {
			cancel()
			return factory.IdleResult{}
		}
		return factory.IdleResult{Changed: true}
	}
	waitDone(t, runPool(ctx, t, p))
	if calls.Load() != 3 {
		t.Errorf("onIdle calls = %d, want 3", calls.Load())
	}
}

func TestPoolOnceRunsOnIdleAfterBatch(t *testing.T) {
	for name, issues := range map[string][]int{"no issues": nil, "after batch": {1, 2}} {
		t.Run(name, func(t *testing.T) {
			gh := &fakeGitHub{issues: issues}
			var active, idleCalls atomic.Int32
			p := newTestPool(gh, 2, true, func(context.Context, int, github.Issue) factory.WorkResult {
				active.Add(1)
				time.Sleep(10 * time.Millisecond)
				active.Add(-1)
				return factory.WorkMerged
			})
			p.Poll = time.Hour
			p.OnIdle = func(context.Context) factory.IdleResult {
				if active.Load() != 0 {
					t.Error("onIdle called with active workers")
				}
				idleCalls.Add(1)
				return factory.IdleResult{Changed: true}
			}
			waitDone(t, runPool(context.Background(), t, p))
			if idleCalls.Load() != 1 {
				t.Errorf("onIdle calls under --once = %d, want 1", idleCalls.Load())
			}
		})
	}
}

// TestLifecycleOnIdleReportsFailures checks that onIdle reports operational
// failures (for the --once exit code) but not normal skips or cancellation.
func TestLifecycleOnIdleReportsFailures(t *testing.T) {
	boom := errors.New("boom")
	for _, tc := range []struct {
		name     string
		setup    func(f *fakeLifecycle, m *lifecycleManager)
		cancel   bool
		wantFail bool
	}{
		{"success", func(*fakeLifecycle, *lifecycleManager) {}, false, false},
		{"issue listing", func(_ *fakeLifecycle, m *lifecycleManager) {
			m.deps.listAllIssues = func(context.Context) ([]github.Issue, error) { return nil, boom }
		}, false, true},
		{"feature close", func(_ *fakeLifecycle, m *lifecycleManager) {
			m.deps.closeIssue = func(context.Context, int, string) error { return boom }
		}, false, true},
		{"sub-issue data", func(f *fakeLifecycle, _ *lifecycleManager) {
			f.subIssueErr = map[int]error{9: boom}
		}, false, true},
		{"milestone listing", func(_ *fakeLifecycle, m *lifecycleManager) {
			m.deps.listMilestones = func(context.Context) ([]github.MilestoneInfo, error) { return nil, boom }
		}, false, true},
		{"archive", func(f *fakeLifecycle, _ *lifecycleManager) {
			f.existing = map[string]bool{"lifecycle-auto": true}
			f.archiveErr = boom
		}, false, true},
		{"archive PR closed", func(f *fakeLifecycle, _ *lifecycleManager) {
			f.existing = map[string]bool{"lifecycle-auto": true}
			f.archiveURL = "https://github.com/o/r/pull/50"
			f.outcome = runner.PRClosed
		}, false, true},
		{"milestone refresh", func(f *fakeLifecycle, _ *lifecycleManager) {
			f.refreshErr = boom
		}, false, true},
		{"milestone close", func(_ *fakeLifecycle, m *lifecycleManager) {
			m.deps.closeMilestone = func(context.Context, int) error { return boom }
		}, false, true},
		{"ineligible milestone", func(f *fakeLifecycle, _ *lifecycleManager) {
			ms := completeMilestone()
			ms.OpenIssues = 1
			f.refreshed = map[int]github.MilestoneInfo{ms.Number: ms}
		}, false, false},
		{"canceled", func(_ *fakeLifecycle, m *lifecycleManager) {
			m.deps.listAllIssues = func(ctx context.Context) ([]github.Issue, error) { return nil, ctx.Err() }
		}, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeLifecycle{
				issues:     []github.Issue{feature(9, "OPEN", "- [x] #10\n"), task(10, "CLOSED", "")},
				milestones: []github.MilestoneInfo{completeMilestone()},
			}
			m := f.manager(t, true, true, true)
			tc.setup(f, m)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tc.cancel {
				cancel()
			}
			want := factory.IdleResult{Changed: !tc.cancel, Failed: tc.wantFail}
			if got := m.onIdle(ctx); got != want {
				t.Errorf("onIdle = %+v, want %+v", got, want)
			}
		})
	}
}

func TestLifecycleOnIdleContinuesAfterIndependentFailures(t *testing.T) {
	first := completeMilestone()
	second := first
	second.Number++
	f := &fakeLifecycle{
		issues: []github.Issue{
			feature(9, "OPEN", "- [x] #11"),
			feature(10, "OPEN", "- [x] #11"),
			task(11, "CLOSED", ""),
		},
		subIssueErr: map[int]error{9: errors.New("sub-issue lookup failed")},
		milestones:  []github.MilestoneInfo{first, second},
	}
	m := f.manager(t, true, true, false)
	closeMilestone := m.deps.closeMilestone
	m.deps.closeMilestone = func(ctx context.Context, n int) error {
		if n == first.Number {
			return errors.New("milestone closure failed")
		}
		return closeMilestone(ctx, n)
	}

	want := factory.IdleResult{Changed: true, Failed: true}
	if got := m.onIdle(context.Background()); got != want {
		t.Errorf("onIdle = %+v, want %+v", got, want)
	}
	if len(f.closedIssues) != 1 || f.closedIssues[10] == "" {
		t.Errorf("closed features = %v, want only feature 10", f.closedIssues)
	}
	if !reflect.DeepEqual(f.closedMilestones, []int{second.Number}) {
		t.Errorf("closed milestones = %v, want [%d]", f.closedMilestones, second.Number)
	}
}

func TestLifecycleOnIdleCancellationPreservesEarlierResults(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	first := completeMilestone()
	second := first
	second.Number++
	f := &fakeLifecycle{
		issues: []github.Issue{
			feature(9, "OPEN", "- [x] #11"),
			feature(10, "OPEN", "- [x] #11"),
			task(11, "CLOSED", ""),
		},
		subIssueErr:   map[int]error{9: errors.New("sub-issue lookup failed")},
		milestones:    []github.MilestoneInfo{first, second},
		existing:      map[string]bool{"lifecycle-auto": true},
		openArchivePR: "https://github.com/o/r/pull/50",
	}
	m := f.manager(t, true, true, true)
	waits := 0
	m.deps.waitForMerge = func(context.Context, github.ArchivePR) runner.PROutcome {
		waits++
		cancel()
		return runner.PRCanceled
	}

	want := factory.IdleResult{Changed: true, Failed: true}
	if got := m.onIdle(ctx); got != want {
		t.Errorf("onIdle = %+v, want %+v", got, want)
	}
	if waits != 1 || f.issuesCalls != 1 || len(f.closedMilestones) != 0 || len(m.cooldowns) != 0 {
		t.Errorf("after cancellation: waits=%d issue listings=%d closed=%v cooldowns=%v",
			waits, f.issuesCalls, f.closedMilestones, m.cooldowns)
	}
}

func TestLifecycleOnIdleOperationShutdown(t *testing.T) {
	for _, tc := range []struct {
		name       string
		features   bool
		milestones bool
		archive    bool
		wantFailed bool
		interrupt  func(*lifecycleManager, context.CancelFunc)
	}{
		{
			name: "close feature", features: true,
			interrupt: func(m *lifecycleManager, cancel context.CancelFunc) {
				m.deps.closeIssue = func(ctx context.Context, _ int, _ string) error {
					cancel()
					return fmt.Errorf("close issue: %w", ctx.Err())
				}
			},
		},
		{
			name: "close milestone", milestones: true,
			interrupt: func(m *lifecycleManager, cancel context.CancelFunc) {
				m.deps.closeMilestone = func(ctx context.Context, _ int) error {
					cancel()
					return fmt.Errorf("close milestone: %w", ctx.Err())
				}
			},
		},
		{
			name: "archive wait", milestones: true, archive: true,
			interrupt: func(m *lifecycleManager, cancel context.CancelFunc) {
				m.deps.waitForMerge = func(context.Context, github.ArchivePR) runner.PROutcome {
					cancel()
					return runner.PRCanceled
				}
			},
		},
		{
			name: "archive closed before shutdown", milestones: true, archive: true, wantFailed: true,
			interrupt: func(m *lifecycleManager, cancel context.CancelFunc) {
				m.deps.waitForMerge = func(context.Context, github.ArchivePR) runner.PROutcome {
					cancel()
					return runner.PRClosed
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			f := &fakeLifecycle{
				issues:        []github.Issue{feature(9, "OPEN", "- [x] #10"), task(10, "CLOSED", "")},
				milestones:    []github.MilestoneInfo{completeMilestone()},
				existing:      map[string]bool{"lifecycle-auto": true},
				openArchivePR: "https://github.com/o/r/pull/50",
			}
			m := f.manager(t, tc.features, tc.milestones, tc.archive)
			var logs bytes.Buffer
			m.logger = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn}))
			tc.interrupt(m, cancel)

			want := factory.IdleResult{Failed: tc.wantFailed}
			if got := m.onIdle(ctx); got != want {
				t.Errorf("onIdle = %+v, want %+v", got, want)
			}
			if ctx.Err() != context.Canceled {
				t.Fatal("operation did not reach cancellation")
			}
			if (len(m.cooldowns) != 0) != tc.wantFailed || (logs.Len() != 0) != tc.wantFailed {
				t.Errorf("cooldowns=%v, warning/error logs=%q, want failure diagnostics=%v", m.cooldowns, logs.String(), tc.wantFailed)
			}
		})
	}
}

func TestLifecycleOnIdleFailureIsPerPass(t *testing.T) {
	f := &fakeLifecycle{milestones: []github.MilestoneInfo{completeMilestone()}, refreshErr: errors.New("boom")}
	m := f.manager(t, false, true, false)
	now := m.clock()
	m.now = func() time.Time { return now }
	ctx := context.Background()
	if got := m.onIdle(ctx); got != (factory.IdleResult{Failed: true}) {
		t.Fatalf("first pass = %+v, want failure without change", got)
	}
	f.refreshErr = nil
	if got := m.onIdle(ctx); got != (factory.IdleResult{}) {
		t.Errorf("pass during cooldown = %+v, want no failure or change", got)
	}
	now = now.Add(m.poll)
	if got := m.onIdle(ctx); got != (factory.IdleResult{Changed: true}) {
		t.Errorf("pass after cooldown = %+v, want change without failure", got)
	}
}

// pauseThenResume simulates an archive coder interrupted by a provider quota:
// mutate changes GitHub or origin/main during the pause, then the runner
// calls the post-pause recheck and next decides the result.
func pauseThenResume(t *testing.T, mutate func(), next func(archiveResumePlan) (github.ArchivePR, error)) func(context.Context, archiveResumeFunc) (github.ArchivePR, error) {
	t.Helper()
	return func(ctx context.Context, resume archiveResumeFunc) (github.ArchivePR, error) {
		if resume == nil {
			t.Fatal("runArchive received no post-pause recheck")
		}
		mutate()
		plan, err := resume(ctx)
		if err != nil {
			return github.ArchivePR{}, fmt.Errorf("recheck milestone after quota pause: %w", err)
		}
		return next(plan)
	}
}

// TestLifecycleArchivePauseIneligibleMilestoneStaysOpen checks that a
// Milestone that gained an open issue during an archive pause is neither
// archived further nor closed, and is not treated as a failure.
func TestLifecycleArchivePauseIneligibleMilestoneStaysOpen(t *testing.T) {
	f := &fakeLifecycle{
		milestones: []github.MilestoneInfo{completeMilestone()},
		existing:   map[string]bool{"lifecycle-auto": true},
		outcome:    runner.PRMerged,
	}
	f.onArchive = pauseThenResume(t, func() {
		reopened := completeMilestone()
		reopened.OpenIssues = 1
		f.refreshed = map[int]github.MilestoneInfo{2: reopened}
	}, func(archiveResumePlan) (github.ArchivePR, error) {
		t.Fatal("archive resumed for an ineligible milestone")
		return github.ArchivePR{}, nil
	})
	m := f.manager(t, false, true, true)
	if got := m.onIdle(context.Background()); got.Changed || got.Failed {
		t.Errorf("onIdle = %+v, want no change and no failure", got)
	}
	if len(f.closedMilestones) != 0 || len(f.waited) != 0 {
		t.Errorf("acted on ineligible milestone: closed=%v waited=%v", f.closedMilestones, f.waited)
	}
	if _, ok := m.cooldowns[2]; ok {
		t.Error("ineligible milestone placed on failure cooldown")
	}
}

func TestLifecycleArchivePauseIdentityConflictEntersCooldown(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake gh requires /bin/sh")
	}
	dir := t.TempDir()
	const script = `#!/bin/sh
printf '%s\n' "$ARCHIVE_PR_TEST_RESPONSE"
`
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	const response = `[{
		"number":42,"html_url":"https://github.com/o/r/pull/42","state":"open",
		"head":{"ref":"spec/archive-milestone-2"%s},
		"base":{"ref":"main","repo":{"full_name":"o/r"}},
		"milestone":{"number":%d}
	}]`
	tests := []struct {
		name      string
		responses []string
	}{
		{
			name:      "confirmed mismatch",
			responses: []string{"[]", fmt.Sprintf(response, `,"repo":{"full_name":"o/r"}`, 4)},
		},
		{
			name:      "deleted head after incomplete response",
			responses: []string{"[]", fmt.Sprintf(response, "", 2), fmt.Sprintf(response, `,"repo":null`, 2)},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ms := completeMilestone()
			other := github.MilestoneInfo{Number: 3, Title: "release/0.0.4", State: "open", ClosedIssues: 1}
			f := &fakeLifecycle{
				milestones: []github.MilestoneInfo{ms, other},
				existing:   map[string]bool{"lifecycle-auto": true},
			}
			f.onArchive = pauseThenResume(t, func() {}, func(archiveResumePlan) (github.ArchivePR, error) {
				t.Fatal("resumed archive after finding a conflicting PR identity")
				return github.ArchivePR{}, nil
			})
			m := f.manager(t, false, true, true)
			m.poll = time.Millisecond
			var lookups int
			m.deps.findArchivePR = func(ctx context.Context, number int) (github.ArchivePR, error) {
				if number == other.Number {
					return github.ArchivePR{}, nil
				}
				if lookups >= len(tt.responses) {
					t.Fatal("retried the lookup after a confirmed identity conflict")
				}
				t.Setenv("ARCHIVE_PR_TEST_RESPONSE", tt.responses[lookups])
				lookups++
				return github.FindOpenArchivePR(ctx, m.owner, m.repo, number)
			}

			ctx := context.Background()
			if got := m.onIdle(ctx); got != (factory.IdleResult{Changed: true, Failed: true}) {
				t.Errorf("onIdle = %+v, want archive failure and closure of the next milestone", got)
			}
			if lookups != len(tt.responses) || f.archiveRuns != 1 || len(f.waited) != 0 ||
				!reflect.DeepEqual(f.closedMilestones, []int{other.Number}) {
				t.Errorf("lookups=%d runs=%d waited=%v closed=%v", lookups, f.archiveRuns, f.waited, f.closedMilestones)
			}
			if until, want := m.cooldowns[ms.Number], m.clock().Add(m.poll); !until.Equal(want) {
				t.Errorf("cooldown = %v, want %v", until, want)
			}
			f.milestones = f.milestones[:1]
			if got := m.onIdle(ctx); got != (factory.IdleResult{}) {
				t.Errorf("pass during cooldown = %+v, want no failure or change", got)
			}
		})
	}
}

// TestLifecycleArchivePauseReusesOpenArchivePR checks that an archive PR
// opened during the pause is reused: no second archive PR is created and the
// milestone closes only after that PR merges and the final checks pass.
func TestLifecycleArchivePauseReusesOpenArchivePR(t *testing.T) {
	const existingPR = "https://github.com/o/r/pull/60"
	f := &fakeLifecycle{
		milestones: []github.MilestoneInfo{completeMilestone()},
		existing:   map[string]bool{"lifecycle-auto": true},
		outcome:    runner.PRMerged,
	}
	f.onArchive = pauseThenResume(t, func() {
		f.openArchivePR = existingPR
		counted := completeMilestone()
		counted.OpenIssues = 1
		f.refreshed = map[int]github.MilestoneInfo{counted.Number: counted}
	}, func(plan archiveResumePlan) (github.ArchivePR, error) {
		if plan.openPR != testArchivePR(existingPR, 2) {
			t.Fatalf("plan = %+v, want open PR %s", plan, existingPR)
		}
		return plan.openPR, nil
	})
	f.afterMerge = func() { f.refreshed = nil }
	m := f.manager(t, false, true, true)
	wait := m.deps.waitForMerge
	m.deps.waitForMerge = func(ctx context.Context, pr github.ArchivePR) runner.PROutcome {
		if pr != testArchivePR(existingPR, 2) {
			t.Fatalf("waiting on %+v, want the PR verified after the pause", pr)
		}
		return wait(ctx, pr)
	}
	if !m.onIdle(context.Background()).Changed {
		t.Fatal("milestone should close after the reused archive PR merges")
	}
	if f.archiveRuns != 1 || !reflect.DeepEqual(f.waited, []string{existingPR}) {
		t.Errorf("archive runs = %d, waited = %v; want one run waiting on %s", f.archiveRuns, f.waited, existingPR)
	}
	if !reflect.DeepEqual(f.closedMilestones, []int{2}) {
		t.Errorf("closed milestones = %v, want [2]", f.closedMilestones)
	}
}

// TestLifecycleArchivePauseRefreshesReferences checks that a change
// referenced during the pause is added to the resumed archive and to the
// final closure checks.
func TestLifecycleArchivePauseRefreshesReferences(t *testing.T) {
	for _, archivedLate := range []bool{true, false} {
		t.Run(fmt.Sprintf("late change archived=%v", archivedLate), func(t *testing.T) {
			f := &fakeLifecycle{
				milestones: []github.MilestoneInfo{completeMilestone()},
				existing:   map[string]bool{"lifecycle-auto": true},
				outcome:    runner.PRMerged,
			}
			if !archivedLate {
				f.keepAfterMerge = map[string]bool{"late-change": true}
			}
			var resumed []string
			f.onArchive = pauseThenResume(t, func() {
				f.existing["late-change"] = true
				f.milestoneIssues = map[string][]github.Issue{
					testMilestoneTitle: {feature(12, "CLOSED", "openspec/changes/late-change/")},
				}
			}, func(plan archiveResumePlan) (github.ArchivePR, error) {
				resumed = plan.changes
				return testArchivePR("https://github.com/o/r/pull/61", 2), nil
			})
			m := f.manager(t, false, true, true)
			closed := m.onIdle(context.Background()).Changed
			if want := []string{"late-change", "lifecycle-auto"}; !reflect.DeepEqual(resumed, want) {
				t.Errorf("resumed changes = %v, want %v", resumed, want)
			}
			if closed != archivedLate || (len(f.closedMilestones) == 1) != archivedLate {
				t.Errorf("closed = %v (%v), want %v", closed, f.closedMilestones, archivedLate)
			}
		})
	}
}

// TestLifecycleArchivePauseNothingLeftVerifiesBeforeClosure checks that
// changes archived externally during the pause end the archive without a new
// PR, and that closure still follows a refreshed verification and recheck.
func TestLifecycleArchivePauseNothingLeftVerifiesBeforeClosure(t *testing.T) {
	f := &fakeLifecycle{
		milestones: []github.MilestoneInfo{completeMilestone()},
		existing:   map[string]bool{"lifecycle-auto": true},
	}
	f.onArchive = pauseThenResume(t, func() { delete(f.existing, "lifecycle-auto") }, func(plan archiveResumePlan) (github.ArchivePR, error) {
		if plan.openPR.Number != 0 || len(plan.changes) != 0 {
			t.Fatalf("plan = %+v, want nothing left", plan)
		}
		return github.ArchivePR{}, errArchiveNotNeeded
	})
	m := f.manager(t, false, true, true)
	if !m.onIdle(context.Background()).Changed {
		t.Fatal("milestone should close once nothing is left to archive")
	}
	if len(f.waited) != 0 {
		t.Errorf("waited on %v without an archive PR", f.waited)
	}
	if f.syncs != 3 {
		t.Errorf("origin/main refreshed %d times, want 3 (resolve, resume, verify)", f.syncs)
	}
}

// TestLifecycleArchivePauseRetriesTransientRecheckErrors checks that a
// failed GitHub query after the pause is retried instead of abandoning the
// retained archive.
func TestLifecycleArchivePauseRetriesTransientRecheckErrors(t *testing.T) {
	f := &fakeLifecycle{
		milestones: []github.MilestoneInfo{completeMilestone()},
		existing:   map[string]bool{"lifecycle-auto": true},
		outcome:    runner.PRMerged,
	}
	f.onArchive = pauseThenResume(t, func() { f.refreshErr = errors.New("gh: 502") }, func(archiveResumePlan) (github.ArchivePR, error) {
		return testArchivePR("https://github.com/o/r/pull/62", 2), nil
	})
	m := f.manager(t, false, true, true)
	m.poll = time.Millisecond
	getMilestone := m.deps.getMilestone
	var refreshes int
	m.deps.getMilestone = func(ctx context.Context, n int) (github.MilestoneInfo, error) {
		refreshes++
		if refreshes == 2 {
			f.refreshErr = nil
		}
		return getMilestone(ctx, n)
	}
	if !m.onIdle(context.Background()).Changed {
		t.Fatal("milestone should close after the recheck recovers")
	}
	if refreshes < 2 {
		t.Errorf("recheck not retried: %d refreshes", refreshes)
	}
}

func archiveLoop(gate *providerGate, coder runner.Coder, dir string, resume archiveResumeFunc) archiveCoderLoop {
	return archiveCoderLoop{
		gate:     gate,
		coder:    gatedCoder{gate: gate, inner: coder, provider: "claude", role: roleArchive},
		provider: "claude",
		dir:      dir,
		logger:   discardLogger(),
		build:    func(changes []string) (string, error) { return "archive " + strings.Join(changes, ","), nil },
		resume:   resume,
	}
}

func TestArchiveHarnessShutdownKeepsObservedOutcome(t *testing.T) {
	for _, tc := range []struct {
		name       string
		once       bool
		err        error
		wantFailed bool
		status     store.Status
		stepStatus string
	}{
		{"completed timeout", true, context.DeadlineExceeded, true, store.StatusFailed, stepStatusError},
		{"quota in once mode", true, quotaErr(time.Time{}), true, store.StatusFailed, stepStatusQuota},
		{"quota in continuous mode", false, quotaErr(time.Time{}), false, store.StatusInterrupted, stepStatusQuota},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			env := startTeleEnv(t, 1, nil)
			gate := newProviderGate(nil, nil, tc.once, "claude", discardLogger())
			coder := &scriptedCoder{step: func(int, string, string) (*runner.CoderResult, error) {
				cancel()
				return nil, tc.err
			}}
			dir := t.TempDir()
			f := &fakeLifecycle{
				milestones: []github.MilestoneInfo{completeMilestone()},
				existing:   map[string]bool{"lifecycle-auto": true},
				onArchive: func(ctx context.Context, _ archiveResumeFunc) (github.ArchivePR, error) {
					recheck := func(context.Context) (archiveResumePlan, error) {
						t.Error("milestone rechecked after shutdown")
						return archiveResumePlan{}, ctx.Err()
					}
					_, err := archiveLoop(gate, coder, dir, recheck).run(ctx, []string{"lifecycle-auto"})
					return github.ArchivePR{}, err
				},
			}
			m := f.manager(t, false, true, true)
			m.tele = env.tele
			if got, want := m.onIdle(ctx), (factory.IdleResult{Failed: tc.wantFailed}); got != want {
				t.Errorf("idle result = %+v, want %+v", got, want)
			}
			if coder.calls() != 1 || len(f.closedMilestones) != 0 || len(f.waited) != 0 || (len(m.cooldowns) != 0) != tc.wantFailed {
				t.Errorf("coder calls = %d, closed = %v, waits = %v, cooldowns = %v",
					coder.calls(), f.closedMilestones, f.waited, m.cooldowns)
			}
			runs := env.runs()
			if len(runs) != 1 {
				t.Fatalf("recorded %d archive runs, want 1", len(runs))
			}
			run := runs[0]
			if run.Status != tc.status || len(run.Steps) != 1 || run.Steps[0].Status != tc.stepStatus {
				t.Errorf("status = %s, steps = %v, want %s and step %s", run.Status, run.Steps, tc.status, tc.stepStatus)
			}
		})
	}
}

// TestArchiveCoderLoopResumesInRetainedWorktree checks that a quota failure
// keeps the worktree and partial edits, waits for the shared pause, rechecks
// the milestone and resumes with the refreshed changes and a continuation
// instruction.
func TestArchiveCoderLoopResumesInRetainedWorktree(t *testing.T) {
	pc := runner.NewPauseCoordinator(runner.PauseOptions{Logger: discardLogger()})
	gate := newProviderGate(pc, nil, false, "claude", discardLogger())
	dir := t.TempDir()
	partial := filepath.Join(dir, "partial.md")
	coder := &scriptedCoder{step: func(n int, _, _ string) (*runner.CoderResult, error) {
		if n == 1 {
			if err := os.WriteFile(partial, []byte("moved\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			return nil, quotaErr(time.Now().Add(30 * time.Millisecond))
		}
		if _, err := os.Stat(partial); err != nil {
			t.Errorf("partial archive edit lost before resume: %v", err)
		}
		return success()
	}}
	var rechecks atomic.Int32
	loop := archiveLoop(gate, coder, dir, func(context.Context) (archiveResumePlan, error) {
		rechecks.Add(1)
		return archiveResumePlan{changes: []string{"a", "late"}}, nil
	})
	res, err := loop.run(context.Background(), []string{"a"})
	if err != nil || res.resp == nil || res.resp.Status != "success" || res.openPR.Number != 0 {
		t.Fatalf("run = %+v, %v", res, err)
	}
	if coder.calls() != 2 || rechecks.Load() != 1 {
		t.Fatalf("coder calls = %d, rechecks = %d; want 2 and 1", coder.calls(), rechecks.Load())
	}
	if strings.Contains(coder.prompts[0], "Resuming after a provider quota pause") {
		t.Error("first attempt used the continuation prompt")
	}
	if p := coder.prompts[1]; !strings.HasPrefix(p, "archive a,late") || !strings.Contains(p, "Resuming after a provider quota pause") {
		t.Errorf("resume prompt = %q", p)
	}
	if res.prompt != "archive a,late" {
		t.Errorf("result prompt = %q, want the refreshed prompt without the note", res.prompt)
	}
	if pc.Status("claude").Paused {
		t.Error("successful resume did not lift the pause")
	}
}

// TestArchiveCoderLoopStopsAfterRecheck checks that an open archive PR is
// reused and that an ineligible milestone or nothing left to archive stops
// the loop without running the coder again.
func TestArchiveCoderLoopStopsAfterRecheck(t *testing.T) {
	cases := map[string]struct {
		plan    archiveResumePlan
		err     error
		wantErr error
		wantPR  github.ArchivePR
	}{
		"open archive PR": {plan: archiveResumePlan{openPR: testArchivePR("https://github.com/o/r/pull/60", 2)}, wantPR: testArchivePR("https://github.com/o/r/pull/60", 2)},
		"ineligible":      {err: fmt.Errorf("%w: reopened", errMilestoneIneligible), wantErr: errMilestoneIneligible},
		"nothing left":    {wantErr: errArchiveNotNeeded},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			pc := runner.NewPauseCoordinator(runner.PauseOptions{Logger: discardLogger()})
			gate := newProviderGate(pc, nil, false, "claude", discardLogger())
			coder := &scriptedCoder{step: func(int, string, string) (*runner.CoderResult, error) {
				return nil, quotaErr(time.Now().Add(10 * time.Millisecond))
			}}
			loop := archiveLoop(gate, coder, t.TempDir(), func(context.Context) (archiveResumePlan, error) { return tc.plan, tc.err })
			res, err := loop.run(context.Background(), []string{"a"})
			if tc.wantErr == nil && err != nil || tc.wantErr != nil && !errors.Is(err, tc.wantErr) || res.openPR != tc.wantPR {
				t.Fatalf("run = %+v, %v; want PR %+v, err %v", res, err, tc.wantPR, tc.wantErr)
			}
			if coder.calls() != 1 {
				t.Errorf("coder calls = %d, want 1", coder.calls())
			}
		})
	}
}

// TestArchiveCoderLoopOnceAndShutdown checks that --once never waits or
// rechecks, and that shutdown during the pause ends the wait without a new
// harness call.
func TestArchiveCoderLoopOnceAndShutdown(t *testing.T) {
	recheck := func(context.Context) (archiveResumePlan, error) {
		t.Error("milestone rechecked without a resume")
		return archiveResumePlan{}, nil
	}
	quota := func(int, string, string) (*runner.CoderResult, error) {
		return nil, quotaErr(time.Now().Add(time.Hour))
	}

	t.Run("once", func(t *testing.T) {
		gate := newProviderGate(nil, nil, true, "claude", discardLogger())
		coder := &scriptedCoder{step: quota}
		_, err := archiveLoop(gate, coder, t.TempDir(), recheck).run(context.Background(), []string{"a"})
		if _, ok := runner.AsQuotaError(err); !ok {
			t.Fatalf("err = %v, want the quota error", err)
		}
		if coder.calls() != 1 || len(gate.ExhaustedProviders()) != 1 {
			t.Errorf("coder calls = %d, exhausted = %v", coder.calls(), gate.ExhaustedProviders())
		}
	})

	t.Run("shutdown", func(t *testing.T) {
		pc := runner.NewPauseCoordinator(runner.PauseOptions{Logger: discardLogger()})
		gate := newProviderGate(pc, nil, false, "claude", discardLogger())
		coder := &scriptedCoder{step: quota}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		done := make(chan error, 1)
		go func() {
			_, err := archiveLoop(gate, coder, t.TempDir(), recheck).run(ctx, []string{"a"})
			done <- err
		}()
		waitFor(t, "pause", func() bool { return pc.Status("claude").Paused })
		cancel()
		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Errorf("err = %v, want context.Canceled", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("archive wait did not end on shutdown")
		}
		if coder.calls() != 1 {
			t.Errorf("coder calls = %d, want 1", coder.calls())
		}
	})
}
