package dashboard

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/store"
)

const taskPR = "https://github.com/o/r/pull/42"

func decodeStatus(t *testing.T, s *Server) (Status, map[string]json.RawMessage) {
	t.Helper()
	body := liveResponse(t, s, StatusPath)
	var st Status
	if err := json.Unmarshal([]byte(body), &st); err != nil {
		t.Fatalf("decode status: %v\n%s", err, body)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal([]byte(body), &raw); err != nil {
		t.Fatal(err)
	}
	return st, raw
}

func cycleRun(id, cycle string, seq int, start time.Time, status store.Status) store.RunSummary {
	finished := start.Add(time.Minute)
	r := store.RunSummary{
		RunID: id, CycleID: cycle, RunSequence: seq, Repository: "o/r", Kind: store.KindIssue, IssueNumber: 7,
		Status: status, Stage: store.StageFailed, StartedAt: start, UpdatedAt: finished, FinishedAt: &finished,
		Steps: []store.Step{{StageID: "implementation", Attempt: 1, WorkerID: "coder", Role: "coder", Provider: "claude",
			StartedAt: &start, FinishedAt: &finished, DurationMS: time.Minute.Milliseconds(), Status: "failed", CostUSD: ptr(0.1)}},
	}
	if status == store.StatusRunning {
		r.FinishedAt = nil
	}
	return r
}

func groupedSnapshot(now time.Time, runs []store.RunSummary) *store.Snapshot {
	snap := &store.Snapshot{GeneratedAt: now, Aggregates: store.Aggregate(runs, now)}
	for _, r := range runs {
		switch {
		case r.Status == store.StatusRunning && r.SlotReleased():
			snap.Waiting = append(snap.Waiting, r)
		case r.Status == store.StatusRunning:
			snap.Active = append(snap.Active, r)
		default:
			snap.Recent = append(snap.Recent, r)
		}
	}
	snap.Tasks = store.SummarizeTasks(store.ReduceCycles(runs, nil, now), 0)
	return snap
}

func cycleIDs(cycles []store.CycleOutcome) string {
	var out []string
	for _, c := range cycles {
		out = append(out, c.CycleID)
	}
	return strings.Join(out, ",")
}

func TestStatusExposesGroupedTasksAlongsideRuns(t *testing.T) {
	var runs []store.RunSummary
	for i := 0; i < 4; i++ {
		runs = append(runs, cycleRun(fmt.Sprintf("retry-%d", i), "cycle-retry", i+1, t0.Add(time.Duration(i)*time.Minute), store.StatusFailed))
	}
	for i := 0; i < 3; i++ {
		runs = append(runs, cycleRun(fmt.Sprintf("single-%d", i), fmt.Sprintf("cycle-single-%d", i), 1, t0.Add(time.Duration(10+i)*time.Minute), store.StatusFailed))
	}
	waiting := cycleRun("waiting", "cycle-waiting", 1, t0.Add(-time.Hour), store.StatusRunning)
	waiting.Stage, waiting.PRURL = store.StageWaitingMerge, taskPR
	waiting.SlotTransitions = []store.SlotTransition{{Time: t0.Add(-time.Hour), Slot: 1}, {Time: t0.Add(-30 * time.Minute), Slot: 0}}
	active := cycleRun("active", "cycle-active", 1, t0.Add(20*time.Minute), store.StatusRunning)
	active.Stage, active.Slot = store.StageCoding, 1
	runs = append(runs, waiting, active)
	snap := groupedSnapshot(t0.Add(time.Hour), runs)

	s := NewServer(ServerOptions{Repository: "o/r", Slots: 1, HistoryLimit: 3})
	s.Publish(snap)
	st, raw := decodeStatus(t, s)

	if st.Tasks.Counts != (store.TaskCounts{Total: 6, Running: 1, Waiting: 1, Failed: 4}) {
		t.Errorf("task counts = %+v", st.Tasks.Counts)
	}
	if st.Aggregates.Runs.Total != 9 || st.Aggregates.Runs.Failed != 7 {
		t.Errorf("physical runs = %+v, want all nine runs", st.Aggregates.Runs)
	}
	if got := cycleIDs(st.Tasks.History); got != "cycle-single-2,cycle-single-1,cycle-single-0" {
		t.Errorf("history = %s, want the newest three tasks", got)
	}
	if got := cycleIDs(st.Tasks.Active); got != "cycle-active" {
		t.Errorf("active tasks = %s", got)
	}
	if len(st.Tasks.Waiting) != 1 || st.Tasks.Waiting[0].CycleID != "cycle-waiting" || st.Tasks.Waiting[0].PRURL != taskPR {
		t.Fatalf("waiting tasks = %+v", st.Tasks.Waiting)
	}
	w := st.Tasks.Waiting[0]
	if w.Usage.CostUSD.Total == nil || *w.Usage.CostUSD.Total != 0.1 || len(w.Attempts) != 1 || len(w.Attempts[0].Steps) != 1 {
		t.Errorf("waiting task lost usage or attempts: %+v", w)
	}
	if len(st.Waiting) != 1 || st.Waiting[0].CycleID != "cycle-waiting" || len(st.Active) != 1 || len(st.Recent) != 3 {
		t.Errorf("run fields changed: active %d waiting %d recent %d", len(st.Active), len(st.Waiting), len(st.Recent))
	}
	for _, key := range []string{"active", "waiting", "recent", "aggregates", "tasks"} {
		if _, ok := raw[key]; !ok {
			t.Errorf("status missing %q", key)
		}
	}

	all := statusTasks(snap.Tasks, 0)
	var retry store.CycleOutcome
	for _, c := range all.History {
		if c.CycleID == "cycle-retry" {
			retry = c
		}
	}
	if len(retry.Attempts) != 4 || retry.Runs.Total != 4 {
		t.Errorf("retried task = %+v, want four grouped attempts", retry)
	}
}

func TestStatusGroupedTasksExcludePrivateText(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "issue-7-coder.log")
	const transcript = "TRANSCRIPT-CONTENT-3b8e"
	if err := os.WriteFile(logPath, []byte(transcript+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	const (
		summary  = "PRIVATE-SUMMARY-0c4d"
		progress = "PRIVATE-PROGRESS-a1f9"
		session  = "PRIVATE-SESSION-6e72"
		digest   = "PRIVATE-DIGEST-d55b"
	)
	run := cycleRun("r1", "cycle-1", 1, t0, store.StatusFailed)
	run.Summary, run.ProgressNote = summary, progress
	run.Steps[0].Summary, run.Steps[0].LogFile = summary, logPath
	run.Steps[0].ACP = &store.ACPAttempt{SessionID: session, SkillDigest: digest, PromptBytes: 512}
	s := NewServer(ServerOptions{})
	s.Publish(groupedSnapshot(t0.Add(time.Hour), []store.RunSummary{run}))
	_, raw := decodeStatus(t, s)

	tasks := string(raw["tasks"])
	for _, secret := range []string{transcript, summary, progress, session, digest, `"acp"`, `"prompt_bytes"`, `"progress_note"`} {
		if strings.Contains(tasks, secret) {
			t.Errorf("grouped tasks leak %s: %s", secret, tasks)
		}
	}
	encodedPath, err := json.Marshal(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(tasks, `"log_file":`+string(encodedPath)) {
		t.Errorf("grouped tasks do not reference the log path: %s", tasks)
	}
	if strings.Contains(liveResponse(t, s, StatusPath), transcript) {
		t.Errorf("transcript content leaked into the status")
	}
}

func TestStatusGroupedTasksAreEmptyListsWithoutData(t *testing.T) {
	for name, snap := range map[string]*store.Snapshot{"no snapshot": nil, "bare snapshot": {GeneratedAt: t0}} {
		s := NewServer(ServerOptions{})
		if snap != nil {
			s.Publish(snap)
		}
		_, raw := decodeStatus(t, s)
		var tasks map[string]json.RawMessage
		if err := json.Unmarshal(raw["tasks"], &tasks); err != nil {
			t.Fatalf("%s: tasks = %s: %v", name, raw["tasks"], err)
		}
		for _, key := range []string{"by_day", "active", "waiting", "history"} {
			if string(tasks[key]) != "[]" {
				t.Errorf("%s: tasks.%s = %s, want an empty list", name, key, tasks[key])
			}
		}
		if !strings.Contains(string(tasks["counts"]), `"total":0`) || !strings.Contains(string(tasks["usage"]), `"cost_usd":{"total":null`) {
			t.Errorf("%s: tasks = %s, want zero counts and unknown usage", name, raw["tasks"])
		}
	}
}

func TestStatusGroupedTasksMatchPublishedSnapshot(t *testing.T) {
	runs := []store.RunSummary{
		cycleRun("a1", "cycle-a", 1, t0, store.StatusFailed),
		cycleRun("a2", "cycle-a", 2, t0.Add(5*time.Minute), store.StatusFailed),
		cycleRun("b1", "cycle-b", 1, t0.Add(10*time.Minute), store.StatusFailed),
	}
	snap := groupedSnapshot(t0.Add(time.Hour), runs)
	want, err := json.Marshal(statusTasks(snap.Tasks, DefaultHistoryLimit))
	if err != nil {
		t.Fatal(err)
	}
	s := NewServer(ServerOptions{})
	s.Publish(snap)
	first, raw := decodeStatus(t, s)
	if string(raw["tasks"]) != string(want) {
		t.Errorf("status tasks = %s, want the snapshot %s", raw["tasks"], want)
	}
	if !strings.Contains(liveResponse(t, s, "/"), fmt.Sprintf(`data-version="%d"`, first.Version)) {
		t.Errorf("page and status come from different revisions")
	}

	snap.Tasks.History[0].Attempts[0].RunID = "mutated"
	snap.Tasks.Counts.Total = 99
	again, raw := decodeStatus(t, s)
	if again.Version != first.Version || string(raw["tasks"]) != string(want) {
		t.Errorf("served tasks changed without a publish: %s", raw["tasks"])
	}
}

func TestStatusGroupedTasksFromWriter(t *testing.T) {
	st, err := store.Open(t.TempDir(), "owner", "repo")
	if err != nil {
		t.Fatal(err)
	}
	rec, err := st.Recover(t0)
	if err != nil {
		t.Fatal(err)
	}
	srv := NewServer(ServerOptions{Repository: "owner/repo", Slots: 1})
	w, err := store.NewWriter(st, rec, store.WriterOptions{Repository: "owner/repo", Slots: 1, OnSnapshot: srv.Publish})
	if err != nil {
		t.Fatal(err)
	}
	r, err := w.Begin(store.RunSummary{Kind: store.KindIssue, IssueNumber: 77, Slot: 1, Stage: store.StageCoding})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	r.Status, r.Stage, r.FinishedAt = store.StatusFailed, store.StageFailed, &now
	w.Update(r, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := w.Close(ctx); err != nil {
		t.Fatal(err)
	}
	status, raw := decodeStatus(t, srv)
	want, err := json.Marshal(statusTasks(w.Snapshot().Tasks, DefaultHistoryLimit))
	if err != nil {
		t.Fatal(err)
	}
	if string(raw["tasks"]) != string(want) {
		t.Errorf("status tasks = %s, want writer snapshot %s", raw["tasks"], want)
	}
	if len(status.Tasks.History) != 1 || status.Tasks.History[0].CycleID == "" || status.Tasks.History[0].CycleID != status.Recent[0].CycleID {
		t.Fatalf("history = %+v, recent = %+v; want one task keyed by the run's cycle", status.Tasks.History, status.Recent)
	}
	if a := status.Tasks.History[0].Attempts; len(a) != 1 || a[0].RunID != r.RunID || a[0].Status != store.StatusFailed {
		t.Errorf("attempts = %+v", a)
	}
}
