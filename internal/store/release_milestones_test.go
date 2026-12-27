package store

import (
	"encoding/json"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

func testMilestone(number int, title string, prs []ReleasePullRequest) MilestoneRecord {
	return MilestoneRecord{
		Number: number, Title: title, State: "closed", ClosedIssues: 2, ClosedAt: relTime(9),
		URL: "https://github.com/Example-Org/Widget-App/milestone/" + strconv.Itoa(number), PullRequests: prs,
	}
}

func testPullRequest(number, merged int) ReleasePullRequest {
	return ReleasePullRequest{Number: number, URL: "https://github.com/Example-Org/Widget-App/pull/" + strconv.Itoa(number), MergedAt: *relTime(merged)}
}

func milestoneObservation(at int, milestones ...MilestoneRecord) ReleaseObservation {
	o := completeObservation(at, []ReleaseRecord{testRelease(1, "release/0.0.1", 8)}, nil)
	o.Repository = "example-org/widget-app"
	o.Milestones = milestones
	o.Coverage.Milestones = SourceCoverage{State: CoverageComplete, CheckedAt: relTime(at)}
	o.Coverage.PullRequests = SourceCoverage{State: CoverageComplete, CheckedAt: relTime(at)}
	return o
}

func failedMilestoneListing(at int) ReleaseObservation {
	o := milestoneObservation(at)
	failed := SourceCoverage{State: CoverageUnavailable, Reason: CoverageReasonForbidden, CheckedAt: relTime(at)}
	o.Coverage.Milestones, o.Coverage.PullRequests = failed, failed
	return o
}

func TestReconcileFillsMilestoneAndPullRequests(t *testing.T) {
	merged := mergeReleaseObservation(nil, milestoneObservation(10,
		testMilestone(4, "backlog", nil),
		testMilestone(5, "release/0.0.1 Factory Panel", []ReleasePullRequest{testPullRequest(9, 6), testPullRequest(8, 5), testPullRequest(7, 6)}),
		testMilestone(6, "release/0.0.2", nil),
	))
	got := ReconcileReleases(merged)
	if len(got.Versions) != 1 {
		t.Fatalf("a milestone alone created a version: %+v", got.Versions)
	}
	v := outcomeFor(t, got, "release/0.0.1")
	want := ReleaseMilestone{Number: 5, Title: "release/0.0.1 Factory Panel", URL: "https://github.com/Example-Org/Widget-App/milestone/5"}
	if v.Milestone == nil || *v.Milestone != want {
		t.Errorf("milestone = %+v, want %+v", v.Milestone, want)
	}
	if order := []ReleasePullRequest{testPullRequest(8, 5), testPullRequest(7, 6), testPullRequest(9, 6)}; !reflect.DeepEqual(v.PullRequests, order) {
		t.Errorf("pull requests = %+v, want %+v", v.PullRequests, order)
	}
	if got.Coverage.Milestones.State != CoverageComplete || got.Coverage.PullRequests.State != CoverageComplete {
		t.Errorf("coverage = %+v", got.Coverage)
	}
	v.Milestone.Title, v.PullRequests[0].Number = "changed", 99
	again := outcomeFor(t, ReconcileReleases(merged), "release/0.0.1")
	if *again.Milestone != want || again.PullRequests[0].Number != 8 {
		t.Errorf("outcomes share memory with the observation: %+v", again)
	}
}

func TestReconcileMatchesMilestonesLikeTheReleaseWorkflow(t *testing.T) {
	prs := []ReleasePullRequest{testPullRequest(8, 5)}
	cases := map[string]struct {
		titles []string
		want   int
	}{
		"exact":              {[]string{"release/0.0.1"}, 1},
		"words after tag":    {[]string{"release/0.0.1\tFactory Panel"}, 1},
		"leading whitespace": {[]string{" release/0.0.1"}, 0},
		"other case":         {[]string{"Release/0.0.1"}, 0},
		"invalid version":    {[]string{"release/0.0.1x"}, 0},
		"other version":      {[]string{"release/0.0.10"}, 0},
		"duplicate tag":      {[]string{"release/0.0.1", "release/0.0.1 again"}, 0},
		"three duplicates":   {[]string{"release/0.0.1", "release/0.0.1 b", "release/0.0.1 c"}, 0},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			var milestones []MilestoneRecord
			for i, title := range tc.titles {
				milestones = append(milestones, testMilestone(i+1, title, prs))
			}
			v := outcomeFor(t, ReconcileReleases(mergeReleaseObservation(nil, milestoneObservation(10, milestones...))), "release/0.0.1")
			if (v.Milestone != nil) != (tc.want != 0) || (v.PullRequests != nil) != (tc.want != 0) {
				t.Errorf("version = %+v", v)
			}
		})
	}
}

func TestMergeKeepsPullRequestsOnlyWhileTheMilestoneIsUnchanged(t *testing.T) {
	prs := []ReleasePullRequest{testPullRequest(8, 5)}
	first := mergeReleaseObservation(nil, milestoneObservation(10, testMilestone(5, "release/0.0.1", prs)))
	cases := map[string]struct {
		change func(*MilestoneRecord)
		kept   bool
	}{
		"unchanged":     {func(*MilestoneRecord) {}, true},
		"link only":     {func(m *MilestoneRecord) { m.URL = "" }, true},
		"open count":    {func(m *MilestoneRecord) { m.OpenIssues++ }, false},
		"closed count":  {func(m *MilestoneRecord) { m.ClosedIssues++ }, false},
		"reopened":      {func(m *MilestoneRecord) { m.State, m.ClosedAt = "open", nil }, false},
		"closed again":  {func(m *MilestoneRecord) { m.ClosedAt = relTime(12) }, false},
		"renamed":       {func(m *MilestoneRecord) { m.Title += " Notes" }, true},
		"other number":  {func(m *MilestoneRecord) { m.Number++ }, false},
		"without close": {func(m *MilestoneRecord) { m.ClosedAt = nil }, false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			m := testMilestone(5, "release/0.0.1", nil)
			tc.change(&m)
			next := milestoneObservation(20, m)
			if wanted := first.MilestonesToRead(next); (len(wanted) == 0) != tc.kept {
				t.Errorf("milestones to read = %+v", wanted)
			}
			got := mergeReleaseObservation(&first, next)
			v := outcomeFor(t, ReconcileReleases(got), "release/0.0.1")
			if v.Milestone == nil || (v.PullRequests != nil) != tc.kept {
				t.Errorf("version = %+v", v)
			}
			want := CoverageComplete
			if !tc.kept {
				want = CoveragePartial
			}
			if got.Coverage.PullRequests.State != want {
				t.Errorf("pull request coverage = %+v, want %s", got.Coverage.PullRequests, want)
			}
		})
	}
}

func TestPullRequestCoverageIsNotCompleteWhileMilestonesOrVersionsAreUnknown(t *testing.T) {
	invalid := testMilestone(5, "release/0.0.1", nil)
	invalid.OpenIssues = -1
	many := []MilestoneRecord{testMilestone(1, "release/0.0.1", nil)}
	for i := 2; i <= MaxReleaseMilestones+1; i++ {
		many = append(many, testMilestone(i, "release/1.0."+strconv.Itoa(i), nil))
	}
	unknownVersions := milestoneObservation(10, testMilestone(5, "release/0.0.1", nil))
	unknownVersions.Releases = nil
	unknownVersions.Coverage.Releases = SourceCoverage{State: CoverageUnavailable, Reason: CoverageReasonForbidden, CheckedAt: relTime(10)}
	cases := map[string]struct {
		observation ReleaseObservation
		reason      string
	}{
		"invalid milestone": {milestoneObservation(10, invalid), CoverageReasonIncomplete},
		"too many":          {milestoneObservation(10, many...), CoverageReasonLimit},
		"unknown versions":  {unknownVersions, CoverageReasonIncomplete},
	}
	for name, tc := range cases {
		got := mergeReleaseObservation(nil, tc.observation).Coverage.PullRequests
		if got.State != CoveragePartial || got.Reason != tc.reason || got.CompleteAt != nil {
			t.Errorf("%s: pull request coverage = %+v, want partial %s", name, got, tc.reason)
		}
	}
}

func TestMergeKeepsMilestonesWhileTheListingFails(t *testing.T) {
	first := mergeReleaseObservation(nil, milestoneObservation(10, testMilestone(5, "release/0.0.1", []ReleasePullRequest{})))
	got := mergeReleaseObservation(&first, failedMilestoneListing(20))
	if !reflect.DeepEqual(got.Milestones, first.Milestones) {
		t.Errorf("milestones = %+v, want %+v", got.Milestones, first.Milestones)
	}
	for name, c := range map[string]SourceCoverage{"milestones": got.Coverage.Milestones, "pull requests": got.Coverage.PullRequests} {
		if c.State != CoverageUnavailable || c.Reason != CoverageReasonForbidden || c.CompleteAt == nil || !c.CompleteAt.Equal(*relTime(10)) {
			t.Errorf("%s coverage = %+v", name, c)
		}
	}
	back := mergeReleaseObservation(&got, milestoneObservation(30, testMilestone(5, "release/0.0.1", nil)))
	if v := outcomeFor(t, ReconcileReleases(back), "release/0.0.1"); v.PullRequests == nil {
		t.Error("an unchanged milestone lost its list after a failed listing")
	}
	never := mergeReleaseObservation(nil, failedMilestoneListing(10))
	if v := outcomeFor(t, ReconcileReleases(never), "release/0.0.1"); v.Milestone != nil || v.PullRequests != nil {
		t.Errorf("version without any listing = %+v", v)
	}
}

func TestMergeBoundsAndSanitizesMilestones(t *testing.T) {
	many := make([]ReleasePullRequest, MaxMilestonePullRequests+1)
	for i := range many {
		many[i] = testPullRequest(i+1, i)
	}
	lists := map[string]struct {
		prs    []ReleasePullRequest
		reason string
	}{
		"over limit":       {many, CoverageReasonLimit},
		"no number":        {[]ReleasePullRequest{testPullRequest(8, 5), testPullRequest(0, 5)}, CoverageReasonIncomplete},
		"no merge time":    {[]ReleasePullRequest{testPullRequest(8, 5), {Number: 9}}, CoverageReasonIncomplete},
		"duplicate number": {[]ReleasePullRequest{testPullRequest(8, 5), testPullRequest(8, 6)}, CoverageReasonIncomplete},
	}
	for name, tc := range lists {
		got := mergeReleaseObservation(nil, milestoneObservation(10, testMilestone(5, "release/0.0.1", tc.prs)))
		if len(got.Milestones) != 1 || got.Milestones[0].PullRequests != nil {
			t.Errorf("%s: milestones = %+v, want an unknown list", name, got.Milestones)
		}
		if c := got.Coverage.PullRequests; c.State != CoveragePartial || c.Reason != tc.reason || c.CompleteAt != nil {
			t.Errorf("%s: coverage = %+v", name, c)
		}
	}
	atLimit := mergeReleaseObservation(nil, milestoneObservation(10, testMilestone(5, "release/0.0.1", many[1:])))
	if len(atLimit.Milestones[0].PullRequests) != MaxMilestonePullRequests {
		t.Errorf("list at the limit = %d", len(atLimit.Milestones[0].PullRequests))
	}

	unsafe := testMilestone(5, "release/0.0.1", []ReleasePullRequest{testPullRequest(8, 5)})
	unsafe.URL, unsafe.PullRequests[0].URL = "javascript:alert(1)", "http://example.com/8"
	v := outcomeFor(t, ReconcileReleases(mergeReleaseObservation(nil, milestoneObservation(10, unsafe))), "release/0.0.1")
	if v.Milestone == nil || v.Milestone.URL != "" || len(v.PullRequests) != 1 || v.PullRequests[0].URL != "" {
		t.Errorf("unsafe links = %+v", v)
	}

	invalid := testMilestone(5, "release/0.0.1", nil)
	invalid.State = "gone"
	got := mergeReleaseObservation(nil, milestoneObservation(10, testMilestone(4, "release/0.0.1", nil), invalid))
	if len(got.Milestones) != 0 || got.Coverage.Milestones.State != CoveragePartial || got.Coverage.Milestones.Reason != CoverageReasonIncomplete {
		t.Errorf("invalid milestone = %+v, %+v", got.Milestones, got.Coverage.Milestones)
	}

	crowd := []MilestoneRecord{testMilestone(1, "release/9.0.5", nil)}
	for i := 2; i <= MaxReleaseMilestones+1; i++ {
		crowd = append(crowd, testMilestone(i, "release/9.0."+strconv.Itoa(i), nil))
	}
	got = mergeReleaseObservation(nil, milestoneObservation(10, crowd...))
	if got.Coverage.Milestones.State != CoveragePartial || got.Coverage.Milestones.Reason != CoverageReasonLimit || len(got.Milestones) != MaxReleaseMilestones-1 {
		t.Errorf("bounded milestones = %d, %+v", len(got.Milestones), got.Coverage.Milestones)
	}
	if _, ok := milestonesByTag(got.Milestones)["release/9.0.5"]; ok {
		t.Error("a cut duplicate made the remaining milestone look unique")
	}
}

func TestReadReleasesWithoutMilestoneFields(t *testing.T) {
	s, _ := openTest(t)
	old := `{"schema_version":1,"repository":"example-org/widget-app","observed_at":"2026-12-18T02:20:00Z",
		"releases":[{"id":1,"tag":"release/0.0.1","created_at":"2026-12-18T02:14:00Z","published_at":"2026-12-18T02:15:00Z"}],"attempts":[],
		"coverage":{"releases":{"state":"complete"},"attempts":{"state":"complete"}}}`
	if err := os.WriteFile(s.ReleasesPath(), []byte(old), FilePerm); err != nil {
		t.Fatal(err)
	}
	o, err := s.ReadReleases()
	if err != nil {
		t.Fatal(err)
	}
	if o.Coverage.Milestones != (SourceCoverage{State: CoverageUnknown}) || o.Coverage.PullRequests != (SourceCoverage{State: CoverageUnknown}) {
		t.Errorf("coverage = %+v", o.Coverage)
	}
	if v := outcomeFor(t, ReconcileReleases(*o), "release/0.0.1"); v.Milestone != nil || v.PullRequests != nil || v.State != ReleaseStatePublished {
		t.Errorf("version = %+v", v)
	}
}

func TestWriterKeepsMilestonesOfAnUpperCaseRepository(t *testing.T) {
	s, err := Open(t.TempDir(), "Example-Org", "Widget-App")
	if err != nil {
		t.Fatal(err)
	}
	ws := &warnings{}
	opts := WriterOptions{Repository: "Example-Org/Widget-App", Now: fixedClock(), Warn: ws.add}
	w, err := NewWriter(s, Recovery{}, opts)
	if err != nil {
		t.Fatal(err)
	}
	w.RecordReleases(milestoneObservation(10, testMilestone(5, "release/0.0.1", []ReleasePullRequest{testPullRequest(8, 5)})))
	first := waitFor(t, w, "pull requests", func(s *Snapshot) bool { return s.Releases != nil && s.Releases.Versions[0].PullRequests != nil })

	w.RecordReleases(milestoneObservation(20, testMilestone(5, "release/0.0.1", nil)))
	polled := waitFor(t, w, "second poll", func(s *Snapshot) bool { return s.Releases.ObservedAt.Equal(*relTime(20)) })
	if !polled.UpdatedAt.Equal(first.UpdatedAt) {
		t.Errorf("an unchanged poll moved the last data change from %s to %s", first.UpdatedAt, polled.UpdatedAt)
	}

	changed := testMilestone(5, "release/0.0.1 Notes", []ReleasePullRequest{})
	changed.ClosedIssues++
	w.RecordReleases(milestoneObservation(30, changed))
	last := waitFor(t, w, "changed milestone", func(s *Snapshot) bool { return s.Releases.ObservedAt.Equal(*relTime(30)) })
	if !last.UpdatedAt.After(polled.UpdatedAt) {
		t.Error("a changed list did not move the last data change")
	}
	for name, snap := range map[string]*Snapshot{"first": first, "polled": polled} {
		v := snap.Releases.Versions[0]
		if v.Milestone.Title != "release/0.0.1" || len(v.PullRequests) != 1 || v.PullRequests[0] != testPullRequest(8, 5) {
			t.Errorf("%s snapshot changed later: %+v", name, v)
		}
	}
	closeWriter(t, w)
	if len(ws.list) != 0 {
		t.Errorf("warnings = %v", ws.list)
	}

	raw, err := os.ReadFile(s.ReleasesPath())
	if err != nil || !strings.Contains(string(raw), `"pull_requests": []`) {
		t.Fatalf("stored observation = %s, %v", raw, err)
	}
	restored, err := NewWriter(s, Recovery{}, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer closeWriter(t, restored)
	back := restored.Snapshot().Releases
	if v := back.Versions[0]; v.Milestone == nil || v.Milestone.Number != 5 || v.PullRequests == nil || len(v.PullRequests) != 0 {
		t.Errorf("restored version = %+v", v)
	}
	if data, err := json.Marshal(back.Versions); err != nil || !strings.Contains(string(data), `"pull_requests":[]`) {
		t.Errorf("restored JSON = %s, %v", data, err)
	}
	if back.Coverage.Milestones.State != CoverageComplete || back.Coverage.PullRequests.State != CoverageComplete {
		t.Errorf("restored coverage = %+v", back.Coverage)
	}
}
