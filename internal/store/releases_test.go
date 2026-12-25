package store

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

func relTime(minutes int) *time.Time {
	t := t0.Add(time.Duration(minutes) * time.Minute)
	return &t
}

func testRelease(id int64, tag string, published int) ReleaseRecord {
	return ReleaseRecord{ID: id, Tag: tag, CreatedAt: t0.Add(time.Duration(published-1) * time.Minute), PublishedAt: relTime(published), URL: "https://github.com/o/r/releases/tag/" + tag}
}

func testAttempt(run int64, attempt, created int, status, conclusion string) PublicationAttempt {
	return PublicationAttempt{
		RunID: run, Attempt: attempt, WorkflowID: 9, WorkflowPath: ".github/workflows/release.yml",
		DisplayTitle: "Release | release/0.0.1", Event: "push", HeadBranch: "release/0.0.1",
		Status: status, Conclusion: conclusion, CreatedAt: *relTime(created), UpdatedAt: *relTime(created + 1),
		URL: "https://github.com/o/r/actions/runs/1",
	}
}

func completeObservation(at int, releases []ReleaseRecord, attempts []PublicationAttempt) ReleaseObservation {
	return ReleaseObservation{
		Repository: "croixani/dumb-factory",
		ObservedAt: *relTime(at),
		Releases:   releases,
		Attempts:   attempts,
		Coverage: ReleaseCoverage{
			Releases: SourceCoverage{State: CoverageComplete, CheckedAt: relTime(at)},
			Attempts: SourceCoverage{State: CoverageComplete, CheckedAt: relTime(at)},
		},
	}
}

func TestMergeReleasesKeepsLastCompleteObservationOnMissingPermissions(t *testing.T) {
	first := mergeReleaseObservation(nil, completeObservation(10,
		[]ReleaseRecord{testRelease(1, "release/0.0.1", 5)},
		[]PublicationAttempt{testAttempt(1, 1, 4, "completed", "success")}))
	next := ReleaseObservation{
		ObservedAt: *relTime(20),
		Coverage: ReleaseCoverage{
			Releases: SourceCoverage{State: CoverageUnavailable, Reason: CoverageReasonForbidden, CheckedAt: relTime(20)},
			Attempts: SourceCoverage{State: CoverageUnavailable, Reason: CoverageReasonForbidden, CheckedAt: relTime(20)},
		},
	}
	got := mergeReleaseObservation(&first, next)
	if len(got.Releases) != 1 || got.Releases[0].Tag != "release/0.0.1" || len(got.Attempts) != 1 {
		t.Fatalf("cached data lost: %+v", got)
	}
	for name, c := range map[string]SourceCoverage{"releases": got.Coverage.Releases, "attempts": got.Coverage.Attempts} {
		if c.State != CoverageUnavailable || c.Reason != CoverageReasonForbidden {
			t.Errorf("%s coverage = %+v, want unavailable forbidden", name, c)
		}
		if c.CompleteAt == nil || !c.CompleteAt.Equal(*relTime(10)) || c.CheckedAt == nil || !c.CheckedAt.Equal(*relTime(20)) {
			t.Errorf("%s coverage times = %+v", name, c)
		}
	}
	if got.Repository != "croixani/dumb-factory" {
		t.Errorf("repository = %q", got.Repository)
	}
}

func TestMergeReleasesReplacesReleasesAndUnionsAttempts(t *testing.T) {
	first := mergeReleaseObservation(nil, completeObservation(10,
		[]ReleaseRecord{testRelease(1, "release/0.0.1", 5), testRelease(2, "release/0.0.2", 8)},
		[]PublicationAttempt{testAttempt(1, 1, 4, "completed", "failure"), testAttempt(1, 2, 6, "in_progress", "")}))
	updated := testAttempt(1, 2, 6, "completed", "success")
	updated.UpdatedAt = *relTime(30)
	stale := testAttempt(2, 1, 7, "completed", "failure")
	got := mergeReleaseObservation(&first, completeObservation(40,
		[]ReleaseRecord{testRelease(2, "release/0.0.2", 8)},
		[]PublicationAttempt{updated, stale}))
	if len(got.Releases) != 1 || got.Releases[0].ID != 2 {
		t.Errorf("releases = %+v, want only the latest complete list", got.Releases)
	}
	if len(got.Attempts) != 3 {
		t.Fatalf("attempts = %+v, want expired attempt kept beside new ones", got.Attempts)
	}
	if a, ok := got.Attempt(AttemptKey{RunID: 1, Attempt: 2}); !ok || a.Conclusion != "success" {
		t.Errorf("rerun attempt = %+v, %v", a, ok)
	}
	if a, ok := got.Attempt(AttemptKey{RunID: 1, Attempt: 1}); !ok || a.Conclusion != "failure" {
		t.Errorf("earlier attempt = %+v, %v", a, ok)
	}
	if _, ok := got.Attempt(AttemptKey{RunID: 3, Attempt: 1}); ok {
		t.Error("unknown attempt found")
	}

	older := testAttempt(1, 2, 6, "in_progress", "")
	older.UpdatedAt = *relTime(20)
	again := mergeReleaseObservation(&got, completeObservation(50, got.Releases, []PublicationAttempt{older}))
	if a, _ := again.Attempt(AttemptKey{RunID: 1, Attempt: 2}); a.Status != "completed" {
		t.Errorf("stale replay replaced newer attempt: %+v", a)
	}
}

func TestMergeReleasesFlagsRetentionGaps(t *testing.T) {
	tests := []struct {
		name     string
		releases []ReleaseRecord
		attempts []PublicationAttempt
		expired  int
		want     string
	}{
		{"covered", []ReleaseRecord{testRelease(1, "release/0.0.1", 5)}, []PublicationAttempt{testAttempt(1, 1, 4, "completed", "success")}, 0, CoverageComplete},
		{"release before history", []ReleaseRecord{testRelease(1, "release/0.0.1", 5)}, []PublicationAttempt{testAttempt(1, 1, 6, "completed", "success")}, 0, CoveragePartial},
		{"no history", []ReleaseRecord{testRelease(1, "release/0.0.1", 5)}, nil, 0, CoveragePartial},
		{"draft only", []ReleaseRecord{{ID: 1, Tag: "release/0.0.1", Draft: true, CreatedAt: t0}}, nil, 0, CoverageComplete},
		{"expired rerun attempt", nil, []PublicationAttempt{testAttempt(1, 2, 6, "completed", "success")}, 1, CoveragePartial},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			obs := completeObservation(10, tt.releases, tt.attempts)
			obs.Coverage.ExpiredAttempts = tt.expired
			got := mergeReleaseObservation(nil, obs)
			if got.Coverage.Attempts.State != tt.want {
				t.Fatalf("attempt coverage = %+v, want %s", got.Coverage.Attempts, tt.want)
			}
			if tt.want == CoveragePartial && got.Coverage.Attempts.Reason != CoverageReasonRetention {
				t.Errorf("reason = %q, want retention", got.Coverage.Attempts.Reason)
			}
			if got.Coverage.Releases.State != CoverageComplete {
				t.Errorf("release coverage = %+v", got.Coverage.Releases)
			}
		})
	}
}

func TestMergeReleasesKeepsExpiredCountWhileListingUnavailable(t *testing.T) {
	obs := completeObservation(10, nil, []PublicationAttempt{testAttempt(1, 2, 6, "completed", "success")})
	obs.Coverage.ExpiredAttempts = 1
	first := mergeReleaseObservation(nil, obs)
	got := mergeReleaseObservation(&first, ReleaseObservation{
		ObservedAt: *relTime(20),
		Coverage: ReleaseCoverage{
			Releases: SourceCoverage{State: CoverageComplete, CheckedAt: relTime(20)},
			Attempts: SourceCoverage{State: CoverageUnavailable, Reason: CoverageReasonRateLimited, CheckedAt: relTime(20)},
		},
	})
	if got.Coverage.ExpiredAttempts != 1 || got.Coverage.Attempts.Reason != CoverageReasonRateLimited {
		t.Errorf("coverage = %+v", got.Coverage)
	}
	if got.Coverage.HistoryStart == nil || !got.Coverage.HistoryStart.Equal(*relTime(6)) {
		t.Errorf("history start = %v", got.Coverage.HistoryStart)
	}
}

func TestMergeReleasesSanitizesAndBoundsRecords(t *testing.T) {
	bad := testAttempt(1, 1, 4, "completed", "success")
	bad.URL = "javascript:alert(1)"
	bad.DisplayTitle = strings.Repeat("é", MaxDisplayTitleBytes)
	invalid := testAttempt(0, 1, 4, "completed", "success")
	rel := testRelease(1, "release/0.0.1", 3)
	rel.URL = "http://example.com/x"
	obs := completeObservation(10, []ReleaseRecord{rel, {ID: 2}}, []PublicationAttempt{bad, invalid})
	obs.Coverage.Releases.Reason = "anything"
	obs.Coverage.Attempts.State = "bogus"
	got := mergeReleaseObservation(nil, obs)
	if len(got.Releases) != 1 || got.Releases[0].URL != "" {
		t.Errorf("releases = %+v", got.Releases)
	}
	if len(got.Attempts) != 1 || got.Attempts[0].URL != "" || len(got.Attempts[0].DisplayTitle) > MaxDisplayTitleBytes {
		t.Errorf("attempts = %+v", got.Attempts)
	}
	if got.Coverage.Releases.Reason != "" || got.Coverage.Attempts.State != CoverageUnknown {
		t.Errorf("coverage = %+v", got.Coverage)
	}

	many := make([]PublicationAttempt, MaxPublicationAttempts+1)
	for i := range many {
		many[i] = testAttempt(int64(i+1), 1, i, "completed", "success")
	}
	got = mergeReleaseObservation(nil, completeObservation(10, nil, many))
	if len(got.Attempts) != MaxPublicationAttempts || got.Attempts[0].RunID != 2 {
		t.Errorf("bounded attempts = %d starting at %d", len(got.Attempts), got.Attempts[0].RunID)
	}
	if got.Coverage.Attempts.State != CoveragePartial || got.Coverage.Attempts.Reason != CoverageReasonLimit {
		t.Errorf("bounded coverage = %+v", got.Coverage.Attempts)
	}
}

func TestWriterCachesAndRestoresReleaseObservations(t *testing.T) {
	s, _ := openTest(t)
	ws := &warnings{}
	w, err := NewWriter(s, Recovery{}, WriterOptions{Repository: "croixani/dumb-factory", Now: fixedClock(), Warn: ws.add})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := w.ReleaseObservation(); ok {
		t.Fatal("observation before any refresh")
	}
	if !w.RecordReleases(completeObservation(10,
		[]ReleaseRecord{testRelease(1, "release/0.0.1", 5)},
		[]PublicationAttempt{testAttempt(1, 1, 4, "completed", "success")})) {
		t.Fatal("RecordReleases rejected")
	}
	foreign := completeObservation(11, nil, nil)
	foreign.Repository = "other/repo"
	w.RecordReleases(foreign)
	closeWriter(t, w)
	got, ok := w.ReleaseObservation()
	if !ok || len(got.Releases) != 1 || len(got.Attempts) != 1 || !got.ObservedAt.Equal(*relTime(10)) {
		t.Fatalf("cached observation = %+v, %v", got, ok)
	}
	if ws.matching("ignore release observations") != 1 {
		t.Errorf("warnings = %v", ws.list)
	}
	got.Releases[0].Tag = "mutated"
	if again, _ := w.ReleaseObservation(); again.Releases[0].Tag != "release/0.0.1" {
		t.Error("ReleaseObservation returned shared state")
	}

	restored, err := NewWriter(s, Recovery{}, WriterOptions{Repository: "croixani/dumb-factory", Now: fixedClock()})
	if err != nil {
		t.Fatal(err)
	}
	defer closeWriter(t, restored)
	back, ok := restored.ReleaseObservation()
	if !ok || len(back.Releases) != 1 || back.Releases[0].Tag != "release/0.0.1" || back.Coverage.Releases.State != CoverageComplete {
		t.Errorf("restored observation = %+v, %v", back, ok)
	}
}

func TestWriterReleaseCacheFailures(t *testing.T) {
	s, _ := openTest(t)
	if err := os.WriteFile(s.ReleasesPath(), []byte("{"), FilePerm); err != nil {
		t.Fatal(err)
	}
	ws := &warnings{}
	w, err := NewWriter(s, Recovery{}, WriterOptions{Now: fixedClock(), Warn: ws.add})
	if err != nil {
		t.Fatal(err)
	}
	closeWriter(t, w)
	if _, ok := w.ReleaseObservation(); ok || ws.matching("release observations unreadable") != 1 {
		t.Errorf("unreadable cache: warnings %v", ws.list)
	}

	if err := os.WriteFile(s.ReleasesPath(), []byte(`{"schema_version": 2}`), FilePerm); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReadReleases(); err == nil || !strings.Contains(err.Error(), "unsupported schema version") {
		t.Errorf("ReadReleases future schema = %v", err)
	}

	be := newFakeBackend()
	be.failReleases = errors.New("disk full")
	fw, _ := newFakeWriter(t, be, WriterOptions{})
	fw.RecordReleases(completeObservation(10, nil, nil))
	waitFor(t, fw, "storage error", func(s *Snapshot) bool { return s.Health.StorageErrors == 1 })
	if _, ok := fw.ReleaseObservation(); !ok {
		t.Error("in-memory cache lost after storage failure")
	}
}
