package store

import (
	"context"
	"testing"
	"time"
)

func milestoneAttempt(run int64, attempt, created int, title, conclusion string) PublicationAttempt {
	a := testAttempt(run, attempt, created, "completed", conclusion)
	a.Event, a.HeadBranch, a.DisplayTitle = "milestone", "main", title
	return a
}

func tagAttempt(run int64, attempt, created int, tag, conclusion string) PublicationAttempt {
	a := testAttempt(run, attempt, created, "completed", conclusion)
	a.HeadBranch, a.DisplayTitle = tag, "Release | "+tag
	return a
}

func draftRelease(id int64, tag string, created int) ReleaseRecord {
	r := testRelease(id, tag, created)
	r.Draft, r.PublishedAt = true, nil
	return r
}

func outcomeFor(t *testing.T, o ReleaseOutcomes, tag string) ReleaseVersion {
	t.Helper()
	for _, v := range o.Versions {
		if v.Tag == tag {
			return v
		}
	}
	t.Fatalf("no outcome for %s in %+v", tag, o.Versions)
	return ReleaseVersion{}
}

func TestReleaseTagOfRequiresWorkflowTriggerAndTagEvidence(t *testing.T) {
	legacyPush := testAttempt(1, 1, 0, "completed", "success")
	legacyPush.DisplayTitle, legacyPush.HeadBranch = "fix: keep release drafts resumable (#380)", "release/0.0.8"
	dispatch := tagAttempt(1, 1, 0, "release/0.0.9", "success")
	dispatch.Event = "workflow_dispatch"
	otherWorkflow := tagAttempt(1, 1, 0, "release/0.0.9", "success")
	otherWorkflow.WorkflowPath = ".github/workflows/ci.yml"
	pinned := tagAttempt(1, 1, 0, "release/0.0.9", "success")
	pinned.WorkflowPath = ReleaseWorkflowPath + "@refs/tags/release/0.0.9"
	mismatch := tagAttempt(1, 1, 0, "release/0.0.9", "success")
	mismatch.DisplayTitle = "Release | release/0.0.8"
	branchPush := tagAttempt(1, 1, 0, "main", "failure")
	cases := []struct {
		name string
		a    PublicationAttempt
		want string
	}{
		{"structured milestone", milestoneAttempt(1, 1, 0, "Release | release/0.0.10 Factory Panel", "failure"), "release/0.0.10"},
		{"structured milestone without description", milestoneAttempt(1, 1, 0, "Release | release/0.0.9", "failure"), "release/0.0.9"},
		{"prerelease milestone", milestoneAttempt(1, 1, 0, "Release | release/1.2.3-rc.1\tNotes", "failure"), "release/1.2.3-rc.1"},
		{"legacy milestone", milestoneAttempt(1, 1, 0, "Release", "failure"), ""},
		{"legacy milestone with release name", milestoneAttempt(1, 1, 0, "release/0.0.9", "failure"), ""},
		{"non-release milestone", milestoneAttempt(1, 1, 0, "Release | backlog", "skipped"), ""},
		{"indented milestone", milestoneAttempt(1, 1, 0, "Release |  release/0.0.9", "skipped"), ""},
		{"invalid milestone version", milestoneAttempt(1, 1, 0, "Release | release/0.9", "failure"), ""},
		{"empty milestone title", milestoneAttempt(1, 1, 0, "Release | ", "failure"), ""},
		{"structured tag push", tagAttempt(1, 1, 0, "release/0.0.9", "success"), "release/0.0.9"},
		{"pinned workflow path", pinned, "release/0.0.9"},
		{"legacy tag push verified by ref", legacyPush, "release/0.0.8"},
		{"title disagrees with ref", mismatch, ""},
		{"push without tag ref", branchPush, ""},
		{"unsupported trigger", dispatch, ""},
		{"other workflow", otherWorkflow, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := ReleaseTagOf(tc.a)
			if got != tc.want || ok != (tc.want != "") {
				t.Errorf("ReleaseTagOf = %q, %v, want %q", got, ok, tc.want)
			}
		})
	}
}

func TestReconcileRecoversAcrossTriggersAndReplay(t *testing.T) {
	obs := completeObservation(60,
		[]ReleaseRecord{testRelease(7, "release/0.0.9", 40)},
		[]PublicationAttempt{
			milestoneAttempt(100, 1, 10, "Release | release/0.0.9 Ready handoff", "failure"),
			milestoneAttempt(100, 2, 20, "Release | release/0.0.9 Ready handoff", "failure"),
			tagAttempt(200, 1, 30, "release/0.0.9", "success"),
		})
	merged := mergeReleaseObservation(nil, obs)
	replayed := mergeReleaseObservation(&merged, obs)
	duplicated := obs
	duplicated.Attempts = append(append([]PublicationAttempt(nil), obs.Attempts...), obs.Attempts...)
	for name, o := range map[string]ReleaseObservation{"first": merged, "replay": replayed, "duplicates": duplicated} {
		t.Run(name, func(t *testing.T) {
			got := ReconcileReleases(o)
			want := ReleaseCounts{Versions: 1, Published: 1, Recovered: 1, Attempts: 3, FailedAttempts: 2}
			if got.Counts != want {
				t.Errorf("counts = %+v, want %+v", got.Counts, want)
			}
			v := outcomeFor(t, got, "release/0.0.9")
			if v.State != ReleaseStatePublished || !v.Recovered || v.Release == nil || v.Release.ID != 7 {
				t.Errorf("version = %+v", v)
			}
			order := []AttemptKey{{100, 1}, {100, 2}, {200, 1}}
			for i, k := range order {
				if v.Attempts[i].Key() != k {
					t.Errorf("attempt %d = %+v, want %+v", i, v.Attempts[i].Key(), k)
				}
			}
			if got.Assignment != CoverageComplete || len(got.Unassigned) != 0 {
				t.Errorf("assignment = %s, unassigned %+v", got.Assignment, got.Unassigned)
			}
		})
	}
}

func TestReconcileKeepsPublishedVersionAfterLaterFailures(t *testing.T) {
	sameAttempt := tagAttempt(300, 1, 10, "release/0.0.8", "failure")
	sameAttempt.UpdatedAt = *relTime(14)
	got := ReconcileReleases(completeObservation(60,
		[]ReleaseRecord{testRelease(8, "release/0.0.8", 12)},
		[]PublicationAttempt{
			sameAttempt,
			tagAttempt(300, 2, 30, "release/0.0.8", "failure"),
			milestoneAttempt(301, 1, 40, "Release | release/0.0.8", "timed_out"),
		}))
	v := outcomeFor(t, got, "release/0.0.8")
	if v.State != ReleaseStatePublished || v.Recovered || v.FailedAttempts != 3 || len(v.Attempts) != 3 {
		t.Errorf("version = %+v", v)
	}
	if got.Counts.Published != 1 || got.Counts.Failed != 0 || got.Counts.Recovered != 0 {
		t.Errorf("counts = %+v", got.Counts)
	}
}

func TestReconcileDraftFailsUntilActiveRetry(t *testing.T) {
	releases := []ReleaseRecord{draftRelease(10, "release/0.0.10", 15)}
	failed := []PublicationAttempt{
		milestoneAttempt(400, 1, 10, "Release | release/0.0.10 Factory Panel", "failure"),
		tagAttempt(401, 1, 20, "release/0.0.10", "cancelled"),
	}
	got := ReconcileReleases(completeObservation(60, releases, failed))
	if v := outcomeFor(t, got, "release/0.0.10"); v.State != ReleaseStateFailed || v.FailedAttempts != 1 {
		t.Errorf("draft version = %+v", v)
	}
	if got.Counts.Failed != 1 || got.Counts.Published != 0 {
		t.Errorf("counts = %+v", got.Counts)
	}
	retry := tagAttempt(401, 2, 30, "release/0.0.10", "")
	retry.Status = "in_progress"
	got = ReconcileReleases(completeObservation(60, releases, append(failed, retry)))
	if v := outcomeFor(t, got, "release/0.0.10"); v.State != ReleaseStateInProgress {
		t.Errorf("retried version = %+v", v)
	}
	if got.Counts.Failed != 0 || got.Counts.InProgress != 1 {
		t.Errorf("retried counts = %+v", got.Counts)
	}
}

func TestReconcileFailureRequiresSufficientCoverage(t *testing.T) {
	attempts := []PublicationAttempt{milestoneAttempt(500, 1, 10, "Release | release/0.0.11", "failure")}
	cases := []struct {
		name               string
		releases, attempts SourceCoverage
		want               string
	}{
		{"complete", SourceCoverage{State: CoverageComplete}, SourceCoverage{State: CoverageComplete}, ReleaseStateFailed},
		{"retention gap", SourceCoverage{State: CoverageComplete}, SourceCoverage{State: CoveragePartial, Reason: CoverageReasonRetention}, ReleaseStateFailed},
		{"releases forbidden", SourceCoverage{State: CoverageUnavailable, Reason: CoverageReasonForbidden}, SourceCoverage{State: CoverageComplete}, ReleaseStateUnknown},
		{"releases unknown", SourceCoverage{}, SourceCoverage{State: CoverageComplete}, ReleaseStateUnknown},
		{"attempts rate limited", SourceCoverage{State: CoverageComplete}, SourceCoverage{State: CoverageUnavailable, Reason: CoverageReasonRateLimited}, ReleaseStateUnknown},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			o := completeObservation(60, nil, attempts)
			o.Coverage.Releases, o.Coverage.Attempts = tc.releases, tc.attempts
			if v := outcomeFor(t, ReconcileReleases(o), "release/0.0.11"); v.State != tc.want {
				t.Errorf("state = %s, want %s", v.State, tc.want)
			}
		})
	}
}

func TestReconcileMissingEvidenceContributesNoVersionOutcome(t *testing.T) {
	legacy := milestoneAttempt(600, 1, 10, "Release", "failure")
	legacy.HeadSHA = "abc"
	shared := tagAttempt(601, 1, 12, "release/0.0.7", "success")
	shared.HeadSHA = "abc"
	got := ReconcileReleases(completeObservation(60,
		[]ReleaseRecord{testRelease(7, "release/0.0.7", 14), draftRelease(13, "release/0.0.13", 20)},
		[]PublicationAttempt{
			legacy,
			shared,
			milestoneAttempt(602, 1, 20, "Release | backlog", "skipped"),
			milestoneAttempt(603, 1, 22, "Release | release/0.0.12", "cancelled"),
			tagAttempt(604, 1, 24, "release/0.0.13", "failure"),
			tagAttempt(604, 2, 26, "release/0.0.13", "success"),
			tagAttempt(605, 1, 28, "release/0.0.14", "skipped"),
			tagAttempt(606, 1, 30, "release/0.0.15", "startup_failure"),
		}))
	want := ReleaseCounts{Versions: 5, Published: 1, Unknown: 4, Attempts: 6, FailedAttempts: 1, Unassigned: 1, Ignored: 1}
	if got.Counts != want {
		t.Errorf("counts = %+v, want %+v", got.Counts, want)
	}
	if len(got.Unassigned) != 1 || got.Unassigned[0].RunID != 600 || got.Assignment != CoveragePartial {
		t.Errorf("unassigned = %+v, assignment %s", got.Unassigned, got.Assignment)
	}
	if v := outcomeFor(t, got, "release/0.0.7"); v.Recovered || len(v.Attempts) != 1 || v.Attempts[0].RunID != 601 {
		t.Errorf("shared commit version = %+v", v)
	}
	for _, tag := range []string{"release/0.0.12", "release/0.0.13", "release/0.0.14", "release/0.0.15"} {
		if v := outcomeFor(t, got, tag); v.State != ReleaseStateUnknown {
			t.Errorf("%s state = %s", tag, v.State)
		}
	}
	if got.Versions[0].Tag != "release/0.0.15" {
		t.Errorf("versions not sorted by latest activity: %+v", got.Versions[0])
	}
}

func TestReconcilePrefersPublishedReleaseOverDraftWithSameTag(t *testing.T) {
	got := ReconcileReleases(completeObservation(60,
		[]ReleaseRecord{draftRelease(1, "release/0.0.9", 5), testRelease(2, "release/0.0.9", 9)},
		nil))
	v := outcomeFor(t, got, "release/0.0.9")
	if got.Counts.Versions != 1 || v.State != ReleaseStatePublished || v.Release.ID != 2 {
		t.Errorf("version = %+v, counts %+v", v, got.Counts)
	}
}

func TestReconcileOrdersRerunsByActualStart(t *testing.T) {
	first := milestoneAttempt(700, 1, 10, "Release | release/0.0.16", "failure")
	tag := tagAttempt(701, 1, 20, "release/0.0.16", "success")
	rerun := milestoneAttempt(700, 2, 10, "Release | release/0.0.16", "failure")
	rerun.StartedAt, rerun.UpdatedAt = relTime(30), *relTime(31)
	got := ReconcileReleases(completeObservation(60, nil, []PublicationAttempt{tag, rerun, first}))
	v := outcomeFor(t, got, "release/0.0.16")
	if v.State != ReleaseStateFailed {
		t.Errorf("state = %s, want failed after the later rerun", v.State)
	}
	if v.Attempts[0].Key() != (AttemptKey{700, 1}) || v.Attempts[1].Key() != (AttemptKey{700, 2}) || v.Attempts[2].Key() != (AttemptKey{701, 1}) {
		t.Errorf("attempt order = %+v", v.Attempts)
	}
}

func TestReconcileReturnsIndependentCopies(t *testing.T) {
	obs := completeObservation(60, []ReleaseRecord{testRelease(7, "release/0.0.9", 40)},
		[]PublicationAttempt{tagAttempt(200, 1, 30, "release/0.0.9", "success")})
	got := ReconcileReleases(obs)
	*got.Versions[0].Release.PublishedAt = time.Time{}
	got.Versions[0].Attempts[0].Conclusion = "failure"
	if obs.Releases[0].PublishedAt.IsZero() || obs.Attempts[0].Conclusion != "success" {
		t.Errorf("reconciliation aliases its input: %+v", obs)
	}
}

func TestWriterReleaseOutcomesReconcileCachedObservations(t *testing.T) {
	st, _ := openTest(t)
	w, err := NewWriter(st, Recovery{}, WriterOptions{Repository: "croixani/dumb-factory"})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := w.ReleaseOutcomes(); ok {
		t.Fatal("outcomes before any observation")
	}
	obs := completeObservation(60,
		[]ReleaseRecord{testRelease(7, "release/0.0.9", 40)},
		[]PublicationAttempt{
			milestoneAttempt(100, 1, 10, "Release | release/0.0.9", "failure"),
			milestoneAttempt(100, 2, 20, "Release | release/0.0.9", "failure"),
			tagAttempt(200, 1, 30, "release/0.0.9", "success"),
		})
	w.RecordReleases(obs)
	w.RecordReleases(obs)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := w.Close(ctx); err != nil {
		t.Fatal(err)
	}
	got, ok := w.ReleaseOutcomes()
	if !ok || got.Counts.Published != 1 || got.Counts.Attempts != 3 || got.Counts.FailedAttempts != 2 {
		t.Fatalf("outcomes = %+v, %v", got.Counts, ok)
	}
	reopened, err := NewWriter(st, Recovery{}, WriterOptions{Repository: "croixani/dumb-factory"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reopened.Close(ctx) }()
	again, ok := reopened.ReleaseOutcomes()
	if !ok || again.Counts != got.Counts {
		t.Errorf("outcomes after restart = %+v, want %+v", again.Counts, got.Counts)
	}
}
