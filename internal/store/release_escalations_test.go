package store

import (
	"encoding/json"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

const (
	heldReason    = "automation stopped on the archive pull request"
	stalledReason = "milestone not completed after 5 attempts in a row"
)

func openMilestone(number int, title string) MilestoneRecord {
	m := testMilestone(number, title, nil)
	m.State, m.ClosedAt, m.ClosedIssues = "open", nil, number
	return m
}

func hold(number int, title string, at int) ReleaseEscalation {
	return ReleaseEscalation{MilestoneNumber: number, MilestoneTitle: title, Reason: EscalationArchiveHeld, At: *relTime(at)}
}

func stall(number int, title string, at int) ReleaseEscalation {
	return ReleaseEscalation{MilestoneNumber: number, MilestoneTitle: title, Reason: EscalationMilestoneStalled, At: *relTime(at)}
}

func holdObservation(at int, holds []ReleaseEscalation, milestones ...MilestoneRecord) ReleaseObservation {
	o := milestoneObservation(at, milestones...)
	o.Escalations = holds
	o.Coverage.Escalations = SourceCoverage{State: CoverageComplete, CheckedAt: relTime(at)}
	return o
}

func stalled(t *testing.T, prev *ReleaseObservation, e ReleaseEscalation) ReleaseObservation {
	t.Helper()
	out, changed := applyStallUpdate(prev, stallUpdate{milestone: e.MilestoneNumber, stall: &e})
	if !changed {
		t.Fatalf("stall %+v was ignored", e)
	}
	return out
}

func hasVersion(o ReleaseOutcomes, tag string) bool {
	for _, v := range o.Versions {
		if v.Tag == tag {
			return true
		}
	}
	return false
}

func TestEscalationCreatesAVersionFromTheMilestoneTitle(t *testing.T) {
	const title = "release/0.0.2 Factory Panel"
	first := mergeReleaseObservation(nil, holdObservation(10, nil, openMilestone(5, title)))
	if got := ReconcileReleases(first); hasVersion(got, "release/0.0.2") || got.Counts.Escalated == nil || *got.Counts.Escalated != 0 {
		t.Fatalf("outcomes without escalations = %+v", got)
	}
	held := mergeReleaseObservation(&first, holdObservation(20, []ReleaseEscalation{hold(5, title, 20)}, openMilestone(5, title)))
	cases := map[string]struct {
		observation ReleaseObservation
		reason      string
		latestAt    int
	}{
		"hold":           {held, heldReason, 20},
		"stall":          {stalled(t, &first, stall(5, title, 21)), stalledReason, 21},
		"hold and stall": {stalled(t, &held, stall(5, title, 22)), heldReason, 22},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := ReconcileReleases(tc.observation)
			v := outcomeFor(t, got, "release/0.0.2")
			if v.State != ReleaseStateEscalated || v.EscalationReason != tc.reason || !v.LatestAt.Equal(*relTime(tc.latestAt)) {
				t.Errorf("version = %+v", v)
			}
			if v.Milestone == nil || v.Milestone.Number != 5 || v.Release != nil || len(v.Attempts) != 0 {
				t.Errorf("version = %+v, want only its milestone", v)
			}
			if got.Counts.Versions != 2 || got.Counts.Published != 1 || got.Counts.Unknown != 0 || *got.Counts.Escalated != 1 {
				t.Errorf("counts = %+v", got.Counts)
			}
			if wanted := tc.observation.unreadMilestones(); len(wanted) != 1 || wanted[0].Number != 5 {
				t.Errorf("milestones to read = %+v", wanted)
			}
		})
	}
}

func TestNewHoldAsksForThePullRequestsOfItsMilestone(t *testing.T) {
	milestone := openMilestone(5, "release/0.0.2")
	next := holdObservation(10, []ReleaseEscalation{hold(5, "release/0.0.2", 10)}, milestone, openMilestone(6, "release/0.0.3"))
	if wanted := (ReleaseObservation{}).MilestonesToRead(next); len(wanted) != 1 || wanted[0].Number != 5 {
		t.Fatalf("milestones to read = %+v", wanted)
	}
	unread := mergeReleaseObservation(nil, next)
	if c := unread.Coverage.PullRequests; c.State != CoveragePartial || c.Reason != CoverageReasonIncomplete {
		t.Errorf("coverage without the list = %+v", c)
	}
	next.Milestones[0].PullRequests = []ReleasePullRequest{testPullRequest(8, 5)}
	read := mergeReleaseObservation(nil, next)
	if v := outcomeFor(t, ReconcileReleases(read), "release/0.0.2"); len(v.PullRequests) != 1 || read.Coverage.PullRequests.State != CoverageComplete {
		t.Errorf("version = %+v, coverage %+v", v, read.Coverage.PullRequests)
	}
}

func TestEscalationPrecedence(t *testing.T) {
	const tag = "release/0.0.2"
	running := func(start int) PublicationAttempt {
		a := tagAttempt(1, 1, start, tag, "")
		a.Status = "in_progress"
		return a
	}
	cases := map[string]struct {
		release     *ReleaseRecord
		attempts    []PublicationAttempt
		escalations []ReleaseEscalation
		state       string
		reason      string
		latestAt    int
	}{
		"published wins":                   {release: &ReleaseRecord{ID: 2, Tag: tag, CreatedAt: *relTime(1), PublishedAt: relTime(2)}, escalations: []ReleaseEscalation{hold(5, tag, 10), stall(5, tag, 11)}, state: ReleaseStatePublished, latestAt: 2},
		"draft does not end it":            {release: &ReleaseRecord{ID: 2, Tag: tag, Draft: true, CreatedAt: *relTime(12)}, escalations: []ReleaseEscalation{hold(5, tag, 10)}, state: ReleaseStateEscalated, reason: heldReason, latestAt: 12},
		"later running attempt":            {attempts: []PublicationAttempt{running(12)}, escalations: []ReleaseEscalation{hold(5, tag, 10)}, state: ReleaseStateInProgress, latestAt: 12},
		"earlier running attempt":          {attempts: []PublicationAttempt{running(8)}, escalations: []ReleaseEscalation{hold(5, tag, 10)}, state: ReleaseStateInProgress, latestAt: 8},
		"failed attempt before":            {attempts: []PublicationAttempt{tagAttempt(1, 1, 8, tag, "failure")}, escalations: []ReleaseEscalation{stall(5, tag, 10)}, state: ReleaseStateEscalated, reason: stalledReason, latestAt: 10},
		"failed attempt at the same time":  {attempts: []PublicationAttempt{tagAttempt(1, 1, 10, tag, "failure")}, escalations: []ReleaseEscalation{stall(5, tag, 10)}, state: ReleaseStateEscalated, reason: stalledReason, latestAt: 10},
		"failed attempt after":             {attempts: []PublicationAttempt{tagAttempt(1, 1, 12, tag, "failure")}, escalations: []ReleaseEscalation{hold(5, tag, 10), stall(5, tag, 11)}, state: ReleaseStateFailed, latestAt: 12},
		"successful attempt after":         {attempts: []PublicationAttempt{tagAttempt(1, 1, 12, tag, "success")}, escalations: []ReleaseEscalation{hold(5, tag, 10)}, state: ReleaseStateUnknown, latestAt: 12},
		"cancelled attempt after":          {attempts: []PublicationAttempt{tagAttempt(1, 1, 12, tag, "cancelled")}, escalations: []ReleaseEscalation{hold(5, tag, 10)}, state: ReleaseStateEscalated, reason: heldReason, latestAt: 12},
		"attempt ended only the hold":      {attempts: []PublicationAttempt{tagAttempt(1, 1, 12, tag, "failure")}, escalations: []ReleaseEscalation{hold(5, tag, 10), stall(5, tag, 14)}, state: ReleaseStateEscalated, reason: stalledReason, latestAt: 14},
		"attempt ended only the stall":     {attempts: []PublicationAttempt{tagAttempt(1, 1, 12, tag, "failure")}, escalations: []ReleaseEscalation{hold(5, tag, 14), stall(5, tag, 10)}, state: ReleaseStateEscalated, reason: heldReason, latestAt: 14},
		"failed publication not escalated": {attempts: []PublicationAttempt{tagAttempt(1, 1, 8, tag, "failure")}, state: ReleaseStateFailed, latestAt: 8},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			o := holdObservation(20, tc.escalations, openMilestone(5, tag))
			o.Releases, o.Attempts = nil, tc.attempts
			if tc.release != nil {
				o.Releases = []ReleaseRecord{*tc.release}
			}
			o.Coverage.Escalations.CompleteAt = relTime(20)
			for _, unconfirmed := range []bool{false, true} {
				if unconfirmed {
					o.Coverage.Releases.State = CoverageUnavailable
					if tc.state == ReleaseStateFailed {
						continue
					}
				}
				got := ReconcileReleases(o)
				v := outcomeFor(t, got, tag)
				if v.State != tc.state || v.EscalationReason != tc.reason || !v.LatestAt.Equal(*relTime(tc.latestAt)) {
					t.Errorf("unconfirmed %v: version = %+v, want %s %q at %d", unconfirmed, v, tc.state, tc.reason, tc.latestAt)
				}
				want := 0
				if tc.state == ReleaseStateEscalated {
					want = 1
				}
				if *got.Counts.Escalated != want {
					t.Errorf("escalated = %d, want %d", *got.Counts.Escalated, want)
				}
			}
		})
	}
}

func TestHoldReads(t *testing.T) {
	const title = "release/0.0.2"
	milestone := openMilestone(5, title)
	first := mergeReleaseObservation(nil, holdObservation(10, []ReleaseEscalation{hold(5, title, 10)}, milestone))
	withRead := func(state, reason string, holds ...ReleaseEscalation) ReleaseObservation {
		o := holdObservation(30, holds, milestone)
		o.Coverage.Escalations.State, o.Coverage.Escalations.Reason = state, reason
		return o
	}
	cases := map[string]struct {
		next  ReleaseObservation
		holds []ReleaseEscalation
		state string
	}{
		"same hold keeps its first time": {withRead(CoverageComplete, "", hold(5, title, 30)), []ReleaseEscalation{hold(5, title, 10)}, CoverageComplete},
		"other milestone":                {holdObservation(30, []ReleaseEscalation{hold(6, "release/0.0.3", 30)}, milestone, openMilestone(6, "release/0.0.3")), []ReleaseEscalation{hold(6, "release/0.0.3", 30)}, CoverageComplete},
		"label removed":                  {withRead(CoverageComplete, ""), []ReleaseEscalation{}, CoverageComplete},
		"failed read":                    {withRead(CoverageUnavailable, CoverageReasonForbidden), []ReleaseEscalation{hold(5, title, 10)}, CoverageUnavailable},
		"partial read":                   {withRead(CoveragePartial, CoverageReasonIncomplete, hold(6, "release/0.0.3", 30)), []ReleaseEscalation{hold(5, title, 10)}, CoveragePartial},
		"no read":                        {milestoneObservation(30, milestone), []ReleaseEscalation{hold(5, title, 10)}, CoverageUnknown},
		"stall from the collector":       {withRead(CoverageComplete, "", stall(5, title, 30)), []ReleaseEscalation{}, CoverageComplete},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := mergeReleaseObservation(&first, tc.next)
			if !reflect.DeepEqual(got.Escalations, tc.holds) {
				t.Errorf("escalations = %+v, want %+v", got.Escalations, tc.holds)
			}
			complete := relTime(10)
			if tc.state == CoverageComplete {
				complete = relTime(30)
			}
			if c := got.Coverage.Escalations; c.State != tc.state || c.CompleteAt == nil || !c.CompleteAt.Equal(*complete) {
				t.Errorf("coverage = %+v", c)
			}
			out := ReconcileReleases(got)
			if out.Counts.Escalated == nil || *out.Counts.Escalated != len(tc.holds) {
				t.Errorf("escalated = %v, want %d", out.Counts.Escalated, len(tc.holds))
			}
		})
	}
}

func TestEscalatedCountIsUnknownUntilTheFirstCompleteRead(t *testing.T) {
	failed := holdObservation(10, nil, openMilestone(5, "release/0.0.2"))
	failed.Coverage.Escalations = SourceCoverage{State: CoverageUnavailable, Reason: CoverageReasonForbidden, CheckedAt: relTime(10)}
	first := mergeReleaseObservation(nil, failed)
	first = stalled(t, &first, stall(5, "release/0.0.2", 11))
	got := ReconcileReleases(first)
	if got.Counts.Escalated != nil || got.Counts.Unknown != 0 || got.Counts.Versions != 2 {
		t.Errorf("counts = %+v, want an unknown escalated count", got.Counts)
	}
	if v := outcomeFor(t, got, "release/0.0.2"); v.State != ReleaseStateEscalated {
		t.Errorf("version = %+v", v)
	}
	read := ReconcileReleases(mergeReleaseObservation(&first, holdObservation(20, nil, openMilestone(5, "release/0.0.2"))))
	if read.Counts.Escalated == nil || *read.Counts.Escalated != 1 {
		t.Errorf("escalated after a complete read = %v", read.Counts.Escalated)
	}
}

func TestMilestoneListingEndsEscalations(t *testing.T) {
	const title = "release/0.0.2"
	closed := testMilestone(5, title, nil)
	invalid := openMilestone(7, "release/0.0.7")
	invalid.OpenIssues = -1
	twin := openMilestone(8, title)
	twin.OpenIssues = -1
	untimed := milestoneObservation(30, closed)
	untimed.Coverage.Milestones.CheckedAt = nil
	cases := map[string]struct {
		next ReleaseObservation
		kept bool
	}{
		"still open":               {milestoneObservation(30, openMilestone(5, title)), true},
		"closed":                   {milestoneObservation(30, closed), false},
		"closed at the same time":  {milestoneObservation(20, closed), false},
		"closed in an older list":  {milestoneObservation(19, closed), true},
		"closed in a partial list": {milestoneObservation(30, closed, invalid), false},
		"closed beside a twin":     {milestoneObservation(30, closed, twin), false},
		"closed without a time":    {untimed, true},
		"absent":                   {milestoneObservation(30, openMilestone(6, "release/0.0.3")), false},
		"absent from an old list":  {milestoneObservation(19), true},
		"absent from a partial":    {milestoneObservation(30, invalid), true},
		"no longer a release":      {milestoneObservation(30, openMilestone(5, "backlog")), false},
		"failed listing":           {failedMilestoneListing(30), true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			prev := mergeReleaseObservation(nil, holdObservation(15, []ReleaseEscalation{hold(5, title, 20)}, openMilestone(5, title)))
			prev = stalled(t, &prev, stall(5, title, 20))
			want := []ReleaseEscalation{}
			if tc.kept {
				want = []ReleaseEscalation{hold(5, title, 20), stall(5, title, 20)}
			}
			if got := mergeReleaseObservation(&prev, tc.next).Escalations; !reflect.DeepEqual(got, want) {
				t.Errorf("escalations = %+v, want %+v", got, want)
			}
		})
	}
}

func TestEscalationFollowsARenamedMilestone(t *testing.T) {
	prev := mergeReleaseObservation(nil, holdObservation(10, nil, openMilestone(5, "release/0.0.2")))
	prev = stalled(t, &prev, stall(5, "release/0.0.2", 11))
	got := ReconcileReleases(mergeReleaseObservation(&prev, holdObservation(20, nil, openMilestone(5, "release/0.0.3 Renamed"))))
	if hasVersion(got, "release/0.0.2") || outcomeFor(t, got, "release/0.0.3").State != ReleaseStateEscalated {
		t.Errorf("versions = %+v", got.Versions)
	}
}

func TestStallReportsItsUnreadPullRequests(t *testing.T) {
	const title = "release/0.0.2"
	prev := mergeReleaseObservation(nil, holdObservation(10, nil, openMilestone(5, title)))
	if prev.Coverage.PullRequests.State != CoverageComplete {
		t.Fatalf("coverage before the stall = %+v", prev.Coverage.PullRequests)
	}
	got := stalled(t, &prev, stall(5, title, 11)).Coverage.PullRequests
	want := prev.Coverage.PullRequests
	want.State, want.Reason = CoveragePartial, CoverageReasonIncomplete
	if !reflect.DeepEqual(got, want) {
		t.Errorf("coverage after the stall = %+v, want %+v", got, want)
	}
}

func TestStallOfAnUnlistedMilestoneMakesItsCoveragePartial(t *testing.T) {
	const title = "release/0.0.2"
	prev := mergeReleaseObservation(nil, holdObservation(10, nil, openMilestone(4, "release/0.0.1")))
	complete := prev.Coverage.Milestones
	partial := complete
	partial.State, partial.Reason = CoveragePartial, CoverageReasonIncomplete
	recorded := stalled(t, &prev, stall(5, title, 15))
	st := &Store{dir: t.TempDir()}
	if err := st.WriteReleases(recorded); err != nil {
		t.Fatal(err)
	}
	restored, err := st.ReadReleases()
	if err != nil {
		t.Fatal(err)
	}
	older := mergeReleaseObservation(&recorded, holdObservation(14, nil, openMilestone(4, "release/0.0.1")))
	for stage, o := range map[string]ReleaseObservation{"stall": recorded, "restart": *restored, "older listing": older} {
		if len(o.Escalations) != 1 || o.Coverage.Milestones.State != CoveragePartial ||
			o.Coverage.Milestones.Reason != CoverageReasonIncomplete || o.Coverage.PullRequests.State != CoveragePartial {
			t.Errorf("%s: escalations = %+v, coverage = %+v", stage, o.Escalations, o.Coverage)
		}
	}
	if !reflect.DeepEqual(recorded.Coverage.Milestones, partial) {
		t.Errorf("coverage after the stall = %+v, want %+v", recorded.Coverage.Milestones, partial)
	}
	listed := mergeReleaseObservation(&recorded, holdObservation(20, nil, openMilestone(5, title)))
	if len(listed.Escalations) != 1 || listed.Coverage.Milestones.State != CoverageComplete {
		t.Errorf("after the next listing: escalations = %+v, coverage = %+v", listed.Escalations, listed.Coverage)
	}
}

func TestStallUpdatesChangeOnlyStalls(t *testing.T) {
	const title = "release/0.0.2"
	o := holdObservation(10, []ReleaseEscalation{hold(5, title, 10)}, openMilestone(5, title), openMilestone(6, "release/0.0.3"))
	o.Attempts = []PublicationAttempt{tagAttempt(1, 1, 4, title, "failure")}
	prev := mergeReleaseObservation(nil, o)
	before := cloneReleaseObservation(prev)

	first := stalled(t, &prev, stall(5, title, 11))
	second := stalled(t, &first, stall(6, "release/0.0.3", 12))
	repeated := stalled(t, &second, stall(5, title, 13))
	want := []ReleaseEscalation{hold(5, title, 10), stall(5, title, 13), stall(6, "release/0.0.3", 12)}
	if !reflect.DeepEqual(repeated.Escalations, want) {
		t.Errorf("escalations = %+v, want %+v", repeated.Escalations, want)
	}
	cleared, changed := applyStallUpdate(&repeated, stallUpdate{milestone: 5})
	if !changed || !reflect.DeepEqual(cleared.Escalations, []ReleaseEscalation{want[0], want[2]}) {
		t.Errorf("escalations after closure = %+v, %v", cleared.Escalations, changed)
	}
	if !reflect.DeepEqual(prev, before) || first.Escalations[1] != stall(5, title, 11) {
		t.Error("a stall update changed an earlier observation")
	}
	for _, got := range []ReleaseObservation{repeated, cleared} {
		got.Escalations = before.Escalations
		if !reflect.DeepEqual(got, before) {
			t.Errorf("a stall update changed other data: %+v, want %+v", got, before)
		}
	}
	untagged, badNumber := stall(5, "backlog", 11), stall(0, title, 11)
	for name, u := range map[string]stallUpdate{
		"title without a tag": {milestone: 5, stall: &untagged},
		"invalid number":      {stall: &badNumber},
		"unknown closure":     {milestone: 9},
	} {
		if _, changed := applyStallUpdate(&prev, u); changed {
			t.Errorf("%s changed the observation", name)
		}
	}
}

func TestEscalationsAreBoundedAndCopied(t *testing.T) {
	var holds []ReleaseEscalation
	var milestones []MilestoneRecord
	for i := 1; i <= MaxReleaseEscalations+1; i++ {
		title := "release/1.0." + strconv.Itoa(i)
		holds = append(holds, hold(i, title, 10))
		milestones = append(milestones, openMilestone(i, title))
	}
	holds[5].MilestoneTitle += " " + strings.Repeat("é", MaxMilestoneTitleBytes)
	got := mergeReleaseObservation(nil, holdObservation(10, holds, milestones[1:]...))
	if len(got.Escalations) != MaxReleaseEscalations || got.Escalations[0].MilestoneNumber != 2 {
		t.Errorf("kept %d escalations", len(got.Escalations))
	}
	if c := got.Coverage.Escalations; c.State != CoveragePartial || c.Reason != CoverageReasonLimit || c.CompleteAt != nil {
		t.Errorf("coverage = %+v", c)
	}
	if n := len(got.Escalations[4].MilestoneTitle); n > MaxMilestoneTitleBytes {
		t.Errorf("title of %d bytes", n)
	}
	copied := cloneReleaseObservation(got)
	copied.Escalations[0].MilestoneTitle = "changed"
	*copied.Coverage.Escalations.CheckedAt = time.Time{}
	if got.Escalations[0].MilestoneTitle == "changed" || got.Coverage.Escalations.CheckedAt.IsZero() {
		t.Error("the clone shares memory with the observation")
	}
}

func TestReadReleasesWithoutEscalationFields(t *testing.T) {
	s, _ := openTest(t)
	old := `{"schema_version":1,"repository":"example-org/widget-app","observed_at":"2026-12-18T02:20:00Z","releases":[],"attempts":[],
		"milestones":[{"number":5,"title":"release/0.0.2","state":"open","open_issues":1,"closed_issues":1}],
		"coverage":{"releases":{"state":"complete","checked_at":"2026-12-18T02:20:00Z"},"attempts":{"state":"complete"},"milestones":{"state":"complete"},"pull_requests":{"state":"complete"}}}`
	if err := os.WriteFile(s.ReleasesPath(), []byte(old), FilePerm); err != nil {
		t.Fatal(err)
	}
	o, err := s.ReadReleases()
	if err != nil {
		t.Fatal(err)
	}
	if len(o.Escalations) != 0 || o.Coverage.Escalations != (SourceCoverage{State: CoverageUnknown}) || o.Coverage.PullRequests.State != CoverageComplete {
		t.Errorf("observation = %+v", o)
	}
	if got := ReconcileReleases(*o); len(got.Versions) != 0 || got.Counts.Escalated != nil {
		t.Errorf("outcomes = %+v", got)
	}
}

func TestReadReleasesDropsCorruptEscalations(t *testing.T) {
	s, _ := openTest(t)
	o := holdObservation(10, nil, openMilestone(5, "release/0.0.2"))
	unknown := hold(5, "release/0.0.2", 10)
	unknown.Reason = "<script>"
	o.Escalations = []ReleaseEscalation{
		hold(0, "release/0.0.2", 10), hold(-1, "release/0.0.2", 10), hold(5, "backlog", 10), hold(5, "", 10), unknown,
		{MilestoneNumber: 5, MilestoneTitle: "release/0.0.2", Reason: EscalationArchiveHeld},
		hold(5, "release/0.0.2", 8), hold(5, "release/0.0.2", 9), stall(5, "release/0.0.2", 7),
	}
	if err := s.WriteReleases(o); err != nil {
		t.Fatal(err)
	}
	got, err := s.ReadReleases()
	if err != nil {
		t.Fatal(err)
	}
	if want := []ReleaseEscalation{hold(5, "release/0.0.2", 9), stall(5, "release/0.0.2", 7)}; !reflect.DeepEqual(got.Escalations, want) {
		t.Errorf("escalations = %+v, want %+v", got.Escalations, want)
	}
}

func escalationWriter(t *testing.T, s *Store) *Writer {
	t.Helper()
	w, err := NewWriter(s, Recovery{}, WriterOptions{Repository: "Example-Org/Widget-App", Now: fixedClock()})
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func escalatedCount(s *Snapshot) int {
	if s.Releases == nil || s.Releases.Counts.Escalated == nil {
		return -1
	}
	return *s.Releases.Counts.Escalated
}

func TestWriterRecordsEscalations(t *testing.T) {
	s, err := Open(t.TempDir(), "Example-Org", "Widget-App")
	if err != nil {
		t.Fatal(err)
	}
	const title = "release/0.0.2"
	w := escalationWriter(t, s)
	w.RecordReleases(holdObservation(10, nil, openMilestone(5, title)))
	measured := waitFor(t, w, "a measured zero", func(s *Snapshot) bool { return escalatedCount(s) == 0 })
	w.RecordMilestoneStall(5, title, *relTime(12))
	escalated := waitFor(t, w, "the stall", func(s *Snapshot) bool { return escalatedCount(s) == 1 })
	if !escalated.UpdatedAt.After(measured.UpdatedAt) || !escalated.Releases.ObservedAt.Equal(*relTime(10)) || escalatedCount(measured) != 0 {
		t.Errorf("escalated snapshot = %+v", escalated.Releases)
	}

	w.RecordReleases(holdObservation(11, []ReleaseEscalation{hold(5, title, 11)}, openMilestone(5, title)))
	held := waitFor(t, w, "the hold", func(s *Snapshot) bool { return s.Releases.ObservedAt.Equal(*relTime(11)) })
	if v := outcomeFor(t, *held.Releases, title); v.EscalationReason != heldReason || !v.LatestAt.Equal(*relTime(12)) {
		t.Errorf("held and stalled version = %+v", v)
	}
	w.RecordReleases(holdObservation(13, []ReleaseEscalation{hold(5, title, 13)}, openMilestone(5, title)))
	polled := waitFor(t, w, "an unchanged poll", func(s *Snapshot) bool { return s.Releases.ObservedAt.Equal(*relTime(13)) })
	if !polled.UpdatedAt.Equal(held.UpdatedAt) {
		t.Error("an unchanged hold moved the last data change")
	}
	closeWriter(t, w)

	restored := escalationWriter(t, s)
	back := restored.Snapshot()
	if !sameReleaseOutcomes(back.Releases, polled.Releases) || escalatedCount(back) != 1 {
		t.Errorf("restored outcomes = %+v, want %+v", back.Releases, polled.Releases)
	}
	if o, _ := restored.ReleaseObservation(); !reflect.DeepEqual(o.Escalations, []ReleaseEscalation{hold(5, title, 11), stall(5, title, 12)}) {
		t.Errorf("restored escalations = %+v", o.Escalations)
	}
	restored.RecordReleases(holdObservation(14, nil, openMilestone(5, title)))
	unlabelled := waitFor(t, restored, "the removed label", func(s *Snapshot) bool { return s.Releases.ObservedAt.Equal(*relTime(14)) })
	if v := outcomeFor(t, *unlabelled.Releases, title); v.EscalationReason != stalledReason {
		t.Errorf("version after the label was removed = %+v", v)
	}
	restored.ClearMilestoneStall(5)
	cleared := waitFor(t, restored, "the closure", func(s *Snapshot) bool { return escalatedCount(s) == 0 })
	if hasVersion(*cleared.Releases, title) {
		t.Errorf("versions after closure = %+v", cleared.Releases.Versions)
	}
	closeWriter(t, restored)
}

func TestWriterKeepsAStallThatPrecedesEveryObservation(t *testing.T) {
	s, err := Open(t.TempDir(), "Example-Org", "Widget-App")
	if err != nil {
		t.Fatal(err)
	}
	w := escalationWriter(t, s)
	w.ClearMilestoneStall(5)
	w.RecordMilestoneStall(5, "backlog", *relTime(12))
	closeWriter(t, w)
	if _, err := os.Stat(s.ReleasesPath()); !os.IsNotExist(err) || w.Snapshot().Releases != nil {
		t.Fatalf("ignored updates created an observation: %v", err)
	}

	w = escalationWriter(t, s)
	w.RecordMilestoneStall(5, "release/0.0.2", *relTime(12))
	closeWriter(t, w)
	restored := escalationWriter(t, s)
	defer closeWriter(t, restored)
	got := restored.Snapshot().Releases
	if v := outcomeFor(t, *got, "release/0.0.2"); v.State != ReleaseStateEscalated || v.EscalationReason != stalledReason {
		t.Errorf("version = %+v", v)
	}
	unread := SourceCoverage{State: CoverageUnknown}
	if want := (ReleaseCoverage{Releases: unread, Attempts: unread, Milestones: unread, PullRequests: unread, Escalations: unread}); got.Coverage != want {
		t.Errorf("coverage = %+v, want nothing read", got.Coverage)
	}
	if data, err := json.Marshal(got.Counts); err != nil || !strings.Contains(string(data), `"escalated":null`) || got.Counts.Unknown != 0 || !got.ObservedAt.IsZero() {
		t.Errorf("counts = %s, %v, observed at %v", data, err, got.ObservedAt)
	}
	restored.RecordReleases(holdObservation(13, nil, openMilestone(5, "release/0.0.2")))
	waitFor(t, restored, "the first observation", func(s *Snapshot) bool { return escalatedCount(s) == 1 })
}
