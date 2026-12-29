package release

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"dumb-factory/internal/github"
)

var (
	archiveHead = strings.Repeat("a", 40)
	otherHead   = strings.Repeat("b", 40)
)

type fakeFeatureArchiveGitHub struct {
	access    github.FeatureArchiveAccess
	accessErr error
	prs       []github.FeatureArchivePR
	prsErr    error
	head      string
	calls     []string
}

func newFakeFeatureArchiveGitHub(visibility string) *fakeFeatureArchiveGitHub {
	return &fakeFeatureArchiveGitHub{access: github.FeatureArchiveAccess{Repository: "o/r", Visibility: visibility, Viewer: "maintainer", Permission: "WRITE"}}
}

func (g *fakeFeatureArchiveGitHub) authority(f *fakeFeatureEvidence, records *FeatureArchiveRecords) *FeatureArchiveAuthority {
	return &FeatureArchiveAuthority{
		resolver: f.resolver(),
		records:  records,
		ops: featureArchiveAuthorityOps{
			access: func(context.Context) (github.FeatureArchiveAccess, error) {
				g.calls = append(g.calls, "access")
				return g.access, g.accessErr
			},
			pullRequests: func(_ context.Context, feature int) ([]github.FeatureArchivePR, error) {
				g.calls = append(g.calls, "prs #"+strconv.Itoa(feature))
				return g.prs, g.prsErr
			},
			branchHead: func(_ context.Context, branch string) (string, error) {
				g.calls = append(g.calls, "branch "+branch)
				return g.head, nil
			},
		},
	}
}

func archivePR(number int, state, head string) github.FeatureArchivePR {
	return github.FeatureArchivePR{
		URL:     "https://github.com/o/r/pull/" + strconv.Itoa(number),
		Number:  number,
		Branch:  "spec/archive-feature-7",
		HeadSHA: head,
		State:   state,
	}
}

func resolvedRequest(t *testing.T) FeatureArchiveRequest {
	t.Helper()
	request, err := newFeatureEvidence().resolve(t)
	if err != nil {
		t.Fatal(err)
	}
	return request
}

func recordFor(request FeatureArchiveRequest, head string) *FeatureArchiveRecord {
	return &FeatureArchiveRecord{
		Version:      featureArchiveRecordVersion,
		Repository:   request.Repository,
		Feature:      request.Feature.Number,
		Fingerprint:  request.Fingerprint(),
		Branch:       "spec/archive-feature-7",
		ExpectedHead: head,
		SourceCommit: request.MainCommit,
		Changes:      sortedCopy(request.Changes),
	}
}

func TestFeatureArchiveFingerprintExcludesMainRevision(t *testing.T) {
	request := resolvedRequest(t)
	moved := request
	moved.MainCommit = "def456"
	if request.Fingerprint() != moved.Fingerprint() {
		t.Fatal("main movement changed the fingerprint")
	}
	upper := request
	upper.Repository = "O/R"
	if request.Fingerprint() != upper.Fingerprint() {
		t.Fatal("repository case changed the fingerprint")
	}
	if !strings.HasPrefix(request.Fingerprint(), "sha256:") || len(request.Fingerprint()) != len("sha256:")+64 {
		t.Fatalf("fingerprint = %q", request.Fingerprint())
	}
	for name, mutate := range map[string]func(*FeatureArchiveRequest){
		"title":      func(r *FeatureArchiveRequest) { r.Feature.Title = "Renamed" },
		"body":       func(r *FeatureArchiveRequest) { r.Feature.Body += "\nmore" },
		"type":       func(r *FeatureArchiveRequest) { r.Feature.Labels = nil },
		"reason":     func(r *FeatureArchiveRequest) { r.Feature.StateReason = "not_planned" },
		"milestone":  func(r *FeatureArchiveRequest) { r.Feature.Milestone = &github.Milestone{Title: "release/1"} },
		"children":   func(r *FeatureArchiveRequest) { r.Children = append(r.Children, "#13") },
		"referenced": func(r *FeatureArchiveRequest) { r.Referenced = append(r.Referenced, "gamma") },
		"changes":    func(r *FeatureArchiveRequest) { r.Changes = r.Changes[:1] },
		"repository": func(r *FeatureArchiveRequest) { r.Repository = "o/s" },
	} {
		changed := request
		changed.Feature.Labels = append([]github.Label{}, request.Feature.Labels...)
		changed.Children = append([]string{}, request.Children...)
		changed.Referenced = append([]string{}, request.Referenced...)
		changed.Changes = append([]string{}, request.Changes...)
		mutate(&changed)
		if changed.Fingerprint() == request.Fingerprint() {
			t.Errorf("%s change kept the fingerprint", name)
		}
	}
}

func TestFeatureArchiveRequiresExplicitNamesInPublicAndInternalRepos(t *testing.T) {
	for _, tc := range []struct {
		visibility string
		names      []string
		allow      bool
	}{
		{"PUBLIC", nil, false},
		{"PUBLIC", []string{"alpha", "beta"}, true},
		{"PUBLIC", []string{" beta", "alpha", "beta"}, true},
		{"PUBLIC", []string{"alpha"}, false},
		{"PUBLIC", []string{"alpha", "beta", "gamma"}, false},
		{"PUBLIC", []string{"Alpha", "beta"}, false},
		{"PUBLIC", []string{"alpha", "beta", ""}, false},
		{"INTERNAL", nil, false},
		{"INTERNAL", []string{"alpha", "beta"}, true},
		{"PRIVATE", nil, true},
		{"PRIVATE", []string{"alpha", "beta"}, true},
		{"PRIVATE", []string{"alpha"}, false},
	} {
		t.Run(tc.visibility+"/"+strings.Join(tc.names, ","), func(t *testing.T) {
			f := newFeatureEvidence()
			gh := newFakeFeatureArchiveGitHub(tc.visibility)
			plan, err := gh.authority(f, NewFeatureArchiveRecords(t.TempDir())).Prepare(context.Background(), 7, tc.names)
			if plan.Decision.Kind != FeatureArchiveLaunch {
				t.Fatalf("decision = %+v", plan.Decision)
			}
			if !tc.allow {
				if !errors.Is(err, ErrFeatureArchiveChanges) || plan.Grant != nil {
					t.Fatalf("grant = %+v, err = %v", plan.Grant, err)
				}
				if !strings.Contains(err.Error(), "alpha, beta") {
					t.Fatalf("error does not report resolved names: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			g := plan.Grant
			if g == nil || g.Feature != 7 || g.Branch != "spec/archive-feature-7" || g.Repository != "o/r" || g.Viewer != "maintainer" ||
				!reflect.DeepEqual(g.Changes, []string{"alpha", "beta"}) || g.SourceCommit != "abc123" || g.Fingerprint != plan.Request.Fingerprint() {
				t.Fatalf("grant = %+v", g)
			}
		})
	}
}

func TestFeatureArchiveGrantMatchesUnsortedResolvedChanges(t *testing.T) {
	request := resolvedRequest(t)
	request.Changes = []string{"beta", "alpha"}
	access := newFakeFeatureArchiveGitHub("PUBLIC").access
	grant, err := issueFeatureArchiveGrant(access, request, FeatureArchiveDecision{Kind: FeatureArchiveLaunch}, []string{"alpha", "beta"})
	if err != nil || !reflect.DeepEqual(grant.Changes, []string{"alpha", "beta"}) || !grant.ExplicitChanges {
		t.Fatalf("grant = %+v, err = %v", grant, err)
	}
	_, err = issueFeatureArchiveGrant(access, request, FeatureArchiveDecision{Kind: FeatureArchiveLaunch}, nil)
	if !errors.Is(err, ErrFeatureArchiveChanges) || !strings.HasSuffix(err.Error(), ": alpha, beta") {
		t.Fatalf("missing names: %v", err)
	}
}

func TestFeatureArchiveRefusesUnverifiedAuthorityBeforeReadingEvidence(t *testing.T) {
	for name, accessErr := range map[string]error{
		"read only": github.ErrFeatureArchiveAuthority,
		"lookup":    errors.New("graphql visibility: boom"),
	} {
		t.Run(name, func(t *testing.T) {
			f := newFeatureEvidence()
			gh := newFakeFeatureArchiveGitHub("PRIVATE")
			gh.accessErr = accessErr
			_, err := gh.authority(f, NewFeatureArchiveRecords(t.TempDir())).Prepare(context.Background(), 7, nil)
			if !errors.Is(err, github.ErrFeatureArchiveAuthority) {
				t.Fatalf("err = %v", err)
			}
			if len(f.calls) != 0 || !reflect.DeepEqual(gh.calls, []string{"access"}) {
				t.Fatalf("evidence calls = %q, GitHub calls = %q", f.calls, gh.calls)
			}
		})
	}
}

func preparedGrant(t *testing.T, f *fakeFeatureEvidence, gh *fakeFeatureArchiveGitHub, records *FeatureArchiveRecords) (*FeatureArchiveAuthority, FeatureArchiveGrant) {
	t.Helper()
	authority := gh.authority(f, records)
	plan, err := authority.Prepare(context.Background(), 7, []string{"alpha", "beta"})
	if err != nil || plan.Grant == nil {
		t.Fatalf("plan = %+v, err = %v", plan, err)
	}
	return authority, *plan.Grant
}

func TestFeatureArchiveRecheckRefusesRevokedAuthority(t *testing.T) {
	for name, revoke := range map[string]func(*fakeFeatureArchiveGitHub){
		"permission removed": func(g *fakeFeatureArchiveGitHub) { g.accessErr = github.ErrFeatureArchiveAuthority },
		"other viewer":       func(g *fakeFeatureArchiveGitHub) { g.access.Viewer = "someone" },
		"other repository":   func(g *fakeFeatureArchiveGitHub) { g.access.Repository = "o/s" },
	} {
		t.Run(name, func(t *testing.T) {
			f, gh := newFeatureEvidence(), newFakeFeatureArchiveGitHub("PUBLIC")
			authority, grant := preparedGrant(t, f, gh, NewFeatureArchiveRecords(t.TempDir()))
			if err := authority.Recheck(context.Background(), grant, RoleFeatureArchive); err != nil {
				t.Fatalf("fresh recheck: %v", err)
			}
			revoke(gh)
			if err := authority.Recheck(context.Background(), grant, RoleFeatureArchive); !errors.Is(err, github.ErrFeatureArchiveAuthority) {
				t.Fatalf("err = %v", err)
			}
		})
	}
}

func TestFeatureArchiveRecheckRequiresNamesAfterVisibilityChange(t *testing.T) {
	for _, visibility := range []string{"PUBLIC", "INTERNAL"} {
		t.Run(visibility, func(t *testing.T) {
			f, gh := newFeatureEvidence(), newFakeFeatureArchiveGitHub("PRIVATE")
			authority := gh.authority(f, NewFeatureArchiveRecords(t.TempDir()))
			implicit, err := authority.Prepare(context.Background(), 7, nil)
			if err != nil || implicit.Grant == nil || implicit.Grant.ExplicitChanges {
				t.Fatalf("implicit plan = %+v, err = %v", implicit, err)
			}
			explicit, err := authority.Prepare(context.Background(), 7, []string{"beta", "alpha"})
			if err != nil || explicit.Grant == nil || !explicit.Grant.ExplicitChanges {
				t.Fatalf("explicit plan = %+v, err = %v", explicit, err)
			}
			if err := authority.Recheck(context.Background(), *implicit.Grant, RoleFeatureArchive); err != nil {
				t.Fatalf("private recheck: %v", err)
			}
			gh.access.Visibility = visibility
			if err := authority.Recheck(context.Background(), *implicit.Grant, RoleFeatureArchive); !errors.Is(err, ErrFeatureArchiveChanges) {
				t.Fatalf("implicit grant after visibility change: %v", err)
			}
			if err := authority.Recheck(context.Background(), *explicit.Grant, RoleFeatureArchive); err != nil {
				t.Fatalf("explicit grant after visibility change: %v", err)
			}
		})
	}
}

func TestFeatureArchiveGrantRefusesOtherRoles(t *testing.T) {
	f, gh := newFeatureEvidence(), newFakeFeatureArchiveGitHub("PUBLIC")
	authority, grant := preparedGrant(t, f, gh, NewFeatureArchiveRecords(t.TempDir()))
	calls := len(gh.calls) + len(f.calls)
	for _, role := range []AgentRole{RoleReview, RoleImplementation, RoleConflictRepair, ""} {
		if err := authority.Recheck(context.Background(), grant, role); !errors.Is(err, ErrFeatureArchiveRole) {
			t.Errorf("role %q: err = %v", role, err)
		}
	}
	if len(gh.calls)+len(f.calls) != calls {
		t.Fatalf("refused roles read GitHub: %q %q", gh.calls, f.calls)
	}
	if err := authority.Recheck(context.Background(), FeatureArchiveGrant{Feature: 7, Fingerprint: grant.Fingerprint}, RoleFeatureArchive); !errors.Is(err, ErrFeatureArchiveNoGrant) {
		t.Fatalf("forged grant: %v", err)
	}
}

func TestFeatureArchiveRecheckRefusesChangedFeature(t *testing.T) {
	for name, mutate := range map[string]func(*fakeFeatureEvidence, *fakeFeatureArchiveGitHub){
		"body edited": func(f *fakeFeatureEvidence, _ *fakeFeatureArchiveGitHub) {
			f.feature.Body += " Also openspec/changes/alpha."
		},
		"title edited": func(f *fakeFeatureEvidence, _ *fakeFeatureArchiveGitHub) { f.feature.Title = "Renamed" },
		"change gone":  func(f *fakeFeatureEvidence, _ *fakeFeatureArchiveGitHub) { f.existing["beta"] = false },
		"PR opened": func(_ *fakeFeatureEvidence, g *fakeFeatureArchiveGitHub) {
			g.prs = []github.FeatureArchivePR{archivePR(20, github.PRStateOpen, archiveHead)}
		},
		"branch pushed": func(_ *fakeFeatureEvidence, g *fakeFeatureArchiveGitHub) { g.head = otherHead },
	} {
		t.Run(name, func(t *testing.T) {
			f, gh := newFeatureEvidence(), newFakeFeatureArchiveGitHub("PUBLIC")
			authority, grant := preparedGrant(t, f, gh, NewFeatureArchiveRecords(t.TempDir()))
			mutate(f, gh)
			if err := authority.Recheck(context.Background(), grant, RoleFeatureArchive); !errors.Is(err, ErrFeatureRequestChanged) {
				t.Fatalf("err = %v", err)
			}
		})
	}
}

func TestFeatureArchiveMainMovementKeepsGrantAndPinnedSource(t *testing.T) {
	f, gh := newFeatureEvidence(), newFakeFeatureArchiveGitHub("PUBLIC")
	authority, grant := preparedGrant(t, f, gh, NewFeatureArchiveRecords(t.TempDir()))
	f.main = "def456"
	if err := authority.Recheck(context.Background(), grant, RoleFeatureArchive); err != nil {
		t.Fatal(err)
	}
	record, err := authority.RecordIntent(grant, strings.ToUpper(archiveHead))
	if err != nil {
		t.Fatal(err)
	}
	if record.SourceCommit != "abc123" || record.ExpectedHead != archiveHead {
		t.Fatalf("record = %+v", record)
	}

	gh.prs = []github.FeatureArchivePR{archivePR(20, github.PRStateOpen, archiveHead)}
	f.main = "fed789"
	plan, err := authority.Prepare(context.Background(), 7, nil)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Decision.Kind != FeatureArchiveReuse || plan.Request.MainCommit != "fed789" {
		t.Fatalf("plan = %+v", plan)
	}
}

func TestFeatureArchiveReuseAndNoWorkDoNotAuthorizeLaunch(t *testing.T) {
	records := NewFeatureArchiveRecords(t.TempDir())
	f, gh := newFeatureEvidence(), newFakeFeatureArchiveGitHub("PUBLIC")
	authority, grant := preparedGrant(t, f, gh, records)
	if _, err := authority.RecordIntent(grant, archiveHead); err != nil {
		t.Fatal(err)
	}
	gh.prs = []github.FeatureArchivePR{archivePR(20, github.PRStateOpen, archiveHead)}
	gh.head = archiveHead

	reuse, err := authority.Prepare(context.Background(), 7, nil)
	if err != nil || reuse.Decision.Kind != FeatureArchiveReuse || reuse.Decision.PRURL != "https://github.com/o/r/pull/20" || reuse.Grant != nil {
		t.Fatalf("reuse plan = %+v, err = %v", reuse, err)
	}
	if err := authority.Recheck(context.Background(), grant, RoleFeatureArchive); !errors.Is(err, ErrFeatureRequestChanged) {
		t.Fatalf("old grant after reuse: %v", err)
	}

	f.existing = map[string]bool{}
	gh.prs = []github.FeatureArchivePR{archivePR(20, github.PRStateMerged, archiveHead)}
	noWork, err := authority.Prepare(context.Background(), 7, nil)
	if err != nil || noWork.Decision.Kind != FeatureArchiveNoWork || noWork.Decision.PRURL == "" || noWork.Grant != nil {
		t.Fatalf("no-work plan = %+v, err = %v", noWork, err)
	}

	for _, kind := range []FeatureArchiveDecisionKind{FeatureArchiveReuse, FeatureArchiveNoWork, FeatureArchiveHandoff} {
		_, err := issueFeatureArchiveGrant(gh.access, reuse.Request, FeatureArchiveDecision{Kind: kind}, []string{"alpha", "beta"})
		if !errors.Is(err, ErrFeatureArchiveNoGrant) {
			t.Errorf("%s: err = %v", kind, err)
		}
	}
}

func TestFeatureArchiveRestartAfterAmbiguousPublication(t *testing.T) {
	dir := t.TempDir()
	f, gh := newFeatureEvidence(), newFakeFeatureArchiveGitHub("PUBLIC")
	authority, grant := preparedGrant(t, f, gh, NewFeatureArchiveRecords(dir))
	record, err := authority.RecordIntent(grant, archiveHead)
	if err != nil {
		t.Fatal(err)
	}

	restarted := gh.authority(f, NewFeatureArchiveRecords(dir))
	plan, err := restarted.Prepare(context.Background(), 7, []string{"alpha", "beta"})
	if err != nil || plan.Decision.Kind != FeatureArchiveLaunch || plan.Grant == nil {
		t.Fatalf("intent without push: plan = %+v, err = %v", plan, err)
	}

	gh.head = archiveHead
	plan, err = restarted.Prepare(context.Background(), 7, []string{"alpha", "beta"})
	if err != nil || plan.Decision.Kind != FeatureArchivePublish || plan.Grant == nil {
		t.Fatalf("pushed without PR: plan = %+v, err = %v", plan, err)
	}
	if err := restarted.Recheck(context.Background(), *plan.Grant, RoleFeatureArchive); err != nil {
		t.Fatalf("publication recheck: %v", err)
	}
	if _, err := restarted.Prepare(context.Background(), 7, nil); !errors.Is(err, ErrFeatureArchiveChanges) {
		t.Fatalf("publication without names: %v", err)
	}

	pr := archivePR(21, github.PRStateOpen, archiveHead)
	gh.prs = []github.FeatureArchivePR{pr}
	plan, err = restarted.Prepare(context.Background(), 7, nil)
	if err != nil || plan.Decision.Kind != FeatureArchiveReuse || plan.Decision.PRURL != pr.URL || plan.Grant != nil {
		t.Fatalf("created without readback: plan = %+v, err = %v", plan, err)
	}

	published, err := restarted.RecordPublished(record, pr)
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := NewFeatureArchiveRecords(dir).Load(7)
	if err != nil || loaded == nil || !reflect.DeepEqual(*loaded, published) || loaded.PRURL != pr.URL || loaded.PRNumber != 21 {
		t.Fatalf("loaded = %+v, err = %v", loaded, err)
	}

	gh.head = otherHead
	gh.prs = nil
	plan, err = restarted.Prepare(context.Background(), 7, []string{"alpha", "beta"})
	if err != nil || plan.Decision.Kind != FeatureArchiveHandoff || plan.Grant != nil {
		t.Fatalf("foreign push: plan = %+v, err = %v", plan, err)
	}
}

func TestDecideFeatureArchive(t *testing.T) {
	request := resolvedRequest(t)
	changed := request
	changed.Feature.Body += " edited"
	archived := request
	archived.Changes, archived.Absent = nil, []string{"alpha", "beta"}
	partly := request
	partly.Changes, partly.Absent = []string{"beta"}, []string{"alpha"}
	extended := request
	extended.Changes, extended.Absent = []string{"gamma"}, []string{"alpha", "beta"}
	moved := request
	moved.MainCommit = "def456"
	record := recordFor(request, archiveHead)
	numbered := recordFor(request, archiveHead)
	numbered.PRURL, numbered.PRNumber = "https://github.com/o/r/pull/19", 19
	published := recordFor(request, archiveHead)
	published.PRURL, published.PRNumber = "https://github.com/o/r/pull/18", 18
	foreign := recordFor(request, archiveHead)
	foreign.Repository = "o/s"
	open := archivePR(20, github.PRStateOpen, archiveHead)
	moving := archivePR(20, github.PRStateOpen, otherHead)
	closed := archivePR(18, github.PRStateClosed, archiveHead)
	merged := archivePR(18, github.PRStateMerged, archiveHead)
	stray := archivePR(22, github.PRStateOpen, archiveHead)
	stray.Branch = "spec/archive-feature-70"

	for _, tc := range []struct {
		name    string
		request FeatureArchiveRequest
		record  *FeatureArchiveRecord
		prs     []github.FeatureArchivePR
		head    string
		kind    FeatureArchiveDecisionKind
		url     string
	}{
		{"fresh", request, nil, nil, "", FeatureArchiveLaunch, ""},
		{"stale intent", request, record, nil, "", FeatureArchiveLaunch, ""},
		{"verified open", request, record, []github.FeatureArchivePR{open}, archiveHead, FeatureArchiveReuse, open.URL},
		{"verified open after main moved", moved, record, []github.FeatureArchivePR{open}, archiveHead, FeatureArchiveReuse, open.URL},
		{"absent record", request, nil, []github.FeatureArchivePR{open}, archiveHead, FeatureArchiveHandoff, open.URL},
		{"changed feature", changed, record, []github.FeatureArchivePR{open}, archiveHead, FeatureArchiveHandoff, open.URL},
		{"changed head", request, record, []github.FeatureArchivePR{moving}, otherHead, FeatureArchiveHandoff, moving.URL},
		{"branch moved past open PR", request, record, []github.FeatureArchivePR{open}, otherHead, FeatureArchiveHandoff, open.URL},
		{"other recorded PR", request, numbered, []github.FeatureArchivePR{open}, archiveHead, FeatureArchiveHandoff, open.URL},
		{"several open", request, record, []github.FeatureArchivePR{open, archivePR(21, github.PRStateOpen, archiveHead)}, "", FeatureArchiveHandoff, open.URL},
		{"foreign branch", request, record, []github.FeatureArchivePR{stray}, "", FeatureArchiveHandoff, stray.URL},
		{"foreign record", request, foreign, nil, "", FeatureArchiveHandoff, ""},
		{"closed unmerged", request, record, []github.FeatureArchivePR{closed}, "", FeatureArchiveHandoff, closed.URL},
		{"closed unmerged without work", archived, nil, []github.FeatureArchivePR{closed}, "", FeatureArchiveHandoff, closed.URL},
		{"closed then reopened as new", request, record, []github.FeatureArchivePR{closed, open}, archiveHead, FeatureArchiveReuse, open.URL},
		{"verified merge", archived, record, []github.FeatureArchivePR{merged}, "", FeatureArchiveNoWork, merged.URL},
		{"verified merge of recorded PR", archived, published, []github.FeatureArchivePR{merged}, "", FeatureArchiveNoWork, merged.URL},
		{"merge of other recorded PR", archived, numbered, []github.FeatureArchivePR{merged}, "", FeatureArchiveHandoff, merged.URL},
		{"merge left changes", partly, record, []github.FeatureArchivePR{merged}, "", FeatureArchiveHandoff, merged.URL},
		{"merge then new active change", extended, record, []github.FeatureArchivePR{merged}, "", FeatureArchiveHandoff, merged.URL},
		{"unrecorded merge without work", archived, nil, []github.FeatureArchivePR{merged}, "", FeatureArchiveHandoff, merged.URL},
		{"unrecorded merge with work", request, nil, []github.FeatureArchivePR{merged}, "", FeatureArchiveHandoff, merged.URL},
		{"merge with other head", request, recordFor(request, otherHead), []github.FeatureArchivePR{merged}, "", FeatureArchiveHandoff, merged.URL},
		{"merge with other head without work", archived, recordFor(request, otherHead), []github.FeatureArchivePR{merged}, "", FeatureArchiveHandoff, merged.URL},
		{"merge of other recorded PR with work", request, numbered, []github.FeatureArchivePR{merged}, "", FeatureArchiveHandoff, merged.URL},
		{"recorded PR missing", request, published, nil, "", FeatureArchiveHandoff, published.PRURL},
		{"recorded PR missing with pushed head", request, published, nil, archiveHead, FeatureArchiveHandoff, published.PRURL},
		{"recorded PR missing without work", archived, published, nil, "", FeatureArchiveHandoff, published.PRURL},
		{"absent changes", archived, nil, nil, "", FeatureArchiveNoWork, ""},
		{"pushed intent", request, record, nil, archiveHead, FeatureArchivePublish, ""},
		{"pushed intent after main moved", moved, record, nil, archiveHead, FeatureArchivePublish, ""},
		{"pushed for changed feature", changed, record, nil, archiveHead, FeatureArchiveHandoff, ""},
		{"occupied branch", request, nil, nil, otherHead, FeatureArchiveHandoff, ""},
		{"occupied by other head", request, record, nil, otherHead, FeatureArchiveHandoff, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := DecideFeatureArchive(FeatureArchiveEvidence{Request: tc.request, Record: tc.record, PullRequests: tc.prs, BranchHead: tc.head})
			if got.Kind != tc.kind || got.PRURL != tc.url {
				t.Fatalf("decision = %+v, want %s %q", got, tc.kind, tc.url)
			}
			if got.Kind == FeatureArchiveHandoff && got.Reason == "" {
				t.Fatal("handoff without a reason")
			}
		})
	}
}

func TestFeatureArchiveRecords(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "records")
	records := NewFeatureArchiveRecords(dir)
	if got, err := records.Load(7); err != nil || got != nil {
		t.Fatalf("absent record = %+v, %v", got, err)
	}
	record := *recordFor(resolvedRequest(t), archiveHead)
	if err := records.Save(record); err != nil {
		t.Fatal(err)
	}
	got, err := records.Load(7)
	if err != nil || got == nil || !reflect.DeepEqual(*got, record) {
		t.Fatalf("loaded = %+v, %v", got, err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 || entries[0].Name() != "feature-archive-7.json" {
		t.Fatalf("entries = %v, %v", entries, err)
	}

	for name, mutate := range map[string]func(*FeatureArchiveRecord){
		"version":     func(r *FeatureArchiveRecord) { r.Version = 2 },
		"repository":  func(r *FeatureArchiveRecord) { r.Repository = "nope" },
		"branch":      func(r *FeatureArchiveRecord) { r.Branch = "spec/archive-milestone-7" },
		"fingerprint": func(r *FeatureArchiveRecord) { r.Fingerprint = "abc" },
		"head":        func(r *FeatureArchiveRecord) { r.ExpectedHead = "abc" },
		"source":      func(r *FeatureArchiveRecord) { r.SourceCommit = " " },
		"no changes":  func(r *FeatureArchiveRecord) { r.Changes = nil },
		"unsorted":    func(r *FeatureArchiveRecord) { r.Changes = []string{"beta", "alpha"} },
		"duplicate":   func(r *FeatureArchiveRecord) { r.Changes = []string{"alpha", "alpha"} },
		"empty name":  func(r *FeatureArchiveRecord) { r.Changes = []string{""} },
		"blank name":  func(r *FeatureArchiveRecord) { r.Changes = []string{" ", "alpha"} },
		"half PR":     func(r *FeatureArchiveRecord) { r.PRURL = "https://github.com/o/r/pull/3" },
	} {
		invalid := record
		invalid.Changes = append([]string{}, record.Changes...)
		mutate(&invalid)
		if err := records.Save(invalid); !errors.Is(err, ErrFeatureArchiveRecord) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	if got, err := records.Load(7); err != nil || !reflect.DeepEqual(*got, record) {
		t.Fatalf("invalid saves changed the record: %+v, %v", got, err)
	}

	path := filepath.Join(dir, "feature-archive-7.json")
	for name, content := range map[string]string{
		"corrupt":       "{",
		"trailing data": mustRead(t, path) + "{}\n",
		"unknown field": strings.Replace(mustRead(t, path), `"version": 1,`, `"version": 1, "extra": true,`, 1),
		"other feature": strings.Replace(strings.Replace(mustRead(t, path), `"feature": 7`, `"feature": 8`, 1), "feature-7", "feature-8", 1),
	} {
		t.Run(name, func(t *testing.T) {
			bad := NewFeatureArchiveRecords(t.TempDir())
			if err := os.WriteFile(bad.path(7), []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			if got, err := bad.Load(7); !errors.Is(err, ErrFeatureArchiveRecord) {
				t.Fatalf("loaded = %+v, err = %v", got, err)
			}
		})
	}
}

func mustRead(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestFeatureArchiveRecordPublishedRequiresMatchingPR(t *testing.T) {
	f, gh := newFeatureEvidence(), newFakeFeatureArchiveGitHub("PRIVATE")
	authority, grant := preparedGrant(t, f, gh, NewFeatureArchiveRecords(t.TempDir()))
	record, err := authority.RecordIntent(grant, archiveHead)
	if err != nil {
		t.Fatal(err)
	}
	for name, pr := range map[string]github.FeatureArchivePR{
		"other head": archivePR(20, github.PRStateOpen, otherHead),
		"closed":     archivePR(20, github.PRStateClosed, archiveHead),
		"no URL":     {Number: 20, Branch: record.Branch, HeadSHA: archiveHead, State: github.PRStateOpen},
	} {
		if _, err := authority.RecordPublished(record, pr); !errors.Is(err, ErrFeatureArchiveRecord) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	if _, err := authority.RecordIntent(grant, "not-a-sha"); !errors.Is(err, ErrFeatureArchiveRecord) {
		t.Fatalf("invalid head: %v", err)
	}
	if _, err := (&FeatureArchiveAuthority{}).RecordIntent(grant, archiveHead); err == nil {
		t.Fatal("recorded without a store")
	}
}
