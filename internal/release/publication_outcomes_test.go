package release

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/store"
)

func publicationFixture(t *testing.T, name string) json.RawMessage {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "publications", name))
	if err != nil {
		t.Fatal(err)
	}
	return json.RawMessage(raw)
}

func fixtureRuns(t *testing.T, extra ...string) map[string]any {
	t.Helper()
	var page struct {
		Runs []json.RawMessage `json:"workflow_runs"`
	}
	if err := json.Unmarshal(publicationFixture(t, "runs.json"), &page); err != nil {
		t.Fatal(err)
	}
	runs := make([]json.RawMessage, 0, len(extra)+len(page.Runs))
	for _, name := range extra {
		runs = append(runs, publicationFixture(t, name))
	}
	runs = append(runs, page.Runs...)
	return map[string]any{"total_count": len(runs), "workflow_runs": runs}
}

func refreshOutcomes(t *testing.T, c *PublicationCollector, w *store.Writer, clock *testClock) store.ReleaseOutcomes {
	t.Helper()
	if ran, err := c.Refresh(context.Background()); !ran {
		t.Fatalf("Refresh did not run: %v", err)
	}
	observedAt(t, w, clock.Now())
	got, ok := w.ReleaseOutcomes()
	if !ok {
		t.Fatal("no release outcomes")
	}
	return got
}

func versionOutcome(t *testing.T, o store.ReleaseOutcomes, tag string) store.ReleaseVersion {
	t.Helper()
	for _, v := range o.Versions {
		if v.Tag == tag {
			return v
		}
	}
	t.Fatalf("no outcome for %s", tag)
	return store.ReleaseVersion{}
}

func attemptKeys(v store.ReleaseVersion) []store.AttemptKey {
	keys := make([]store.AttemptKey, len(v.Attempts))
	for i, a := range v.Attempts {
		keys[i] = a.Key()
	}
	return keys
}

func TestPublicationOutcomesReconcileRealisticHistoryByTag(t *testing.T) {
	gh := installPublicationGH(t)
	gh.respond(releasesPage1, publicationFixture(t, "releases.json"))
	gh.respond(runsPage1, fixtureRuns(t))
	gh.respond(attemptPath(2001, 1), publicationFixture(t, "attempt-2001-1.json"))
	gh.respond(attemptPath(1002, 1), publicationFixture(t, "attempt-1002-1.json"))

	w := newCache(t)
	clock := &testClock{now: time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)}
	c := newTestCollector(w, clock, 10)
	got := refreshOutcomes(t, c, w, clock)
	if calls := gh.calls(); len(calls) != 5 {
		t.Errorf("first refresh calls = %q", calls)
	}

	want := store.ReleaseCounts{
		Versions: 5, Published: 3, Failed: 1, Escalated: new(int), Unknown: 1, Recovered: 1,
		Attempts: 7, FailedAttempts: 4, Unassigned: 1, Ignored: 1,
	}
	if !reflect.DeepEqual(got.Counts, want) {
		t.Errorf("counts = %+v, want %+v", got.Counts, want)
	}
	if got.Coverage.Attempts.State != store.CoveragePartial || got.Coverage.Attempts.Reason != store.CoverageReasonRetention {
		t.Errorf("attempt coverage = %+v", got.Coverage.Attempts)
	}
	if got.Assignment != store.CoveragePartial || len(got.Unassigned) != 1 || got.Unassigned[0].RunID != 1001 {
		t.Errorf("legacy milestone run assigned: %s %+v", got.Assignment, got.Unassigned)
	}

	recovered := versionOutcome(t, got, "release/0.0.9")
	if recovered.State != store.ReleaseStatePublished || !recovered.Recovered || recovered.FailedAttempts != 2 {
		t.Errorf("release/0.0.9 = %+v", recovered)
	}
	if keys := attemptKeys(recovered); len(keys) != 3 || keys[0] != (store.AttemptKey{RunID: 2001, Attempt: 1}) ||
		keys[1] != (store.AttemptKey{RunID: 2001, Attempt: 2}) || keys[2] != (store.AttemptKey{RunID: 2002, Attempt: 1}) {
		t.Errorf("release/0.0.9 attempts = %+v", keys)
	}

	retried := versionOutcome(t, got, "release/0.0.8")
	if retried.State != store.ReleaseStatePublished || retried.Recovered || retried.FailedAttempts != 1 || len(retried.Attempts) != 2 {
		t.Errorf("release/0.0.8 = %+v", retried)
	}
	for _, a := range retried.Attempts {
		if a.RunID == 1001 {
			t.Errorf("legacy milestone run attributed through its shared commit: %+v", a)
		}
	}

	draft := versionOutcome(t, got, "release/0.0.10")
	if draft.State != store.ReleaseStateFailed || draft.Release == nil || !draft.Release.Draft {
		t.Errorf("release/0.0.10 = %+v", draft)
	}
	if v := versionOutcome(t, got, "release/0.0.11"); v.State != store.ReleaseStateUnknown || len(v.Attempts) != 1 {
		t.Errorf("cancelled release/0.0.11 = %+v", v)
	}
	if v := versionOutcome(t, got, "release/0.0.7"); v.State != store.ReleaseStatePublished || len(v.Attempts) != 0 {
		t.Errorf("release/0.0.7 before history = %+v", v)
	}

	gh.respond(runsPage1, fixtureRuns(t, "run-3002-in-progress.json"))
	clock.advance(10 * time.Minute)
	active := refreshOutcomes(t, c, w, clock)
	for _, call := range gh.calls() {
		if strings.Contains(call, "/attempts/") {
			t.Errorf("replay refetched a cached attempt: %s", call)
		}
	}
	if v := versionOutcome(t, active, "release/0.0.10"); v.State != store.ReleaseStateInProgress || len(v.Attempts) != 2 {
		t.Errorf("active retry = %+v", v)
	}
	if active.Counts.Failed != 0 || active.Counts.InProgress != 1 || active.Counts.Published != 3 || active.Counts.Attempts != 8 {
		t.Errorf("active counts = %+v", active.Counts)
	}

	gh.respond(runsPage1, fixtureRuns(t, "run-3002-failed.json"))
	gh.fail(releasesPage1, "gh: Resource not accessible by integration (HTTP 403)\n")
	clock.advance(10 * time.Minute)
	blind := refreshOutcomes(t, c, w, clock)
	if blind.Coverage.Releases.State != store.CoverageUnavailable || blind.Coverage.Releases.Reason != store.CoverageReasonForbidden {
		t.Errorf("release coverage = %+v", blind.Coverage.Releases)
	}
	if v := versionOutcome(t, blind, "release/0.0.10"); v.State != store.ReleaseStateUnknown || v.FailedAttempts != 2 {
		t.Errorf("failure without confirmed absence = %+v", v)
	}
	if blind.Counts.Published != 3 || blind.Counts.Failed != 0 || blind.Counts.Recovered != 1 || blind.Counts.FailedAttempts != 5 {
		t.Errorf("counts without release lookup = %+v", blind.Counts)
	}

	gh.respond(releasesPage1, publicationFixture(t, "releases.json"))
	clock.advance(10 * time.Minute)
	restored := refreshOutcomes(t, c, w, clock)
	if v := versionOutcome(t, restored, "release/0.0.10"); v.State != store.ReleaseStateFailed {
		t.Errorf("confirmed failure after lookup recovered = %+v", v)
	}
	if restored.Counts.Attempts != 8 || restored.Counts.Unassigned != 1 {
		t.Errorf("replayed counts = %+v", restored.Counts)
	}
}
