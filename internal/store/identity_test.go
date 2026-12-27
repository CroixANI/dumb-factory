package store

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

//go:embed testdata/identity-summary.json
var identitySummaryJSON string

type previousReaderStep struct {
	BlueprintID string `json:"blueprint_id,omitempty"`
	StageID     string `json:"stage_id,omitempty"`
	Attempt     int    `json:"attempt,omitempty"`
	Role        string `json:"role,omitempty"`
	DurationMS  int64  `json:"duration_ms"`
	Status      string `json:"status,omitempty"`
}

type previousReaderSummary struct {
	SchemaVersion int                  `json:"schema_version"`
	RunID         string               `json:"run_id"`
	Kind          string               `json:"kind,omitempty"`
	ArchiveChange string               `json:"archive_change,omitempty"`
	Milestone     string               `json:"milestone,omitempty"`
	Status        Status               `json:"status,omitempty"`
	StartedAt     time.Time            `json:"started_at"`
	FinishedAt    *time.Time           `json:"finished_at,omitempty"`
	Steps         []previousReaderStep `json:"steps,omitempty"`
}

func readWithPreviousReader(data []byte) (previousReaderSummary, error) {
	var r previousReaderSummary
	if err := json.Unmarshal(data, &r); err != nil {
		return r, err
	}
	if r.SchemaVersion > 1 {
		return r, fmt.Errorf("unsupported schema version %d", r.SchemaVersion)
	}
	return r, nil
}

func identitySummary() RunSummary {
	return RunSummary{
		Kind:            KindArchive,
		ArchiveChange:   "alpha,beta",
		Milestone:       "release/0.0.10",
		MilestoneNumber: 12,
		ArchiveChanges:  []string{"alpha", "beta"},
		CycleID:         "cycle-archive-12",
		RunSequence:     27,
		Stage:           StageArchiving,
		Steps: []Step{{
			BlueprintID: BlueprintArchive, StageID: "archive", WorkerID: "coder", Attempt: 2,
			Role: "archiving", Provider: "claude", DurationMS: 4000, Status: "failed",
			OccurrenceID: "occ-archive-1", ExecutionID: "exec-7", CostUSD: ptr(1.5),
		}},
	}
}

func writeRawSummary(t *testing.T, s *Store, id, content string) {
	t.Helper()
	dir := filepath.Join(s.runsDir, id)
	if err := os.MkdirAll(dir, DirPerm); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, SummaryFileName), []byte(content), FilePerm); err != nil {
		t.Fatal(err)
	}
}

func TestIdentityFieldsKeepSchemaVersionOne(t *testing.T) {
	if SchemaVersion != 1 {
		t.Fatalf("SchemaVersion = %d, want 1 so older readers keep accepting summaries", SchemaVersion)
	}
	s, _ := openTest(t)
	r, err := s.StartRun(identitySummary(), t0)
	if err != nil {
		t.Fatal(err)
	}
	r.Revision = 4
	if err := s.WriteSummary(r); err != nil {
		t.Fatal(err)
	}
	dir, _ := s.RunDir(r.RunID)
	data, err := os.ReadFile(filepath.Join(dir, SummaryFileName))
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{
		"schema_version": "1", "cycle_id": `"cycle-archive-12"`, "run_sequence": "27",
		"revision": "4", "milestone_number": "12",
	} {
		if got := string(raw[key]); got != want {
			t.Errorf("%s = %s, want %s", key, got, want)
		}
	}
	if !strings.Contains(string(data), `"occurrence_id": "occ-archive-1"`) || !strings.Contains(string(data), `"execution_id": "exec-7"`) {
		t.Errorf("step identities missing:\n%s", data)
	}

	got, err := s.ReadSummary(r.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, r) {
		t.Errorf("round trip = %+v, want %+v", got, r)
	}
}

func TestPreviousReaderAcceptsIdentityFields(t *testing.T) {
	r, err := readWithPreviousReader([]byte(identitySummaryJSON))
	if err != nil {
		t.Fatalf("previous reader rejected summary: %v", err)
	}
	if r.SchemaVersion != 1 || r.RunID != "identity-1" || r.Kind != KindArchive || r.ArchiveChange != "alpha,beta" ||
		r.Milestone != "release/0.0.10" || r.Status != StatusFailed || r.FinishedAt == nil {
		t.Errorf("previous reader fields = %+v", r)
	}
	if len(r.Steps) != 1 || r.Steps[0].StageID != "archive" || r.Steps[0].Attempt != 2 || r.Steps[0].DurationMS != 4000 {
		t.Errorf("previous reader steps = %+v", r.Steps)
	}

	s, _ := openTest(t)
	written, err := s.StartRun(identitySummary(), t0)
	if err != nil {
		t.Fatal(err)
	}
	dir, _ := s.RunDir(written.RunID)
	data, err := os.ReadFile(filepath.Join(dir, SummaryFileName))
	if err != nil {
		t.Fatal(err)
	}
	if old, err := readWithPreviousReader(data); err != nil || old.RunID != written.RunID || len(old.Steps) != 1 {
		t.Errorf("previous reader on written summary = %+v, %v", old, err)
	}
}

func TestReadSummaryWithIdentityFields(t *testing.T) {
	s, _ := openTest(t)
	writeRawSummary(t, s, "identity-1", identitySummaryJSON)
	r, err := s.ReadSummary("identity-1")
	if err != nil {
		t.Fatal(err)
	}
	if r.CycleID != "cycle-archive-12" || r.RunSequence != 27 || r.Revision != 9 || r.MilestoneNumber != 12 ||
		!slices.Equal(r.ArchiveChanges, []string{"alpha", "beta"}) {
		t.Errorf("identity fields = %+v", r)
	}
	if st := r.Steps[0]; st.OccurrenceID != "occ-archive-1" || st.ExecutionID != "exec-7" {
		t.Errorf("step identities = %+v", st)
	}
}

func TestLegacySummaryHasNoIdentityFields(t *testing.T) {
	s, _ := openTest(t)
	writeRawSummary(t, s, "legacy-1", legacySummaryJSON)
	r, err := s.ReadSummary("legacy-1")
	if err != nil {
		t.Fatal(err)
	}
	if r.CycleID != "" || r.RunSequence != 0 || r.Revision != 0 || r.MilestoneNumber != 0 || r.ArchiveChanges != nil {
		t.Errorf("legacy identity invented: %+v", r)
	}
	if st := r.Steps[0]; st.OccurrenceID != "" || st.ExecutionID != "" {
		t.Errorf("legacy step identity invented: %+v", st)
	}
	agg := Aggregate([]RunSummary{r}, t0)
	if agg.Runs.Total != 1 || agg.Usage.Steps != 1 {
		t.Errorf("legacy aggregates = %+v", agg)
	}
}

func TestReadSummaryRejectsInvalidIdentityFields(t *testing.T) {
	s, _ := openTest(t)
	cases := map[string]string{
		"future-identity":   `{"schema_version": 2, "run_id": "future-identity", "cycle_id": "c"}`,
		"negative-revision": `{"schema_version": 1, "run_id": "negative-revision", "revision": -1}`,
		"text-sequence":     `{"schema_version": 1, "run_id": "text-sequence", "run_sequence": "2"}`,
		"scalar-changes":    `{"schema_version": 1, "run_id": "scalar-changes", "archive_changes": "alpha"}`,
		"numeric-execution": `{"schema_version": 1, "run_id": "numeric-execution", "steps": [{"execution_id": 7}]}`,
	}
	for id, content := range cases {
		writeRawSummary(t, s, id, content)
		if r, err := s.ReadSummary(id); err == nil {
			t.Errorf("ReadSummary(%q) = %+v, want error", id, r)
		}
	}
}

func TestCloneSummaryCopiesIdentityFields(t *testing.T) {
	orig := identitySummary()
	orig.RunID = "clone-1"
	cp := cloneSummary(orig)
	if !reflect.DeepEqual(cp, orig) {
		t.Fatalf("clone = %+v, want %+v", cp, orig)
	}
	cp.ArchiveChanges[0] = "mutated"
	cp.Steps[0].OccurrenceID = "mutated"
	*cp.Steps[0].CostUSD = 99
	if orig.ArchiveChanges[0] != "alpha" || orig.Steps[0].OccurrenceID != "occ-archive-1" || *orig.Steps[0].CostUSD != 1.5 {
		t.Errorf("clone shares state with original: %+v", orig)
	}
	if empty := cloneSummary(RunSummary{}); empty.ArchiveChanges != nil || empty.Steps != nil {
		t.Errorf("clone invented collections: %+v", empty)
	}
}

func TestWriterSnapshotIdentityFieldsAreImmutable(t *testing.T) {
	be := newFakeBackend()
	w, _ := newFakeWriter(t, be, WriterOptions{})
	r, err := w.Begin(identitySummary())
	if err != nil {
		t.Fatal(err)
	}
	snap := waitFor(t, w, "begin", func(s *Snapshot) bool { return len(s.Active) == 1 })

	r.ArchiveChanges[0] = "caller"
	r.Steps[0].ExecutionID = "caller"
	snap.Active[0].ArchiveChanges[1] = "reader"
	snap.Active[0].Steps[0].OccurrenceID = "reader"
	w.Progress(r.RunID, "next", 1)
	next := waitFor(t, w, "progress", func(s *Snapshot) bool { return s != snap && len(s.Active) == 1 && s.Active[0].CurrentTurn == 1 })
	got := next.Active[0]
	if !slices.Equal(got.ArchiveChanges, []string{"alpha", "beta"}) || got.CycleID != "cycle-archive-12" ||
		got.RunSequence != 27 || got.MilestoneNumber != 12 {
		t.Errorf("writer identity mutated: %+v", got)
	}
	if st := got.Steps[0]; st.OccurrenceID != "occ-archive-1" || st.ExecutionID != "exec-7" {
		t.Errorf("writer step identity mutated: %+v", st)
	}
	stored, _ := be.summary(r.RunID)
	if !slices.Equal(stored.ArchiveChanges, []string{"alpha", "beta"}) || stored.Steps[0].ExecutionID != "exec-7" {
		t.Errorf("stored identity mutated: %+v", stored)
	}

	r.ArchiveChanges = []string{"alpha", "beta"}
	r.Steps[0].ExecutionID = "exec-7"
	r.Status, r.Stage = StatusFailed, StageFailed
	w.Update(r, nil)
	done := waitFor(t, w, "finished", func(s *Snapshot) bool { return len(s.Recent) == 1 })
	done.Recent[0].ArchiveChanges[0] = "recent"
	if _, err := w.Begin(RunSummary{Stage: StageCoding}); err != nil {
		t.Fatal(err)
	}
	again := waitFor(t, w, "republish", func(s *Snapshot) bool { return len(s.Active) == 1 && len(s.Recent) == 1 })
	if again.Recent[0].ArchiveChanges[0] != "alpha" {
		t.Errorf("recent identity mutated: %+v", again.Recent[0])
	}
}

func TestWriterAdvancesRevisionMonotonically(t *testing.T) {
	be := newFakeBackend()
	w, _ := newFakeWriter(t, be, WriterOptions{})
	r, err := w.Begin(RunSummary{Stage: StageCoding})
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, w, "begin", func(s *Snapshot) bool { return len(s.Active) == 1 && s.Active[0].Revision == 1 })

	w.Progress(r.RunID, "turn", 1)
	waitFor(t, w, "progress", func(s *Snapshot) bool { return len(s.Active) == 1 && s.Active[0].Revision == 2 })

	r.Stage = StageReviewing
	w.Update(r, nil)
	waitFor(t, w, "stale caller copy", func(s *Snapshot) bool { return len(s.Active) == 1 && s.Active[0].Revision == 3 })

	r.Revision = 10
	r.Status, r.Stage = StatusSucceeded, StageCompleted
	w.Update(r, nil)
	snap := waitFor(t, w, "finished", func(s *Snapshot) bool { return len(s.Recent) == 1 })
	if got := snap.Recent[0].Revision; got != 11 {
		t.Errorf("revision after ahead caller = %d, want 11", got)
	}
	r.Revision = 0
	r.Status = StatusFailed
	w.Update(r, nil)
	closeWriter(t, w)
	if stored, _ := be.summary(r.RunID); stored.Revision != 11 || stored.Status != StatusSucceeded {
		t.Errorf("stored after ignored update = revision %d status %s", stored.Revision, stored.Status)
	}
}

func TestRecoverAdvancesRevisionOfInterruptedRuns(t *testing.T) {
	s, _ := openTest(t)
	open := identitySummary()
	open.Revision = 5
	open, err := s.StartRun(open, t0)
	if err != nil {
		t.Fatal(err)
	}
	done := identitySummary()
	done.Status, done.Revision = StatusSucceeded, 3
	done, err = s.StartRun(done, t0.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	rec, err := s.Recover(t0.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(rec.Runs) != 2 || rec.Runs[0].RunID != open.RunID || rec.Runs[0].Revision != 6 || rec.Runs[1].Revision != 3 {
		t.Fatalf("recovered = %+v", rec.Runs)
	}
	if rec.Runs[0].CycleID != "cycle-archive-12" || rec.Runs[0].Steps[0].ExecutionID != "exec-7" {
		t.Errorf("recovery lost identity: %+v", rec.Runs[0])
	}
	stored, err := s.ReadSummary(open.RunID)
	if err != nil || stored.Revision != 6 || stored.Status != StatusInterrupted {
		t.Errorf("persisted interruption = %+v, %v", stored, err)
	}
}

func TestNextRevisionSaturates(t *testing.T) {
	cases := []struct{ stored, proposed, want uint64 }{
		{0, 0, 1},
		{4, 2, 5},
		{2, 4, 5},
		{math.MaxUint64 - 1, 0, math.MaxUint64},
		{math.MaxUint64, 0, math.MaxUint64},
		{0, math.MaxUint64, math.MaxUint64},
	}
	for _, c := range cases {
		if got := nextRevision(c.stored, c.proposed); got != c.want {
			t.Errorf("nextRevision(%d, %d) = %d, want %d", c.stored, c.proposed, got, c.want)
		}
	}
}

func TestAggregateUsesLatestRevisionPerRun(t *testing.T) {
	newer := RunSummary{RunID: "r1", Revision: 4, Status: StatusSucceeded, StartedAt: t0,
		Steps: []Step{{Role: "coding", CostUSD: ptr(2.0)}, {Role: "reviewing", CostUSD: ptr(1.0)}}}
	older := RunSummary{RunID: "r1", Revision: 2, Status: StatusRunning, StartedAt: t0,
		Steps: []Step{{Role: "coding", CostUSD: ptr(2.0)}}}
	for name, runs := range map[string][]RunSummary{
		"newer last":  {older, newer},
		"newer first": {newer, older},
	} {
		agg := Aggregate(runs, t0)
		if agg.Runs.Total != 1 || agg.Runs.Succeeded != 1 || agg.Usage.Steps != 2 {
			t.Errorf("%s: runs %+v steps %d", name, agg.Runs, agg.Usage.Steps)
		}
		checkMetric(t, name+" cost", agg.Usage.CostUSD, ptr(3.0), 2, 2)
	}
	legacy := []RunSummary{
		{RunID: "r2", Status: StatusRunning, StartedAt: t0},
		{RunID: "r2", Status: StatusFailed, StartedAt: t0},
	}
	if agg := Aggregate(legacy, t0); agg.Runs.Total != 1 || agg.Runs.Failed != 1 {
		t.Errorf("legacy duplicates without revision = %+v", agg.Runs)
	}
}
