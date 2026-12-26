package store

import (
	"slices"
	"testing"
	"time"
)

func finishedRun(id, cycle string, seq int, at time.Duration, status Status, summary string) RunSummary {
	started := t0.Add(at)
	finished := started.Add(time.Minute)
	return RunSummary{RunID: id, CycleID: cycle, RunSequence: seq, Kind: KindIssue, IssueNumber: 1,
		Status: status, Stage: StageFailed, Summary: summary, StartedAt: started, UpdatedAt: finished, FinishedAt: &finished}
}

func outcomeOf(t *testing.T, outcomes []CycleOutcome, id string) CycleOutcome {
	t.Helper()
	for _, c := range outcomes {
		if c.CycleID == id {
			return c
		}
	}
	t.Fatalf("cycle %q missing from %+v", id, outcomes)
	return CycleOutcome{}
}

func TestReduceCycleVerifiedMergeStaysSucceeded(t *testing.T) {
	escalated := finishedRun("r1", "c", 1, 0, StatusEscalated, "escalated to a human")
	resumed := finishedRun("r2", "c", 2, time.Hour, StatusSucceeded, SummaryMerged)
	resumed.Stage = StageCompleted
	mergedAt := t0.Add(90 * time.Minute)
	resumed.Delivery = &DeliveryEvidence{Kind: DeliveryMerged, At: mergedAt, PRURL: cyclePR1}
	stale := finishedRun("r3", "c", 3, 2*time.Hour, StatusFailed, "failed")
	repeat := finishedRun("r4", "c", 4, 3*time.Hour, StatusSucceeded, SummaryMerged)
	repeat.Stage = StageCompleted
	repeat.Delivery = &DeliveryEvidence{Kind: DeliveryMerged, At: t0.Add(4 * time.Hour), PRURL: cyclePR1}

	for _, runs := range [][]RunSummary{
		{escalated},
		{escalated, resumed},
		{escalated, resumed, stale},
		{escalated, resumed, stale, repeat},
	} {
		got := outcomeOf(t, ReduceCycles(runs, nil, t0), "c")
		want := TaskSucceeded
		switch len(runs) {
		case 1:
			want = TaskEscalated
		}
		if got.Status != want {
			t.Errorf("%d runs: status = %s, want %s", len(runs), got.Status, want)
		}
		if want == TaskSucceeded && (!got.EffectiveAt.Equal(mergedAt) || got.Reason != DeliveryMerged || got.Inferred) {
			t.Errorf("%d runs: success = %+v, want merged at %s", len(runs), got, mergedAt)
		}
		if got.Runs.Total != len(runs) {
			t.Errorf("%d runs: physical runs = %d", len(runs), got.Runs.Total)
		}
	}
}

func TestReduceCycleIntermediateSuccessKeepsWaiting(t *testing.T) {
	run := finishedRun("r1", "c", 1, 0, StatusEscalated, "escalated")
	ready := finishedRun("r2", "c", 2, time.Hour, StatusSucceeded, SummaryReady)
	ready.Stage = StageCompleted
	repair := finishedRun("r3", "c", 3, 2*time.Hour, StatusSucceeded, SummaryConflictRepaired)
	repair.Stage = StageCompleted
	later := finishedRun("r4", "c", 4, 3*time.Hour, StatusFailed, "failed")

	for _, tc := range []struct {
		runs []RunSummary
		want TaskStatus
	}{
		{[]RunSummary{run, ready}, TaskWaiting},
		{[]RunSummary{run, ready, repair}, TaskWaiting},
		{[]RunSummary{run, ready, repair, later}, TaskFailed},
	} {
		if got := outcomeOf(t, ReduceCycles(tc.runs, nil, t0), "c"); got.Status != tc.want || got.Reason != "" {
			t.Errorf("%d runs: outcome = %s/%q, want %s", len(tc.runs), got.Status, got.Reason, tc.want)
		}
	}
}

func TestReduceCycleNoWorkArchive(t *testing.T) {
	failed := finishedRun("a1", "c", 1, 0, StatusFailed, "archive failed")
	failed.Kind, failed.IssueNumber, failed.MilestoneNumber = KindArchive, 0, 4
	confirmed := t0.Add(time.Hour)
	failed.Delivery = &DeliveryEvidence{Kind: DeliveryNoWork, At: confirmed}
	got := outcomeOf(t, ReduceCycles([]RunSummary{failed}, nil, t0), "c")
	if got.Status != TaskSucceeded || got.Reason != DeliveryNoWork || !got.EffectiveAt.Equal(confirmed) || got.PRURL != "" {
		t.Errorf("no-work archive = %+v, want succeeded with no-work reason and no PR", got)
	}
	if got.Runs.Failed != 1 || got.Kind != KindArchive || got.MilestoneNumber != 4 {
		t.Errorf("physical archive outcome = %+v, want the failed run retained", got)
	}

	issue := finishedRun("i1", "d", 1, 0, StatusFailed, "failed")
	issue.Delivery = &DeliveryEvidence{Kind: DeliveryNoWork, At: confirmed}
	if got := outcomeOf(t, ReduceCycles([]RunSummary{issue}, nil, t0), "d"); got.Status != TaskFailed {
		t.Errorf("issue with no-work evidence = %s, want failed", got.Status)
	}
}

func TestReduceCycleMergeOutranksNoWork(t *testing.T) {
	noWork := finishedRun("a1", "c", 1, 0, StatusFailed, "archive failed")
	noWork.Kind = KindArchive
	noWork.Delivery = &DeliveryEvidence{Kind: DeliveryNoWork, At: t0.Add(2 * time.Hour)}
	merged := finishedRun("a2", "c", 2, time.Hour, StatusSucceeded, SummaryArchiveMerged)
	merged.Kind, merged.Stage = KindArchive, StageCompleted
	merged.Delivery = &DeliveryEvidence{Kind: DeliveryMerged, At: t0.Add(3 * time.Hour), PRURL: cyclePR2}
	got := outcomeOf(t, ReduceCycles([]RunSummary{merged, noWork}, nil, t0), "c")
	if got.Reason != DeliveryMerged || got.PRURL != cyclePR2 || !got.EffectiveAt.Equal(t0.Add(3*time.Hour)) {
		t.Errorf("outcome = %+v, want the verified merge to win", got)
	}
}

func TestReduceCycleLegacyInference(t *testing.T) {
	merged := finishedRun("m", "", 0, 0, StatusSucceeded, SummaryMerged)
	merged.Stage, merged.IssueNumber = StageCompleted, 1
	waiting := finishedRun("w", "", 0, time.Hour, StatusInterrupted, "")
	waiting.IssueNumber, waiting.Stage = 2, StageWaitingMerge
	waiting.SlotTransitions = []SlotTransition{{Time: t0, Slot: 1}, {Time: t0.Add(time.Hour), Slot: 0}}
	generic := finishedRun("g", "", 0, 2*time.Hour, StatusSucceeded, "")
	generic.Stage, generic.IssueNumber = StageCompleted, 3
	cycles := map[string]string{"m": "cycle-m", "w": "cycle-w", "g": "cycle-g"}
	outcomes := ReduceCycles([]RunSummary{merged, waiting, generic}, func(id string) string { return cycles[id] }, t0)
	for id, want := range map[string]TaskStatus{"cycle-m": TaskSucceeded, "cycle-w": TaskWaiting, "cycle-g": TaskUnknown} {
		got := outcomeOf(t, outcomes, id)
		if got.Status != want || !got.Inferred {
			t.Errorf("%s = %s inferred=%v, want %s inferred", id, got.Status, got.Inferred, want)
		}
	}
	if got := outcomeOf(t, outcomes, "cycle-m"); got.Reason != DeliveryMerged || !got.EffectiveAt.Equal(*merged.FinishedAt) {
		t.Errorf("legacy merge = %+v, want merged at its finish", got)
	}
}

func TestReduceCycleMissingTargetsStaySeparate(t *testing.T) {
	a := finishedRun("x1", "", 0, 0, StatusFailed, "archive failed")
	b := finishedRun("x2", "", 0, time.Hour, StatusFailed, "archive failed")
	a.Kind, b.Kind = "", ""
	outcomes := ReduceCycles([]RunSummary{a, b}, func(string) string { return "" }, t0)
	if len(outcomes) != 2 {
		t.Fatalf("outcomes = %+v, want two isolated groups", outcomes)
	}
	for _, c := range outcomes {
		if len(c.RunIDs) != 1 || c.CycleID != cycleIDPrefix+c.RunIDs[0] || !c.Inferred || c.Status != TaskFailed {
			t.Errorf("isolated group = %+v", c)
		}
	}
}

func TestReduceCycleUsesLatestRevisionAndCountsExecutionsOnce(t *testing.T) {
	first := finishedRun("r1", "c", 1, 0, StatusSucceeded, SummaryReady)
	first.Steps = []Step{{StageID: "implementation", Attempt: 1, OccurrenceID: "c/implementation/round-0", ExecutionID: "r1/implementation/1", CostUSD: ptr(1.0), InputTokens: ptr(int64(100)), Status: "error"}}
	second := finishedRun("r2", "c", 2, time.Hour, StatusRunning, "")
	second.Revision = 1
	second.FinishedAt = nil
	final := second
	final.Revision = 2
	final.Status = StatusSucceeded
	final.Summary, final.Stage = SummaryMerged, StageCompleted
	final.Delivery = &DeliveryEvidence{Kind: DeliveryMerged, At: t0.Add(2 * time.Hour)}
	final.Steps = []Step{{StageID: "implementation", Attempt: 1, OccurrenceID: "c/implementation/round-0", ExecutionID: "r2/implementation/1", CostUSD: ptr(2.0), Status: "success"}}
	got := outcomeOf(t, ReduceCycles([]RunSummary{first, final, second, final}, nil, t0), "c")
	if got.Status != TaskSucceeded || got.Runs.Total != 2 || got.Runs.Running != 0 {
		t.Fatalf("outcome = %+v, want one success over two runs", got)
	}
	if got.Executions != 2 || got.Occurrences != 1 || got.Usage.CostUSD.Total == nil || *got.Usage.CostUSD.Total != 3 {
		t.Errorf("usage = %d executions, %d occurrences, cost %+v; want $3 over two executions of one occurrence", got.Executions, got.Occurrences, got.Usage.CostUSD)
	}
	if in := got.Usage.InputTokens; in.Total == nil || *in.Total != 100 || in.Measured != 1 || in.Eligible != 2 {
		t.Errorf("input tokens = %+v, want 100 measured on one of two executions", in)
	}
	if !slices.Equal(got.RunIDs, []string{"r1", "r2"}) {
		t.Errorf("run ids = %v", got.RunIDs)
	}
}

func TestReduceCycleOrdersBySequenceThenStart(t *testing.T) {
	early := finishedRun("z", "c", 1, time.Hour, StatusFailed, "failed")
	late := finishedRun("a", "c", 2, 0, StatusEscalated, "escalated")
	if got := outcomeOf(t, ReduceCycles([]RunSummary{late, early}, nil, t0), "c"); got.Status != TaskEscalated {
		t.Errorf("sequenced status = %s, want the higher sequence to win", got.Status)
	}
	late.RunSequence = 0
	if got := outcomeOf(t, ReduceCycles([]RunSummary{late, early}, nil, t0), "c"); got.Status != TaskFailed {
		t.Errorf("unsequenced status = %s, want the later start to win", got.Status)
	}
	tie := finishedRun("b", "c", 0, time.Hour, StatusEscalated, "escalated")
	if got := outcomeOf(t, ReduceCycles([]RunSummary{tie, early}, nil, t0), "c"); got.Status != TaskFailed {
		t.Errorf("tied status = %s, want the higher run id to win", got.Status)
	}
}

func TestSummarizeTasksUsesLatestEffectiveUTCDate(t *testing.T) {
	zone := time.FixedZone("UTC+3", 3*60*60)
	start := time.Date(2026, 12, 24, 23, 50, 0, 0, time.UTC)
	run := RunSummary{RunID: "r1", CycleID: "c", RunSequence: 1, Kind: KindIssue, Status: StatusFailed,
		StartedAt: start, UpdatedAt: start.Add(5 * time.Minute)}
	run.FinishedAt = ptr(start.Add(5 * time.Minute))
	run.Steps = []Step{{StageID: "implementation", Attempt: 1, FinishedAt: ptr(start.Add(5 * time.Minute)), CostUSD: ptr(1.0)}}
	merged := RunSummary{RunID: "r2", CycleID: "c", RunSequence: 2, Kind: KindIssue, Status: StatusSucceeded,
		Stage: StageCompleted, Summary: SummaryMerged, StartedAt: start.Add(5 * time.Minute)}
	merged.Delivery = &DeliveryEvidence{Kind: DeliveryMerged, At: time.Date(2026, 12, 25, 2, 30, 0, 0, zone)}
	other := RunSummary{RunID: "r3", CycleID: "d", RunSequence: 1, Kind: KindIssue, Status: StatusFailed,
		StartedAt: start, UpdatedAt: start, FinishedAt: ptr(time.Date(2026, 12, 25, 1, 0, 0, 0, zone))}

	sum := SummarizeTasks(ReduceCycles([]RunSummary{run, merged, other}, nil, t0), 0)
	want := []DayTasks{
		{Day: "2026-12-24", Tasks: TaskCounts{Total: 2, Succeeded: 1, Failed: 1}},
	}
	if !slices.Equal(sum.ByDay, want) {
		t.Errorf("by day = %+v, want %+v", sum.ByDay, want)
	}
	if sum.Counts != (TaskCounts{Total: 2, Succeeded: 1, Failed: 1}) {
		t.Errorf("counts = %+v", sum.Counts)
	}

	merged.Delivery.At = time.Date(2026, 12, 25, 3, 0, 0, 0, zone)
	sum = SummarizeTasks(ReduceCycles([]RunSummary{run, merged, other}, nil, t0), 0)
	want = []DayTasks{
		{Day: "2026-12-24", Tasks: TaskCounts{Total: 1, Failed: 1}},
		{Day: "2026-12-25", Tasks: TaskCounts{Total: 1, Succeeded: 1}},
	}
	if !slices.Equal(sum.ByDay, want) {
		t.Errorf("by day after midnight UTC = %+v, want %+v", sum.ByDay, want)
	}
	if got := Aggregate([]RunSummary{run, merged, other}, t0).ByDay; len(got) != 1 || got[0].Day != "2026-12-24" {
		t.Errorf("usage days = %+v, want usage on the execution date", got)
	}
}

func TestSummarizeTasksLimitsHistoryAfterCounting(t *testing.T) {
	var runs []RunSummary
	for i := 0; i < 5; i++ {
		id := string(rune('a' + i))
		runs = append(runs, finishedRun(id, "cycle-"+id, 1, time.Duration(i)*time.Hour, StatusFailed, "failed"))
	}
	active := RunSummary{RunID: "f", CycleID: "cycle-f", RunSequence: 1, Kind: KindIssue, Status: StatusRunning, StartedAt: t0.Add(9 * time.Hour)}
	tie := finishedRun("g", "cycle-0", 1, 4*time.Hour, StatusFailed, "failed")
	runs = append(runs, active, tie)

	sum := SummarizeTasks(ReduceCycles(runs, nil, t0), 3)
	if sum.Counts.Total != 7 || sum.Counts.Failed != 6 || sum.Counts.Running != 1 {
		t.Errorf("counts = %+v, want every cycle before limits", sum.Counts)
	}
	var ids []string
	for _, c := range sum.History {
		ids = append(ids, c.CycleID)
	}
	if want := []string{"cycle-0", "cycle-e", "cycle-d"}; !slices.Equal(ids, want) {
		t.Errorf("history = %v, want %v", ids, want)
	}
}

func TestCloneTaskSummaryIsIndependent(t *testing.T) {
	orig := SummarizeTasks(ReduceCycles([]RunSummary{finishedRun("a", "c", 1, 0, StatusFailed, "failed")}, nil, t0), 0)
	cp := cloneTaskSummary(orig)
	cp.History[0].RunIDs[0] = "mutated"
	cp.ByDay[0].Day = "mutated"
	if orig.History[0].RunIDs[0] != "a" || orig.ByDay[0].Day == "mutated" {
		t.Errorf("clone shares state: %+v", orig)
	}
}
