package store

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 18, 2, 7, 2, 0, time.UTC)

func openTest(t *testing.T) (*Store, string) {
	t.Helper()
	root := t.TempDir()
	s, err := Open(root, "CroixANI", "Dumb-Factory")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	return s, root
}

func ptr[T any](v T) *T { return &v }

func checkPerm(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	if runtime.GOOS == "windows" {
		return
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	if got := info.Mode().Perm(); got != want {
		t.Errorf("%s permissions = %o, want %o", path, got, want)
	}
}

func TestRepoDirLowercaseSeparateComponents(t *testing.T) {
	root := filepath.Join("state")
	a, err := RepoDir(root, "A-B", "C")
	if err != nil {
		t.Fatal(err)
	}
	b, err := RepoDir(root, "a", "B-C")
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(root, AppDirName, "a-b", "c"); a != want {
		t.Errorf("RepoDir(A-B/C) = %q, want %q", a, want)
	}
	if want := filepath.Join(root, AppDirName, "a", "b-c"); b != want {
		t.Errorf("RepoDir(a/B-C) = %q, want %q", b, want)
	}
	if a == b {
		t.Error("a-b/c and a/b-c must not share a directory")
	}
}

func TestRepoDirRejectsInvalidComponents(t *testing.T) {
	cases := []struct{ root, owner, repo string }{
		{"", "o", "r"},
		{"s", "", "r"},
		{"s", "o", ""},
		{"s", "../x", "r"},
		{"s", "o/p", "r"},
		{"s", "-o", "r"},
		{"s", "o-", "r"},
		{"s", strings.Repeat("o", 40), "r"},
		{"s", "o", ".."},
		{"s", "o", "."},
		{"s", "o", ".hidden"},
		{"s", "o", "r."},
		{"s", "o", `r\x`},
		{"s", "o", "r/x"},
		{"s", "o", "r x"},
		{"s", "o", strings.Repeat("r", 101)},
	}
	for _, c := range cases {
		if _, err := RepoDir(c.root, c.owner, c.repo); err == nil {
			t.Errorf("RepoDir(%q, %q, %q) succeeded, want error", c.root, c.owner, c.repo)
		}
	}
	if _, err := RepoDir("s", "my_org", "repo.go"); err != nil {
		t.Errorf("valid components rejected: %v", err)
	}
}

func TestOpenCreatesPrivateDirectories(t *testing.T) {
	s, root := openTest(t)
	want := filepath.Join(root, AppDirName, "croixani", "dumb-factory")
	if s.Dir() != want {
		t.Fatalf("Dir = %q, want %q", s.Dir(), want)
	}
	for _, d := range []string{
		filepath.Join(root, AppDirName),
		filepath.Join(root, AppDirName, "croixani"),
		want,
		filepath.Join(want, RunsDirName),
	} {
		checkPerm(t, d, DirPerm)
	}
}

func TestOpenTightensExistingPermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX permissions")
	}
	root := t.TempDir()
	dir := filepath.Join(root, AppDirName, "o", "r", RunsDirName)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(root, "o", "r"); err != nil {
		t.Fatal(err)
	}
	checkPerm(t, dir, DirPerm)
	checkPerm(t, filepath.Join(root, AppDirName), DirPerm)
}

func TestStartRunUniqueAttemptsAndSlotReuse(t *testing.T) {
	s, _ := openTest(t)
	seen := map[string]bool{}
	// The same issue retried several times in the same slot and second.
	for i := 0; i < 5; i++ {
		r, err := s.StartRun(RunSummary{Kind: KindIssue, IssueNumber: 94, Slot: 1, BlueprintID: BlueprintIssue}, t0)
		if err != nil {
			t.Fatalf("StartRun %d: %v", i, err)
		}
		if seen[r.RunID] {
			t.Fatalf("duplicate run id %q", r.RunID)
		}
		seen[r.RunID] = true
		if r.SchemaVersion != SchemaVersion || r.Status != StatusRunning || !r.StartedAt.Equal(t0) {
			t.Errorf("unexpected initial summary %+v", r)
		}
		dir, _ := s.RunDir(r.RunID)
		checkPerm(t, dir, DirPerm)
		checkPerm(t, filepath.Join(dir, SummaryFileName), FilePerm)
		got, err := s.ReadSummary(r.RunID)
		if err != nil {
			t.Fatal(err)
		}
		if got.RunID != r.RunID || got.IssueNumber != 94 || got.Slot != 1 {
			t.Errorf("ReadSummary = %+v", got)
		}
		// Finish it so the slot is reused by the next attempt.
		fin := t0.Add(time.Minute)
		got.Status, got.Stage, got.FinishedAt = StatusFailed, StageFailed, &fin
		if err := s.WriteSummary(got); err != nil {
			t.Fatal(err)
		}
	}
	rec, err := s.Recover(t0.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(rec.Runs) != 5 || len(rec.Interrupted) != 0 || len(rec.Warnings) != 0 {
		t.Fatalf("Recover = %d runs, %v interrupted, %v warnings", len(rec.Runs), rec.Interrupted, rec.Warnings)
	}
}

func TestStartRunRetriesCollisions(t *testing.T) {
	s, _ := openTest(t)
	calls := 0
	s.randRead = func(b []byte) (int, error) {
		calls++
		for i := range b {
			b[i] = 0
		}
		if calls > 2 {
			b[0] = byte(calls)
		}
		return len(b), nil
	}
	a, err := s.StartRun(RunSummary{}, t0)
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.StartRun(RunSummary{}, t0)
	if err != nil {
		t.Fatal(err)
	}
	if a.RunID == b.RunID {
		t.Fatalf("collision not resolved: %q", a.RunID)
	}
	if !strings.HasPrefix(a.RunID, "20261218T020702Z-") {
		t.Errorf("run id %q lacks UTC timestamp prefix", a.RunID)
	}

	s.randRead = func([]byte) (int, error) { return 0, errors.New("no entropy") }
	if _, err := s.StartRun(RunSummary{}, t0); err == nil {
		t.Error("StartRun succeeded without entropy")
	}
}

func TestStepIdentifiersAndAttemptsRoundTrip(t *testing.T) {
	s, _ := openTest(t)
	r, err := s.StartRun(RunSummary{Kind: KindIssue, IssueNumber: 7, BlueprintID: BlueprintIssue}, t0)
	if err != nil {
		t.Fatal(err)
	}
	review := func(round int) Step {
		return Step{
			BlueprintID: BlueprintIssue, StageID: "review", WorkerID: "reviewer",
			Attempt: r.NextAttempt("review"), Role: "reviewing", Provider: "codex",
			Round: round, DurationMS: 1200, Status: "approved",
			InputTokens: ptr(int64(10)), CostUSD: ptr(0.0), LogFile: "/logs/review.log",
		}
	}
	r.Steps = append(r.Steps, review(1))
	r.Steps = append(r.Steps, Step{BlueprintID: BlueprintIssue, StageID: "fix", WorkerID: "coder", Attempt: r.NextAttempt("fix")})
	r.Steps = append(r.Steps, review(2))
	if err := s.WriteSummary(r); err != nil {
		t.Fatal(err)
	}
	for _, st := range r.Steps {
		st := st
		if err := s.AppendEvent(r.RunID, Event{Time: t0, Type: EventStep, BlueprintID: st.BlueprintID, StageID: st.StageID, WorkerID: st.WorkerID, Attempt: st.Attempt, Step: &st}); err != nil {
			t.Fatal(err)
		}
	}

	got, err := s.ReadSummary(r.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Steps) != 3 {
		t.Fatalf("steps = %d", len(got.Steps))
	}
	if got.Steps[0].Attempt != 1 || got.Steps[2].Attempt != 2 || got.Steps[1].Attempt != 1 {
		t.Errorf("attempts = %d,%d,%d", got.Steps[0].Attempt, got.Steps[1].Attempt, got.Steps[2].Attempt)
	}
	if got.NextAttempt("review") != 3 || got.NextAttempt("other") != 1 || got.NextAttempt("") != 1 {
		t.Error("NextAttempt mismatch")
	}
	st := got.Steps[0]
	if st.BlueprintID != BlueprintIssue || st.StageID != "review" || st.WorkerID != "reviewer" {
		t.Errorf("identifiers lost: %+v", st)
	}
	if st.InputTokens == nil || *st.InputTokens != 10 || st.CostUSD == nil || *st.CostUSD != 0 {
		t.Errorf("measured metrics lost: %+v", st)
	}
	if st.OutputTokens != nil || st.NumTurns != nil {
		t.Errorf("unknown metrics invented: %+v", st)
	}

	log, err := s.ReadEvents(r.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if len(log.Events) != 3 || log.Malformed != 0 || log.TornTail {
		t.Fatalf("event log = %+v", log)
	}
	for i, e := range log.Events {
		if e.RunID != r.RunID || e.StageID != got.Steps[i].StageID || e.Attempt != got.Steps[i].Attempt || e.WorkerID == "" || e.BlueprintID != BlueprintIssue {
			t.Errorf("event %d = %+v", i, e)
		}
	}
	dir, _ := s.RunDir(r.RunID)
	checkPerm(t, filepath.Join(dir, EventsFileName), FilePerm)
}

func TestSummaryTimestampsUTC(t *testing.T) {
	s, _ := openTest(t)
	loc := time.FixedZone("X", 3*3600)
	r, err := s.StartRun(RunSummary{StartedAt: t0.In(loc)}, t0.In(loc))
	if err != nil {
		t.Fatal(err)
	}
	dir, _ := s.RunDir(r.RunID)
	data, err := os.ReadFile(filepath.Join(dir, SummaryFileName))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"started_at": "2026-12-18T02:07:02Z"`) {
		t.Errorf("summary not UTC RFC 3339:\n%s", data)
	}
}

func TestWriteSummaryValidation(t *testing.T) {
	s, _ := openTest(t)
	for _, id := range []string{"", "..", "../x", "a/b", ".x", "-x", "a b"} {
		if err := s.WriteSummary(RunSummary{RunID: id}); !errors.Is(err, ErrInvalidRunID) {
			t.Errorf("WriteSummary(%q) = %v, want ErrInvalidRunID", id, err)
		}
	}
	if err := s.WriteSummary(RunSummary{RunID: "missing"}); err == nil {
		t.Error("WriteSummary created a run without StartRun")
	}
	if err := s.AppendEvent("missing", Event{Type: EventStage}); err == nil {
		t.Error("AppendEvent created a run without StartRun")
	}
}

func TestWriteFileAtomicReplacesWithoutLeftovers(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	if err := os.WriteFile(path, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := WriteFileAtomic(path, []byte("new")); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "new" {
		t.Fatalf("content = %q, %v", data, err)
	}
	checkPerm(t, path, FilePerm)
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Errorf("leftover files: %v", entries)
	}
	if err := WriteFileAtomic(filepath.Join(dir, "missing", "x"), nil); err == nil {
		t.Error("WriteFileAtomic into missing directory succeeded")
	}
}

func TestReadSummaryErrors(t *testing.T) {
	s, _ := openTest(t)
	mk := func(id, content string) {
		dir := filepath.Join(s.runsDir, id)
		if err := os.MkdirAll(dir, DirPerm); err != nil {
			t.Fatal(err)
		}
		if content != "" {
			if err := os.WriteFile(filepath.Join(dir, SummaryFileName), []byte(content), FilePerm); err != nil {
				t.Fatal(err)
			}
		}
	}
	mk("malformed", `{"schema_version": 1, "run_id": `)
	mk("future", `{"schema_version": 99, "run_id": "future"}`)
	mk("mismatch", `{"schema_version": 1, "run_id": "other"}`)
	mk("empty", "")
	for _, id := range []string{"malformed", "future", "mismatch", "empty"} {
		if _, err := s.ReadSummary(id); err == nil {
			t.Errorf("ReadSummary(%q) succeeded", id)
		}
	}
	if _, err := s.ReadSummary("../etc"); !errors.Is(err, ErrInvalidRunID) {
		t.Errorf("traversal not rejected: %v", err)
	}
}

func TestLegacySummaryReadableWithoutInventedIdentifiers(t *testing.T) {
	s, _ := openTest(t)
	legacy := `{"run_id":"legacy-1","kind":"issue","issue_number":3,"stage":"completed","status":"succeeded",
"started_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:10:00Z","finished_at":"2026-01-01T00:10:00Z",
"steps":[{"role":"coding","provider":"claude","duration_ms":5000,"status":"success"}]}`
	dir := filepath.Join(s.runsDir, "legacy-1")
	if err := os.Mkdir(dir, DirPerm); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, SummaryFileName), []byte(legacy), FilePerm); err != nil {
		t.Fatal(err)
	}
	r, err := s.ReadSummary("legacy-1")
	if err != nil {
		t.Fatal(err)
	}
	if r.SchemaVersion != 0 || r.BlueprintID != "" || r.Slot != 0 {
		t.Errorf("legacy fields invented: %+v", r)
	}
	st := r.Steps[0]
	if st.BlueprintID != "" || st.StageID != "" || st.WorkerID != "" || st.Attempt != 0 || st.CostUSD != nil || st.InputTokens != nil {
		t.Errorf("legacy step fields invented: %+v", st)
	}
	if !r.Finished() {
		t.Error("legacy succeeded run reported unfinished")
	}
}

func TestRecoverMarksUnfinishedRunsInterrupted(t *testing.T) {
	s, _ := openTest(t)
	now := t0.Add(2 * time.Hour)

	done, err := s.StartRun(RunSummary{Kind: KindIssue, IssueNumber: 1, Slot: 1}, t0)
	if err != nil {
		t.Fatal(err)
	}
	fin := t0.Add(time.Minute)
	done.Status, done.Stage, done.FinishedAt = StatusSucceeded, StageCompleted, &fin
	if err := s.WriteSummary(done); err != nil {
		t.Fatal(err)
	}

	active, err := s.StartRun(RunSummary{Kind: KindIssue, IssueNumber: 2, Slot: 1, Stage: StageReviewing}, t0.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AppendEvent(active.RunID, Event{Time: t0, Type: EventStage, Stage: StageReviewing}); err != nil {
		t.Fatal(err)
	}
	// Torn final event from a crash mid-append.
	evPath := filepath.Join(s.runsDir, active.RunID, EventsFileName)
	f, err := os.OpenFile(evPath, os.O_APPEND|os.O_WRONLY, FilePerm)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(`{"ts":"2026-12-18T02:08:00Z","run_id":"x","type":"progr`); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	// Legacy unfinished run without status, finish time or identifiers.
	legacyDir := filepath.Join(s.runsDir, "legacy-open")
	if err := os.Mkdir(legacyDir, DirPerm); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(legacyDir, SummaryFileName),
		[]byte(`{"run_id":"legacy-open","stage":"coding","started_at":"2026-12-17T00:00:00Z","updated_at":"2026-12-17T00:00:00Z"}`), FilePerm); err != nil {
		t.Fatal(err)
	}

	// Unreadable summary, a run directory with no summary yet, a stray file
	// and an invalid directory name.
	badDir := filepath.Join(s.runsDir, "bad")
	if err := os.Mkdir(badDir, DirPerm); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(badDir, SummaryFileName), []byte("{not json"), FilePerm); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(s.runsDir, "nosummary"), DirPerm); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.runsDir, "stray.txt"), nil, FilePerm); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(s.runsDir, ".tmp"), DirPerm); err != nil {
		t.Fatal(err)
	}

	rec, err := s.Recover(now)
	if err != nil {
		t.Fatal(err)
	}
	if len(rec.Warnings) != 3 {
		t.Errorf("warnings = %v, want 3 (bad, nosummary, .tmp)", rec.Warnings)
	}
	if len(rec.Runs) != 3 {
		t.Fatalf("runs = %d, want 3", len(rec.Runs))
	}
	if rec.Runs[0].RunID != "legacy-open" || rec.Runs[1].RunID != done.RunID || rec.Runs[2].RunID != active.RunID {
		t.Errorf("runs not ordered by start: %s, %s, %s", rec.Runs[0].RunID, rec.Runs[1].RunID, rec.Runs[2].RunID)
	}
	want := map[string]bool{active.RunID: true, "legacy-open": true}
	if len(rec.Interrupted) != 2 || !want[rec.Interrupted[0]] || !want[rec.Interrupted[1]] {
		t.Errorf("interrupted = %v", rec.Interrupted)
	}
	for _, r := range rec.Runs {
		if r.RunID == done.RunID {
			if r.Status != StatusSucceeded {
				t.Errorf("finished run changed: %+v", r)
			}
			continue
		}
		if r.Status != StatusInterrupted || r.FinishedAt != nil {
			t.Errorf("run %s not interrupted: %+v", r.RunID, r)
		}
	}

	// Persisted: active keeps its stage, legacy keeps its version and lacks identifiers.
	gotActive, err := s.ReadSummary(active.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if gotActive.Status != StatusInterrupted || gotActive.Stage != StageReviewing || !gotActive.UpdatedAt.Equal(now) {
		t.Errorf("persisted active = %+v", gotActive)
	}
	raw, err := os.ReadFile(filepath.Join(legacyDir, SummaryFileName))
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	if fields["status"] != string(StatusInterrupted) || fields["schema_version"] != float64(0) {
		t.Errorf("legacy persisted = %s", raw)
	}
	for _, k := range []string{"blueprint_id", "slot", "kind", "finished_at"} {
		if _, ok := fields[k]; ok {
			t.Errorf("legacy summary gained %q: %s", k, raw)
		}
	}

	// The torn line is ignored, and the interruption event stays readable.
	log, err := s.ReadEvents(active.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if len(log.Events) != 2 || log.Malformed != 1 || log.TornTail {
		t.Fatalf("event log after recovery = %+v", log)
	}
	if e := log.Events[1]; e.Type != EventInterrupted || e.Stage != StageReviewing || !e.Time.Equal(now) {
		t.Errorf("interruption event = %+v", e)
	}

	// A second restart finds nothing new to interrupt and never counts twice.
	rec2, err := s.Recover(now.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(rec2.Interrupted) != 0 || len(rec2.Runs) != 3 {
		t.Errorf("second recovery = %v interrupted, %d runs", rec2.Interrupted, len(rec2.Runs))
	}
	log2, _ := s.ReadEvents(active.RunID)
	if len(log2.Events) != 2 {
		t.Errorf("second recovery appended events: %d", len(log2.Events))
	}
}

func TestRecoverPersistFailureStillInterrupts(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX permissions")
	}
	if os.Geteuid() == 0 {
		t.Skip("root ignores permissions")
	}
	s, _ := openTest(t)
	r, err := s.StartRun(RunSummary{Stage: StageCoding}, t0)
	if err != nil {
		t.Fatal(err)
	}
	dir, _ := s.RunDir(r.RunID)
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, DirPerm) })
	rec, err := s.Recover(t0.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(rec.Runs) != 1 || rec.Runs[0].Status != StatusInterrupted {
		t.Errorf("in-memory run not interrupted: %+v", rec.Runs)
	}
	if len(rec.Warnings) != 2 {
		t.Errorf("warnings = %v, want persist and event failures", rec.Warnings)
	}
}

func TestRecoverMissingRunsDir(t *testing.T) {
	s, _ := openTest(t)
	if err := os.Remove(s.runsDir); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Recover(t0); err == nil {
		t.Error("Recover without runs directory succeeded")
	}
}
