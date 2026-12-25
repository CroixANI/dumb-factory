package store

import (
	"testing"
)

func TestSnapshotPublishesReleaseOutcomes(t *testing.T) {
	s, _ := openTest(t)
	w, err := NewWriter(s, Recovery{}, WriterOptions{Repository: "croixani/dumb-factory", Now: fixedClock()})
	if err != nil {
		t.Fatal(err)
	}
	if snap := w.Snapshot(); snap.Releases != nil {
		t.Fatalf("releases before any observation = %+v, want none", snap.Releases)
	}
	sum, err := w.Begin(RunSummary{Kind: KindIssue, IssueNumber: 7, Slot: 1, Stage: StageCoding})
	if err != nil {
		t.Fatal(err)
	}
	w.Update(sum, nil)
	tasksBefore := waitFor(t, w, "running task", func(s *Snapshot) bool { return s.Tasks.Counts.Running == 1 }).Tasks.Counts

	w.RecordReleases(completeObservation(10,
		[]ReleaseRecord{testRelease(1, "release/0.0.2", 8)},
		[]PublicationAttempt{
			tagAttempt(11, 1, 2, "release/0.0.2", "failure"),
			tagAttempt(11, 2, 5, "release/0.0.2", "success"),
			tagAttempt(12, 1, 6, "release/0.0.3", "failure"),
		}))
	first := waitFor(t, w, "release outcomes", func(s *Snapshot) bool { return s.Releases != nil })
	want := ReleaseCounts{Versions: 2, Published: 1, Failed: 1, Recovered: 1, Attempts: 3, FailedAttempts: 2}
	if first.Releases.Counts != want {
		t.Errorf("counts = %+v, want %+v", first.Releases.Counts, want)
	}
	if first.Tasks.Counts != tasksBefore {
		t.Errorf("task counts changed with release data: %+v, want %+v", first.Tasks.Counts, tasksBefore)
	}

	w.RecordReleases(ReleaseObservation{
		ObservedAt: *relTime(30),
		Coverage: ReleaseCoverage{
			Releases: SourceCoverage{State: CoverageUnavailable, Reason: CoverageReasonForbidden, CheckedAt: relTime(30)},
			Attempts: SourceCoverage{State: CoverageUnavailable, Reason: CoverageReasonForbidden, CheckedAt: relTime(30)},
		},
	})
	stale := waitFor(t, w, "stale outcomes", func(s *Snapshot) bool {
		return s.Releases != nil && s.Releases.Coverage.Releases.State == CoverageUnavailable
	}).Releases
	staleWant := want
	staleWant.Failed, staleWant.Unknown = 0, 1
	if stale.Counts != staleWant || len(stale.Versions) != 2 {
		t.Errorf("stale outcomes = %+v, want %+v from the last complete observation", stale.Counts, staleWant)
	}
	if stale.Coverage.Releases.CompleteAt == nil || !stale.Coverage.Releases.CompleteAt.Equal(*relTime(10)) ||
		stale.Coverage.Releases.Reason != CoverageReasonForbidden || !stale.ObservedAt.Equal(*relTime(30)) {
		t.Errorf("stale coverage = %+v observed %v", stale.Coverage.Releases, stale.ObservedAt)
	}
	if first.Releases.Coverage.Releases.State != CoverageComplete {
		t.Errorf("an earlier snapshot changed after a later observation: %+v", first.Releases.Coverage.Releases)
	}
	closeWriter(t, w)

	restored, err := NewWriter(s, Recovery{}, WriterOptions{Repository: "croixani/dumb-factory", Now: fixedClock()})
	if err != nil {
		t.Fatal(err)
	}
	defer closeWriter(t, restored)
	back := restored.Snapshot().Releases
	if back == nil || back.Counts != staleWant || back.Coverage.Releases.State != CoverageUnavailable {
		t.Errorf("restored outcomes = %+v", back)
	}
}
