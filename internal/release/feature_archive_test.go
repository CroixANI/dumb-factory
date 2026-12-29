package release

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"dumb-factory/internal/github"
)

type fakeFeatureEvidence struct {
	feature         github.FeatureIssue
	featureErr      error
	issues          []github.Issue
	issuesErr       error
	native          []github.RelatedIssue
	nativeErr       error
	milestones      []github.MilestoneInfo
	milestonesErr   error
	milestoneIssues map[int][]github.Issue
	milestoneErr    error
	existing        map[string]bool
	main            string
	mainErr         error
	calls           []string
}

func closedFeature(body string) github.FeatureIssue {
	return github.FeatureIssue{
		Issue: github.Issue{
			Number: 7, Title: "Feature", Body: body, State: "CLOSED",
			Labels: []github.Label{{Name: "type:feature"}},
		},
		StateReason: "completed",
	}
}

func closedIssue(n int, body string) github.Issue {
	return github.Issue{Number: n, Title: "t" + strconv.Itoa(n), Body: body, State: "CLOSED"}
}

func newFeatureEvidence() *fakeFeatureEvidence {
	feature := closedFeature("Archive openspec/changes/alpha and openspec/changes/beta.")
	return &fakeFeatureEvidence{
		feature: feature,
		issues: []github.Issue{
			feature.Issue,
			closedIssue(11, "native"),
			closedIssue(12, "native"),
		},
		native: []github.RelatedIssue{
			{Repo: "o/r", Number: 11, State: "CLOSED"},
			{Repo: "o/r", Number: 12, State: "CLOSED"},
		},
		existing: map[string]bool{"alpha": true, "beta": true},
		main:     "abc123",
	}
}

func (f *fakeFeatureEvidence) resolver() *FeatureArchiveResolver {
	return &FeatureArchiveResolver{
		owner:  "o",
		repo:   "r",
		logger: discardLogger(),
		ops: featureArchiveOps{
			getFeature: func(_ context.Context, n int) (github.FeatureIssue, error) {
				f.calls = append(f.calls, "feature #"+strconv.Itoa(n))
				return f.feature, f.featureErr
			},
			listAllIssues: func(context.Context) ([]github.Issue, error) {
				f.calls = append(f.calls, "issues")
				return f.issues, f.issuesErr
			},
			subIssues: func(_ context.Context, n int) ([]github.RelatedIssue, error) {
				f.calls = append(f.calls, "sub-issues #"+strconv.Itoa(n))
				return f.native, f.nativeErr
			},
			listMilestones: func(context.Context) ([]github.MilestoneInfo, error) {
				f.calls = append(f.calls, "milestones")
				return f.milestones, f.milestonesErr
			},
			listMilestoneIssues: func(_ context.Context, ms github.MilestoneInfo) ([]github.Issue, error) {
				f.calls = append(f.calls, "milestone "+ms.Title)
				return f.milestoneIssues[ms.Number], f.milestoneErr
			},
			refreshMain: func(context.Context) (string, error) {
				f.calls = append(f.calls, "refresh main")
				return f.main, f.mainErr
			},
			changeExists: func(_ context.Context, commit, name string) (bool, error) {
				f.calls = append(f.calls, "change "+name+"@"+commit)
				return f.existing[name], nil
			},
		},
	}
}

func (f *fakeFeatureEvidence) resolve(t *testing.T) (FeatureArchiveRequest, error) {
	t.Helper()
	return f.resolver().Resolve(context.Background(), 7)
}

func TestResolveFeatureArchiveWithNativeChildren(t *testing.T) {
	f := newFeatureEvidence()
	got, err := f.resolve(t)
	if err != nil {
		t.Fatal(err)
	}
	want := FeatureArchiveRequest{
		Repository: "o/r",
		Feature:    f.feature,
		Children:   []string{"#11", "#12"},
		Referenced: []string{"alpha", "beta"},
		Changes:    []string{"alpha", "beta"},
		MainCommit: "abc123",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("request = %+v\nwant %+v", got, want)
	}
	wantCalls := []string{"feature #7", "issues", "sub-issues #7", "refresh main", "change alpha@abc123", "change beta@abc123", "milestones"}
	if !reflect.DeepEqual(f.calls, wantCalls) {
		t.Fatalf("calls = %v, want %v", f.calls, wantCalls)
	}
	if got.NoWork() {
		t.Fatal("NoWork() = true with active changes")
	}
}

func TestResolveFeatureArchiveWithTextualChildren(t *testing.T) {
	f := newFeatureEvidence()
	f.feature.Body = "openspec/changes/alpha\n- [x] #21\n"
	f.issues = []github.Issue{f.feature.Issue, closedIssue(21, ""), closedIssue(22, "Part of #7"), closedIssue(23, "Part of #70")}
	f.native, f.nativeErr = nil, fmt.Errorf("graphql subIssues: %w", github.ErrUnsupported)
	got, err := f.resolve(t)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got.Children, []string{"#21", "#22"}) {
		t.Fatalf("children = %v", got.Children)
	}
}

func TestResolveFeatureArchiveWithForeignChildren(t *testing.T) {
	f := newFeatureEvidence()
	f.native = append(f.native, github.RelatedIssue{Repo: "Other/Repo", Number: 3, State: "CLOSED"})
	got, err := f.resolve(t)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got.Children, []string{"#11", "#12", "other/repo#3"}) {
		t.Fatalf("children = %v", got.Children)
	}

	f.native[2].State = "OPEN"
	if _, err := f.resolve(t); !errors.Is(err, ErrFeatureIneligible) || !strings.Contains(err.Error(), "other/repo#3") {
		t.Fatalf("open foreign child err = %v", err)
	}
}

func TestResolveFeatureArchiveRefusesOpenOrUnverifiedChildren(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*fakeFeatureEvidence)
		want   error
	}{
		{"open local child", func(f *fakeFeatureEvidence) {
			f.issues[1].State, f.native[0].State = "OPEN", "OPEN"
		}, ErrFeatureIneligible},
		{"open textual child", func(f *fakeFeatureEvidence) {
			f.issues = append(f.issues, github.Issue{Number: 13, Body: "Part of #7", State: "OPEN"})
		}, ErrFeatureIneligible},
		{"child missing from listing", func(f *fakeFeatureEvidence) { f.issues = f.issues[:2] }, ErrFeatureEvidence},
		{"sub-issue closed but listing open", func(f *fakeFeatureEvidence) { f.issues[1].State = "OPEN" }, ErrFeatureEvidence},
		{"sub-issue open but listing closed", func(f *fakeFeatureEvidence) { f.native[1].State = "OPEN" }, ErrFeatureEvidence},
		{"duplicate sub-issue states", func(f *fakeFeatureEvidence) {
			f.native = append(f.native, github.RelatedIssue{Repo: "o/r", Number: 11, State: "OPEN"})
		}, ErrFeatureEvidence},
		{"duplicate foreign states", func(f *fakeFeatureEvidence) {
			f.native = append(f.native,
				github.RelatedIssue{Repo: "x/y", Number: 1, State: "CLOSED"},
				github.RelatedIssue{Repo: "X/Y", Number: 1, State: "OPEN"})
		}, ErrFeatureEvidence},
		{"duplicate listing states", func(f *fakeFeatureEvidence) {
			f.issues = append(f.issues, github.Issue{Number: 12, State: "OPEN"})
		}, ErrFeatureEvidence},
		{"feature missing from listing", func(f *fakeFeatureEvidence) { f.issues = f.issues[1:] }, ErrFeatureEvidence},
		{"feature open in listing", func(f *fakeFeatureEvidence) { f.issues[0].State = "OPEN" }, ErrFeatureEvidence},
		{"sub-issues incomplete", func(f *fakeFeatureEvidence) {
			f.nativeErr = fmt.Errorf("graphql subIssues: %w", github.ErrIncomplete)
		}, ErrFeatureEvidence},
		{"listing failed", func(f *fakeFeatureEvidence) { f.issuesErr = errors.New("HTTP 502") }, ErrFeatureEvidence},
		{"no children", func(f *fakeFeatureEvidence) { f.native, f.issues = nil, f.issues[:1] }, ErrFeatureIneligible},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFeatureEvidence()
			tc.mutate(f)
			_, err := f.resolve(t)
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			for _, call := range f.calls {
				if call == "refresh main" {
					t.Fatalf("main pinned before children were verified: %v", f.calls)
				}
			}
		})
	}
}

func TestResolveFeatureArchiveRequiresCompletedFeatureWithoutMilestone(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*github.FeatureIssue)
		want   error
	}{
		{"open", func(f *github.FeatureIssue) { f.State, f.StateReason = "OPEN", "reopened" }, ErrFeatureIneligible},
		{"not planned", func(f *github.FeatureIssue) { f.StateReason = "not_planned" }, ErrFeatureIneligible},
		{"duplicate", func(f *github.FeatureIssue) { f.StateReason = "duplicate" }, ErrFeatureIneligible},
		{"absent reason", func(f *github.FeatureIssue) { f.StateReason = "" }, ErrFeatureIneligible},
		{"unknown reason", func(f *github.FeatureIssue) { f.StateReason = "reopened" }, ErrFeatureIneligible},
		{"milestone", func(f *github.FeatureIssue) { f.Milestone = &github.Milestone{Title: "release/0.1"} }, ErrFeatureIneligible},
		{"empty milestone", func(f *github.FeatureIssue) { f.Milestone = &github.Milestone{} }, ErrFeatureIneligible},
		{"not a feature", func(f *github.FeatureIssue) { f.Labels = []github.Label{{Name: "type:task"}} }, ErrFeatureIneligible},
		{"pull request", func(f *github.FeatureIssue) { f.IsPullRequest = true }, ErrFeatureIneligible},
		{"no references", func(f *github.FeatureIssue) { f.Body = "No change references." }, ErrFeatureIneligible},
		{"archive path only", func(f *github.FeatureIssue) { f.Body = "openspec/changes/archive/2026-01-01-alpha" }, ErrFeatureIneligible},
		{"other issue", func(f *github.FeatureIssue) { f.Number = 8 }, ErrFeatureEvidence},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFeatureEvidence()
			tc.mutate(&f.feature)
			_, err := f.resolve(t)
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			if !reflect.DeepEqual(f.calls, []string{"feature #7"}) {
				t.Fatalf("calls = %v, want only the feature read", f.calls)
			}
		})
	}

	f := newFeatureEvidence()
	f.feature.Labels = []github.Label{{Name: "Type:Feature"}}
	if _, err := f.resolve(t); err != nil {
		t.Fatalf("case-insensitive label err = %v", err)
	}
}

func TestResolveFeatureArchiveReadFailures(t *testing.T) {
	f := newFeatureEvidence()
	f.featureErr = fmt.Errorf("gh api: %w", github.ErrIncomplete)
	if _, err := f.resolve(t); !errors.Is(err, ErrFeatureEvidence) || !errors.Is(err, github.ErrIncomplete) {
		t.Fatalf("feature read err = %v", err)
	}

	if _, err := newFeatureEvidence().resolver().Resolve(context.Background(), 0); !errors.Is(err, ErrFeatureIneligible) {
		t.Fatalf("invalid number err = %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	f = newFeatureEvidence()
	f.featureErr = context.Canceled
	if _, err := f.resolver().Resolve(ctx, 7); !errors.Is(err, context.Canceled) || errors.Is(err, ErrFeatureEvidence) {
		t.Fatalf("canceled err = %v", err)
	}
}

func TestResolveFeatureArchivePinsMain(t *testing.T) {
	f := newFeatureEvidence()
	f.mainErr = errors.New("fetch failed")
	if _, err := f.resolve(t); !errors.Is(err, ErrFeatureEvidence) {
		t.Fatalf("refresh err = %v", err)
	}

	f = newFeatureEvidence()
	f.main = " "
	if _, err := f.resolve(t); !errors.Is(err, ErrFeatureEvidence) {
		t.Fatalf("empty revision err = %v", err)
	}

	f = newFeatureEvidence()
	resolver := f.resolver()
	resolver.ops.changeExists = func(context.Context, string, string) (bool, error) { return false, errors.New("ls-tree failed") }
	if _, err := resolver.Resolve(context.Background(), 7); !errors.Is(err, ErrFeatureEvidence) {
		t.Fatalf("ls-tree err = %v", err)
	}
}

func TestResolveFeatureArchiveWithoutActiveChanges(t *testing.T) {
	f := newFeatureEvidence()
	f.existing = map[string]bool{}
	f.milestonesErr = errors.New("must not list milestones")
	got, err := f.resolve(t)
	if err != nil {
		t.Fatal(err)
	}
	if !got.NoWork() || got.Changes != nil || !reflect.DeepEqual(got.Absent, []string{"alpha", "beta"}) {
		t.Fatalf("request = %+v", got)
	}

	f = newFeatureEvidence()
	f.existing = map[string]bool{"beta": true}
	got, err = f.resolve(t)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got.Changes, []string{"beta"}) || !reflect.DeepEqual(got.Absent, []string{"alpha"}) {
		t.Fatalf("request = %+v", got)
	}
}

func TestResolveFeatureArchiveRefusesOpenReleaseOverlap(t *testing.T) {
	release := github.MilestoneInfo{Number: 4, Title: "release/0.1", State: "open", ClosedIssues: 2}
	for _, tc := range []struct {
		name        string
		description string
		issues      []github.Issue
		want        error
	}{
		{"milestone description", "Ships openspec/changes/beta", nil, ErrFeatureIneligible},
		{"milestone feature", "", []github.Issue{{
			Number: 30, State: "OPEN", Body: "openspec/changes/alpha", Labels: []github.Label{{Name: "type:feature"}},
		}}, ErrFeatureIneligible},
		{"milestone task only", "", []github.Issue{{Number: 31, State: "OPEN", Body: "openspec/changes/alpha"}}, nil},
		{"absent change only", "openspec/changes/gamma", nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFeatureEvidence()
			ms := release
			ms.Description = tc.description
			f.milestones = []github.MilestoneInfo{ms}
			f.milestoneIssues = map[int][]github.Issue{4: tc.issues}
			_, err := f.resolve(t)
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			if tc.want != nil && !strings.Contains(err.Error(), "release/0.1") {
				t.Fatalf("err = %v, want the milestone title", err)
			}
		})
	}

	f := newFeatureEvidence()
	f.milestonesErr = fmt.Errorf("list: %w", github.ErrIncomplete)
	if _, err := f.resolve(t); !errors.Is(err, ErrFeatureEvidence) {
		t.Fatalf("milestone listing err = %v", err)
	}

	f = newFeatureEvidence()
	f.milestones = []github.MilestoneInfo{release}
	f.milestoneErr = fmt.Errorf("read 1 of 2 items: %w", github.ErrIncomplete)
	if _, err := f.resolve(t); !errors.Is(err, ErrFeatureEvidence) {
		t.Fatalf("milestone issues err = %v", err)
	}
}

func TestRecheckFeatureArchiveDetectsEligibilityChanges(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*fakeFeatureEvidence)
		want   error
	}{
		{"main moved", func(f *fakeFeatureEvidence) { f.main = "def456" }, nil},
		{"labels reordered", func(f *fakeFeatureEvidence) {
			f.feature.Labels = []github.Label{{Name: "docs"}, {Name: "TYPE:FEATURE"}}
		}, ErrFeatureRequestChanged},
		{"body edited", func(f *fakeFeatureEvidence) { f.feature.Body += " More." }, ErrFeatureRequestChanged},
		{"title edited", func(f *fakeFeatureEvidence) { f.feature.Title = "Renamed" }, ErrFeatureRequestChanged},
		{"child added", func(f *fakeFeatureEvidence) {
			f.issues = append(f.issues, closedIssue(13, "Part of #7"))
		}, ErrFeatureRequestChanged},
		{"change archived", func(f *fakeFeatureEvidence) { f.existing["beta"] = false }, ErrFeatureRequestChanged},
		{"reopened", func(f *fakeFeatureEvidence) { f.feature.State, f.feature.StateReason = "OPEN", "reopened" }, ErrFeatureIneligible},
		{"child reopened", func(f *fakeFeatureEvidence) {
			f.issues[2].State, f.native[1].State = "OPEN", "OPEN"
		}, ErrFeatureIneligible},
		{"release adopted change", func(f *fakeFeatureEvidence) {
			f.milestones = []github.MilestoneInfo{{Number: 4, Title: "release/0.1", Description: "openspec/changes/alpha"}}
		}, ErrFeatureIneligible},
		{"milestone assigned", func(f *fakeFeatureEvidence) { f.feature.Milestone = &github.Milestone{Title: "release/0.1"} }, ErrFeatureIneligible},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFeatureEvidence()
			resolver := f.resolver()
			prev, err := resolver.Resolve(context.Background(), 7)
			if err != nil {
				t.Fatal(err)
			}
			tc.mutate(f)
			fresh, err := resolver.Recheck(context.Background(), prev)
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			if tc.want == nil && fresh.MainCommit != "def456" {
				t.Fatalf("fresh main = %q, want the new revision", fresh.MainCommit)
			}
		})
	}
}

type pagedFeatureGH struct {
	t     *testing.T
	calls [][]string
}

func (p *pagedFeatureGH) page(path string, items []any) string {
	p.t.Helper()
	_, query, _ := strings.Cut(path, "?")
	values, err := url.ParseQuery(query)
	if err != nil {
		p.t.Fatal(err)
	}
	page, err := strconv.Atoi(values.Get("page"))
	if err != nil || page < 1 || values.Get("per_page") != "100" {
		p.t.Fatalf("bad paging in %s", path)
	}
	start := min((page-1)*100, len(items))
	end := min(start+100, len(items))
	raw, err := json.Marshal(items[start:end])
	if err != nil {
		p.t.Fatal(err)
	}
	return string(raw)
}

func restItem(n int, state, body string, labels ...string) map[string]any {
	names := []any{}
	for _, l := range labels {
		names = append(names, map[string]any{"name": l})
	}
	return map[string]any{"number": n, "title": "t" + strconv.Itoa(n), "body": body, "state": state, "labels": names, "milestone": nil}
}

func subIssueNode(repo string, n int, state string) string {
	return fmt.Sprintf(`{"number":%d,"state":%q,"repository":{"nameWithOwner":%q}}`, n, state, repo)
}

func (p *pagedFeatureGH) route(args []string) (string, error) {
	p.calls = append(p.calls, append([]string(nil), args...))
	if len(args) >= 2 && args[0] == "api" && args[1] == "graphql" {
		joined := strings.Join(args, " ")
		if strings.Contains(joined, "mutation") {
			p.t.Errorf("unexpected GraphQL mutation: %v", args)
		}
		if strings.Contains(joined, "endCursor=next") {
			return `{"data":{"repository":{"issue":{"subIssues":{"pageInfo":{"hasNextPage":false,"endCursor":null},"nodes":[` +
				subIssueNode("other/repo", 5, "CLOSED") + `]}}}}}`, nil
		}
		var nodes []string
		for n := 101; n <= 200; n++ {
			nodes = append(nodes, subIssueNode("o/r", n, "CLOSED"))
		}
		return `{"data":{"repository":{"issue":{"subIssues":{"pageInfo":{"hasNextPage":true,"endCursor":"next"},"nodes":[` +
			strings.Join(nodes, ",") + `]}}}}}`, nil
	}
	if len(args) != 2 || args[0] != "api" {
		p.t.Errorf("unexpected write or command: %v", args)
		return "", errors.New("unexpected command")
	}
	path := args[1]
	switch {
	case path == "repos/o/r/issues/7":
		item := restItem(7, "closed", "openspec/changes/alpha\nopenspec/changes/beta", "type:feature")
		item["state_reason"] = "completed"
		raw, err := json.Marshal(item)
		return string(raw), err
	case strings.HasPrefix(path, "repos/o/r/issues?state=all&sort=created"):
		items := []any{restItem(7, "closed", "", "type:feature")}
		for n := 101; n <= 260; n++ {
			body := ""
			if n > 200 {
				body = "Part of #7"
			}
			items = append(items, restItem(n, "closed", body))
		}
		return p.page(path, items), nil
	case strings.HasPrefix(path, "repos/o/r/milestones?state=open"):
		var items []any
		for n := 1; n <= 120; n++ {
			items = append(items, map[string]any{
				"number": n, "title": "release/0." + strconv.Itoa(n), "description": nil,
				"state": "open", "open_issues": 0, "closed_issues": 1,
			})
		}
		return p.page(path, items), nil
	case strings.HasPrefix(path, "repos/o/r/issues?state=all&milestone="):
		_, query, _ := strings.Cut(path, "?")
		values, _ := url.ParseQuery(query)
		item := restItem(1000, "closed", "openspec/changes/beta")
		item["milestone"] = map[string]any{"title": "release/0." + values.Get("milestone")}
		return p.page(path, []any{item}), nil
	}
	p.t.Errorf("unexpected path %s", path)
	return "", errors.New("unexpected path")
}

func TestResolveFeatureArchiveFollowsPagesWithoutWrites(t *testing.T) {
	gh := &pagedFeatureGH{t: t}
	client := github.NewClient(func(_ context.Context, args ...string) (string, error) { return gh.route(args) })
	resolver := NewFeatureArchiveResolver(FeatureArchiveOptions{Client: client, Owner: "o", Repo: "r", Logger: discardLogger()})
	resolver.ops.refreshMain = func(context.Context) (string, error) { return "abc123", nil }
	resolver.ops.changeExists = func(_ context.Context, _, name string) (bool, error) { return name != "gamma", nil }

	got, err := resolver.Resolve(context.Background(), 7)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Children) != 161 || got.Children[0] != "#101" || got.Children[159] != "#260" || got.Children[160] != "other/repo#5" {
		t.Fatalf("children = %d, first %q, last %q", len(got.Children), got.Children[0], got.Children[len(got.Children)-1])
	}
	if !reflect.DeepEqual(got.Changes, []string{"alpha", "beta"}) {
		t.Fatalf("changes = %v", got.Changes)
	}
	milestoneReads := 0
	for _, call := range gh.calls {
		if len(call) == 2 && strings.Contains(call[1], "milestone=") {
			milestoneReads++
		}
	}
	if milestoneReads != 120 {
		t.Fatalf("milestone item reads = %d, want 120", milestoneReads)
	}

	short := &pagedFeatureGH{t: t}
	client = github.NewClient(func(_ context.Context, args ...string) (string, error) {
		out, err := short.route(args)
		if len(args) == 2 && strings.Contains(args[1], "milestone=") {
			return "[]", nil
		}
		return out, err
	})
	resolver = NewFeatureArchiveResolver(FeatureArchiveOptions{Client: client, Owner: "o", Repo: "r", Logger: discardLogger()})
	resolver.ops.refreshMain = func(context.Context) (string, error) { return "abc123", nil }
	resolver.ops.changeExists = func(context.Context, string, string) (bool, error) { return true, nil }
	if _, err := resolver.Resolve(context.Background(), 7); !errors.Is(err, ErrFeatureEvidence) || !errors.Is(err, github.ErrIncomplete) {
		t.Fatalf("short milestone listing err = %v", err)
	}
}
