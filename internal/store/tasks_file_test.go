package store

import (
	"errors"
	"fmt"
	"io"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/runner"
)

func mustReadTasks(t *testing.T, s *Store) TasksFile {
	t.Helper()
	file, err := ReadTasks(s.TasksPath())
	if err != nil {
		t.Fatal(err)
	}
	return file
}

func (h *heartbeatHarness) lastTasks(t *testing.T) []TaskRecord {
	t.Helper()
	h.be.mu.Lock()
	defer h.be.mu.Unlock()
	file, err := DecodeTasks(h.be.tasks[len(h.be.tasks)-1])
	if err != nil {
		t.Fatal(err)
	}
	return file.Tasks
}

func TestTaskRecordsResumeAndReconcile(t *testing.T) {
	h := newHeartbeatWriter(t, 1)
	h.waitState(t, 1, nil)
	start := h.clock.Now()
	r, err := h.w.Begin(RunSummary{Kind: KindIssue, Repository: "owner/repo", IssueNumber: 7, IssueTitle: "Issue", PRURL: cyclePR1})
	if err != nil {
		t.Fatal(err)
	}
	h.waitState(t, 2, nil)
	r.Status = StatusInterrupted
	r.Steps = []Step{{StageID: implementationStageID, CostUSD: ptr(1.0), InputTokens: ptr(int64(20))}}
	r.ChangeSizes = []ChangeSize{{BaseSHA: "base", HeadSHA: "first", Code: LineCounts{Added: 5}}, {BaseSHA: "base", HeadSHA: "fixed", Tests: LineCounts{Added: 10}}}
	if !h.w.Update(r, nil) {
		t.Fatal("interruption dropped")
	}
	h.waitState(t, 3, nil)
	tasks := h.lastTasks(t)
	if len(tasks) != 1 || tasks[0].Status != TaskInterrupted || tasks[0].ChangeSize != nil {
		t.Fatalf("interrupted = %+v", tasks)
	}
	cycle := tasks[0].CycleID
	h.clock.Advance(time.Second)
	resumed, err := h.w.Begin(RunSummary{Kind: KindResume, Repository: r.Repository, IssueNumber: r.IssueNumber, PRURL: cyclePR1})
	if err != nil {
		t.Fatal(err)
	}
	h.waitState(t, 4, nil)
	if tasks = h.lastTasks(t); len(tasks) != 0 {
		t.Fatalf("active resume = %+v", tasks)
	}
	resumed.Status = StatusEscalated
	resumed.Steps = []Step{{StageID: fixStageID, CostUSD: ptr(2.0), InputTokens: ptr(int64(10))}}
	if !h.w.Update(resumed, nil) {
		t.Fatal("escalation dropped")
	}
	h.waitState(t, 5, nil)
	if tasks = h.lastTasks(t); len(tasks) != 1 || tasks[0].CycleID != cycle || tasks[0].Status != TaskEscalated || tasks[0].Escalations != 1 {
		t.Fatalf("escalated = %+v", tasks)
	}
	merged := h.clock.Advance(time.Minute)
	if !h.w.SettleCycle(cycle, DeliveryEvidence{Kind: DeliveryMerged, PRURL: cyclePR1, HeadSHA: "fixed", At: merged}) {
		t.Fatal("settlement dropped")
	}
	h.waitState(t, 6, nil)
	tasks = h.lastTasks(t)
	if len(tasks) != 1 {
		t.Fatalf("after merge = %+v", tasks)
	}
	got := tasks[0]
	if got.CycleID != cycle || got.Status != TaskSucceeded || got.Reason != DeliveryMerged || !got.StartedAt.Equal(start) || !got.EndedAt.Equal(merged) ||
		got.Escalations != 1 || !reflect.DeepEqual(got.ChangeSize, &r.ChangeSizes[1]) || got.Usage.CostUSD.Total == nil || *got.Usage.CostUSD.Total != 3 ||
		got.Usage.InputTokens.Total == nil || *got.Usage.InputTokens.Total != 30 {
		t.Fatalf("merged = %+v", got)
	}
	ops := h.ops()
	if !slices.Equal(ops[len(ops)-3:], []string{"tasks:written", "daily:written", "state:running"}) {
		t.Fatalf("order = %v", ops)
	}
}

func TestTaskRecordsHistory(t *testing.T) {
	s, _ := openTest(t)
	first := utcMidnight(t0).AddDate(0, 0, -89)
	old := first.AddDate(0, 0, -40)
	before := first.Add(-time.Nanosecond)
	runs := []RunSummary{
		{Kind: KindIssue, IssueNumber: 1, Status: StatusFailed, StartedAt: old, FinishedAt: &before},
		{Kind: KindIssue, IssueNumber: 2, Status: StatusInterrupted, StartedAt: old, FinishedAt: &before, Steps: []Step{{Role: "coding", InputTokens: ptr(int64(7))}}},
		{Kind: KindResume, IssueNumber: 2, Status: StatusSucceeded, Stage: StageCompleted, Summary: SummaryMerged, StartedAt: before, FinishedAt: &first},
		{Kind: KindResume, IssueNumber: 3, Status: StatusSucceeded, Summary: SummaryReady, PRURL: cyclePR1, StartedAt: t0},
		{Kind: KindIssue, IssueNumber: 4, Status: StatusInterrupted, SlotTransitions: []SlotTransition{{Time: t0}}, StartedAt: t0},
		{Kind: KindArchive, Status: StatusFailed, StartedAt: t0},
		{Kind: KindIssue, IssueNumber: 5, Status: StatusFailed, PRURL: cyclePR2, StartedAt: first, PRClosure: &DeliveryEvidence{Kind: DeliveryClosed, PRURL: cyclePR2, At: t0.Add(-time.Minute)}},
	}
	for _, r := range runs {
		writeDailyRun(t, s, r)
	}
	rec, err := s.Recover(t0)
	if err != nil {
		t.Fatal(err)
	}
	w, err := NewWriter(s, rec, WriterOptions{Now: func() time.Time { return t0 }, RecentLimit: 2})
	if err != nil {
		t.Fatal(err)
	}
	closeWriter(t, w)
	f := mustReadTasks(t, s)
	if f.FirstRunAt == nil || !f.FirstRunAt.Equal(old) || len(f.Tasks) != 2 || len(w.Snapshot().Tasks.History) != 2 {
		t.Fatalf("history = %+v", f)
	}
	closed, legacy := f.Tasks[0], f.Tasks[1]
	if !closed.Listed || closed.IssueNumber != 5 || closed.Reason != DeliveryClosed || closed.Status != TaskFailed || !closed.EndedAt.Equal(t0.Add(-time.Minute)) {
		t.Fatalf("closed = %+v", closed)
	}
	if legacy.Listed || legacy.IssueNumber != 2 || legacy.Reason != DeliveryMerged || !legacy.Inferred || !legacy.StartedAt.Equal(old) || !legacy.EndedAt.Equal(first) ||
		legacy.Usage.CostUSD.Total != nil || legacy.Usage.InputTokens.Total == nil || *legacy.Usage.InputTokens.Total != 7 || len(legacy.Commands) != 1 ||
		legacy.Commands[0].CommandTime != nil || legacy.Commands[0].DurationMS != nil || legacy.ChangeSize != nil || legacy.FirstVerdict != "" {
		t.Fatalf("legacy = %+v", legacy)
	}
	if !mustReadDaily(t, s).TasksWritten {
		t.Fatal("stop did not confirm task records")
	}
}

func TestTaskRecordsMeasurements(t *testing.T) {
	s, _ := openTest(t)
	start := t0.Add(-time.Hour)
	ready := start.Add(time.Minute)
	measured := runner.CommandTime{TestsMS: 20, ChecksMS: 3, OtherMS: 40, TestCommands: 2, Partial: true}
	step := Step{ExecutionID: "fix", StageID: fixStageID, CommandTime: &measured, DurationMS: 100, Summary: "agent-private", LogFile: "log-private"}
	r := RunSummary{Kind: KindIssue, IssueNumber: 9, IssueTitle: "Ticket", Repository: "o/r", PRURL: cyclePR1, Status: StatusFailed, StartedAt: start, FinishedAt: &t0,
		Summary: "summary-private", ProgressNote: "progress-private",
		Steps:              []Step{step, step, {WorkerID: WorkerHost}, {StageID: StageIDConflictRepair, StartedAt: &t0, FinishedAt: &t0, CommandTime: &runner.CommandTime{}, CostUSD: ptr(0.0)}},
		DeliveryMilestones: []DeliveryMilestone{{Kind: MilestoneReady, Time: ready}},
		CIObservations:     []CIObservation{{Time: start, Conclusion: CIPassed}, {Time: ready, PRURL: cyclePR2, Conclusion: CIFailed}, {Time: ready, Conclusion: CIPending}, {Time: ready, Conclusion: CIFailed}, {Time: t0, Conclusion: CIPassed}},
		ReviewRounds:       []ReviewRound{{Round: 1, StartedAt: start, Verdict: ReviewVerdictRequestChanges, ReviewURL: "comment-private"}, {Round: 2, StartedAt: ready}},
		ChangeSizes:        []ChangeSize{{BaseSHA: "base", HeadSHA: "mine"}},
		Delivery:           &DeliveryEvidence{Kind: DeliveryMerged, At: t0, PRURL: cyclePR1, HeadSHA: "external"},
	}
	writeDailyRun(t, s, r)
	w := openDailyWriter(t, s, func() time.Time { return t0 }, nil)
	closeWriter(t, w)
	raw, err := os.ReadFile(s.TasksPath())
	if err != nil || strings.Contains(string(raw), "private") {
		t.Fatalf("unexpected task data or read failure: %v", err)
	}
	f := mustReadTasks(t, s)
	if len(f.Tasks) != 1 || !f.CommandTimeStartedAt.Equal(start) || !f.ChangeSizeStartedAt.Equal(start) {
		t.Fatalf("file = %+v", f)
	}
	got := f.Tasks[0]
	if got.Title != r.IssueTitle || got.PRURL != r.PRURL || got.Repository != r.Repository || !got.ConflictRepair || got.ChangeSize != nil ||
		got.ReviewRounds != 2 || got.FirstVerdict != ReviewVerdictRequestChanges || !slices.Equal(got.CIAfterReady, []string{CIPending, CIFailed, CIPassed}) ||
		!got.Usage.CostUSD.Partial() || *got.Usage.CostUSD.Total != 0 {
		t.Fatalf("record = %+v", got)
	}
	want := []TaskCommandStep{{fixStageID, ptr(int64(100)), &measured}, {StageIDConflictRepair, ptr(int64(0)), &runner.CommandTime{}}}
	if !reflect.DeepEqual(got.Commands, want) {
		t.Fatalf("commands = %+v", got.Commands)
	}
}

func TestTaskRecordsRetryAndStop(t *testing.T) {
	for _, retry := range []bool{false, true} {
		t.Run(fmt.Sprintf("retry=%v", retry), func(t *testing.T) {
			h := newHeartbeatWriter(t, 1)
			h.waitState(t, 1, nil)
			h.be.set(func(f *fakeBackend) { f.failTasks = errors.New("tasks disk full") })
			h.clock.Advance(time.Minute)
			_, err := h.w.Begin(RunSummary{Kind: KindIssue, IssueNumber: 1, Status: StatusFailed})
			if err != nil {
				t.Fatal(err)
			}
			h.waitState(t, 2, nil)
			if h.ws.matching("tasks disk full") != 1 {
				t.Fatal("missing failure warning")
			}
			if retry {
				h.be.set(func(f *fakeBackend) { f.failTasks = nil })
				h.ticker.tick(t, h.clock.Advance(time.Second))
				h.waitState(t, 3, nil)
				if tasks := h.lastTasks(t); len(tasks) != 1 || tasks[0].IssueNumber != 1 {
					t.Fatalf("retried tasks = %+v", tasks)
				}
			}
			closeWriter(t, h.w)
			daily := h.be.daily
			if len(daily) != 3 || !daily[0].TasksWritten || daily[1].TasksWritten || daily[2].TasksWritten != retry {
				t.Fatalf("daily confirmations = %+v", daily)
			}
			ops := h.ops()
			want := []string{"tasks:written", "daily:written", "state:running", "summary:failed", "tasks:failed", "daily:written", "state:running"}
			if retry {
				want = append(want, "tasks:written", "state:running", "ticker:stop")
			} else {
				want = append(want, "ticker:stop", "tasks:failed")
			}
			want = append(want, "daily:written", "state:stopped")
			if !slices.Equal(ops, want) {
				t.Fatalf("operations = %v, want %v", ops, want)
			}
		})
	}
}

func TestTaskRecordsExpiryAndUnchangedWrites(t *testing.T) {
	h := newHeartbeatWriter(t, 1)
	h.waitState(t, 1, nil)
	at := utcMidnight(t0).AddDate(0, 0, -89)
	_, err := h.w.Begin(RunSummary{Kind: KindIssue, IssueNumber: 1, StartedAt: at, FinishedAt: &at, Status: StatusFailed})
	if err != nil {
		t.Fatal(err)
	}
	h.waitState(t, 2, nil)
	for i, d := range []time.Duration{time.Minute, 24 * time.Hour, time.Minute} {
		h.ticker.tick(t, h.clock.Advance(d))
		h.waitState(t, 3+i, nil)
	}
	closeWriter(t, h.w)
	if len(h.be.tasks) != 3 || len(h.lastTasks(t)) != 0 {
		t.Fatalf("expiry operations = %v", h.ops())
	}
}

func TestTaskRecordsVersionsAndDamage(t *testing.T) {
	for _, contents := range []string{`{"schema_version":1,`, `{"schema_version":0,"tasks":[]}`, `{"schema_version":2,"tasks":{}}`} {
		t.Run(contents, func(t *testing.T) {
			s, _ := openTest(t)
			if err := os.WriteFile(s.TasksPath(), []byte(contents), FilePerm); err != nil {
				t.Fatal(err)
			}
			_, err := ReadTasks(s.TasksPath())
			if err == nil {
				t.Fatal("accepted invalid file")
			}
			newer := errors.Is(err, ErrNewerTasksFile)
			if newer != strings.Contains(contents, `":2`) {
				t.Fatalf("version check = %v", err)
			}
			w := openDailyWriter(t, s, func() time.Time { return t0 }, nil)
			closeWriter(t, w)
			if mustReadDaily(t, s).TasksWritten == newer {
				t.Fatal("wrong write confirmation")
			}
			if newer {
				data, err := os.ReadFile(s.TasksPath())
				if err != nil || string(data) != contents {
					t.Fatalf("newer file changed: %v", err)
				}
			} else {
				mustReadTasks(t, s)
			}
		})
	}
}

func TestTaskRecordsConcurrentReader(t *testing.T) {
	s, _ := openTest(t)
	restart := func() { closeWriter(t, openDailyWriter(t, s, func() time.Time { return t0 }, nil)) }
	restart()
	old, err := openResumeFile(s.TasksPath())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = old.Close() }()
	writeDailyRun(t, s, RunSummary{Kind: KindIssue, IssueNumber: 1, StartedAt: t0, Status: StatusFailed})
	restart()
	if len(mustReadTasks(t, s).Tasks) != 1 {
		t.Fatal("replacement missing")
	}
	data, err := io.ReadAll(old)
	if err != nil {
		t.Fatal(err)
	}
	if f, err := DecodeTasks(data); err != nil || len(f.Tasks) != 0 {
		t.Fatalf("original = %+v, %v", f, err)
	}
}

func BenchmarkTaskRecords(b *testing.B) {
	s, err := Open(b.TempDir(), "o", "r")
	if err != nil {
		b.Fatal(err)
	}
	w := &Writer{st: s, be: s, runs: map[string]*runState{}, startedAt: t0, opts: WriterOptions{RecentLimit: DefaultRecentLimit}}
	for i := 0; i < 500; i++ {
		id := fmt.Sprintf("run-%d", i)
		r := finishedRun(id, "cycle-"+id, 1, -time.Duration(i+1)*time.Minute, StatusSucceeded, SummaryMerged)
		r.IssueNumber, r.Stage, r.PRURL = i+1, StageCompleted, fmt.Sprintf("https://github.com/o/r/pull/%d", i+1)
		r.Steps = []Step{{StageID: implementationStageID, CostUSD: ptr(1.0), CommandTime: &runner.CommandTime{TestsMS: 100}}, {StageID: reviewStageID, Round: 1}, {StageID: fixStageID, Round: 1}}
		r.ReviewRounds = []ReviewRound{{Round: 1, StartedAt: r.StartedAt, Verdict: ReviewVerdictRequestChanges}}
		w.runs[id] = &runState{sum: r}
	}
	w.cycles = newCycleIndex("o/r", nil)
	w.rebuildRuns(t0)
	if err := w.flushTasks(t0); err != nil {
		b.Fatal(err)
	}
	b.Run("unchanged", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if err := w.flushTasks(t0); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("rebuild-and-write", func(b *testing.B) {
		b.ReportAllocs()
		b.ReportMetric(float64(len(w.taskRecords.previous)), "bytes/file")
		for i := 0; i < b.N; i++ {
			w.taskRecords.history[0].Title = fmt.Sprint(i)
			w.taskRecords.dirty = true
			if err := w.flushTasks(t0); err != nil {
				b.Fatal(err)
			}
		}
	})
}

func TestTaskRecordsFailureOnlyAtStop(t *testing.T) {
	h := newHeartbeatWriter(t, 1)
	h.waitState(t, 1, nil)
	end := utcMidnight(t0).AddDate(0, 0, -89)
	if _, err := h.w.Begin(RunSummary{Kind: KindIssue, IssueNumber: 9, StartedAt: end, FinishedAt: &end, Status: StatusFailed}); err != nil {
		t.Fatal(err)
	}
	h.waitState(t, 2, nil)
	h.be.set(func(f *fakeBackend) { f.failTasks = errors.New("failed on stop") })
	h.clock.Advance(24 * time.Hour)
	closeWriter(t, h.w)
	daily := h.be.daily
	ops := h.ops()
	if len(daily) != 2 || !daily[0].TasksWritten || daily[1].TasksWritten ||
		!slices.Equal(ops[len(ops)-3:], []string{"tasks:failed", "daily:written", "state:stopped"}) {
		t.Fatalf("last write = %v, daily = %+v", ops, daily)
	}
}

func TestTaskRecordsRetryIncludesNewWork(t *testing.T) {
	h := newHeartbeatWriter(t, 1)
	h.waitState(t, 1, nil)
	h.be.set(func(f *fakeBackend) { f.failTasks = errors.New("failed") })
	for i := 1; i <= 2; i++ {
		if _, err := h.w.Begin(RunSummary{Kind: KindIssue, IssueNumber: i, Status: StatusFailed}); err != nil {
			t.Fatal(err)
		}
		h.waitState(t, i+1, nil)
	}
	h.be.set(func(f *fakeBackend) { f.failTasks = nil })
	h.ticker.tick(t, h.clock.Advance(time.Minute))
	h.waitState(t, 4, nil)
	closeWriter(t, h.w)
	if tasks := h.lastTasks(t); len(tasks) != 2 || !h.be.daily[1].TasksWritten {
		t.Fatalf("retried tasks = %+v", tasks)
	}
}

func TestTestDataRecordingStart(t *testing.T) {
	s, _ := openTest(t)
	legacy := t0.Add(-time.Hour)
	writeDailyRun(t, s, RunSummary{Kind: KindIssue, IssueNumber: 1, Status: StatusFailed, StartedAt: legacy, FinishedAt: &t0, ChangeSizes: []ChangeSize{{HeadSHA: "legacy"}}})
	writeLegacy := func() {
		data, err := encodeTasks(TasksFile{SchemaVersion: 1, ChangeSizeStartedAt: legacy, Tasks: []TaskRecord{}})
		if err != nil {
			t.Fatal(err)
		}
		if err := s.writeTaskData(data); err != nil {
			t.Fatal(err)
		}
	}
	restart := func(at, want time.Time) {
		w := openDailyWriter(t, s, func() time.Time { return at }, nil)
		closeWriter(t, w)
		f := mustReadTasks(t, s)
		if !f.ChangeSizeStartedAt.Equal(legacy) || f.TestDataStartedAt == nil || !f.TestDataStartedAt.Equal(want) {
			t.Fatalf("at %v, starts = %v, %v, want %v, %v", at, f.ChangeSizeStartedAt, f.TestDataStartedAt, legacy, want)
		}
	}
	writeLegacy()
	restart(t0, t0)
	next := t0.Add(time.Hour)
	writeDailyRun(t, s, RunSummary{Kind: KindIssue, IssueNumber: 2, Status: StatusFailed, StartedAt: t0, FinishedAt: &next, ChangeSizes: []ChangeSize{{HeadSHA: "new", TestData: &LineCounts{}}}})
	restart(next, t0)
	writeLegacy()
	back := next.Add(time.Hour)
	restart(back, back)
	restart(back.Add(time.Hour), back)
}

func TestChangeSizeTestDataEncoding(t *testing.T) {
	for _, counts := range []*LineCounts{nil, {}, {Added: 12, Deleted: 2}} {
		size := &ChangeSize{TestData: counts}
		data, err := encodeTasks(TasksFile{SchemaVersion: 1, Tasks: []TaskRecord{{CycleID: "cycle", Status: TaskSucceeded, EndedAt: t0, ChangeSize: size}}})
		if err != nil || strings.Contains(string(data), `"test_data":`) != (counts != nil) {
			t.Fatalf("encoding = %s, %v", data, err)
		}
		f, err := DecodeTasks(data)
		if err != nil || !reflect.DeepEqual(f.Tasks[0].ChangeSize, size) {
			t.Fatalf("decoded = %+v, %v", f, err)
		}
	}
}
