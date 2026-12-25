package store

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

const (
	privateSummary  = "PRIVATE-SUMMARY-5d1e"
	privateProgress = "PRIVATE-PROGRESS-77ab"
	privateSession  = "PRIVATE-SESSION-c03f"
	privateTurn     = "PRIVATE-TURN-91aa"
	privateDigest   = "PRIVATE-DIGEST-4e20"
)

func privateRun(id string, seq, start, end int, status Status, steps ...Step) RunSummary {
	r := cycleRun(id, seq, start, end, status, deliveryPR, steps...)
	r.Summary, r.ProgressNote, r.Branch = privateSummary, privateProgress, "feat/issue-1"
	for i := range r.Steps {
		r.Steps[i].Summary = privateSummary
		r.Steps[i].LogFile = "/logs/" + id + "-" + r.Steps[i].StageID + ".log"
		r.Steps[i].Provider, r.Steps[i].Model, r.Steps[i].Role = "claude", "opus", "coder"
		r.Steps[i].ACP = &ACPAttempt{SessionID: privateSession, TurnID: privateTurn, SkillDigest: privateDigest, PromptBytes: 900}
	}
	return r
}

func TestReduceCycleListsOrderedSafeAttempts(t *testing.T) {
	failed := privateRun("r1", 1, 0, 10, StatusFailed, costStep("implementation", 1, 0, 9, 0.25))
	failed.FailureCause, failed.FailureStage = RetryCauseWorkerFailure, StageCoding
	failed.Steps[0].ExecutionID = "c/implementation/exec-1"
	unknownCost := workerStep("implementation", 12, 20)
	unknownCost.Attempt, unknownCost.RetryCause = 2, RetryCauseWorkerFailure
	host := workerStep("publish", 20, 21)
	host.Attempt, host.WorkerID = 1, WorkerHost
	retried := privateRun("r2", 2, 11, 30, StatusSucceeded, unknownCost, host)
	retried.RetryCause, retried.RetryStage = RetryCauseWorkerFailure, StageCoding
	retried.Steps = append(retried.Steps, failed.Steps[0])

	c := outcomeOf(t, ReduceCycles([]RunSummary{retried, failed}, nil, at(30)), "c")
	if len(c.Attempts) != 2 || c.Attempts[0].RunID != "r1" || c.Attempts[1].RunID != "r2" {
		t.Fatalf("attempts = %+v, want r1 then r2", c.Attempts)
	}
	first, second := c.Attempts[0], c.Attempts[1]
	if first.Sequence != 1 || first.Status != StatusFailed || first.FailureCause != RetryCauseWorkerFailure || first.PRURL != deliveryPR {
		t.Errorf("first attempt = %+v", first)
	}
	if second.RetryCause != RetryCauseWorkerFailure || second.FinishedAt == nil || !second.FinishedAt.Equal(at(30)) {
		t.Errorf("second attempt = %+v", second)
	}
	if len(first.Steps) != 1 || len(second.Steps) != 2 || first.Steps[0].ExecutionID != "c/implementation/exec-1" {
		t.Fatalf("steps = %d and %d, want the repeated execution listed once", len(first.Steps), len(second.Steps))
	}
	step := second.Steps[0]
	if step.ExecutionID != "r2/implementation/2" || step.Attempt != 2 || step.Provider != "claude" || step.Model != "opus" ||
		step.LogFile != "/logs/r2-implementation.log" || step.RetryCause != RetryCauseWorkerFailure || step.StartedAt == nil {
		t.Errorf("step = %+v", step)
	}
	if step.Usage.CostUSD.Total != nil || step.Usage.CostUSD.Eligible != 1 {
		t.Errorf("unknown cost = %+v, want unmeasured", step.Usage.CostUSD)
	}
	if host := second.Steps[1].Usage; host.CostUSD.Eligible != 0 || host.Steps != 1 {
		t.Errorf("host step usage = %+v, want ineligible", host)
	}
	checkMetric(t, "first run cost", first.Usage.CostUSD, ptr(0.25), 1, 1)
	checkMetric(t, "second run cost", second.Usage.CostUSD, nil, 0, 1)
	reconcile(t, "attempt usage", c.Usage, first.Usage, second.Usage)

	data := jsonString(t, c)
	for _, secret := range []string{privateSummary, privateProgress, privateSession, privateTurn, privateDigest, `"acp"`, `"prompt_bytes"`} {
		if strings.Contains(data, secret) {
			t.Errorf("grouped outcome leaks %s: %s", secret, data)
		}
	}
	for _, want := range []string{`"attempts":[{"run_id":"r1"`, `"log_file":"/logs/r1-implementation.log"`, `"branch":"feat/issue-1"`} {
		if !strings.Contains(data, want) {
			t.Errorf("grouped outcome missing %s: %s", want, data)
		}
	}
}

func TestReduceCycleKeepsAttemptsForLegacyRunsWithoutSteps(t *testing.T) {
	c := outcomeOf(t, ReduceCycles([]RunSummary{finishedRun("legacy", "", 0, 0, StatusFailed, "failed")}, nil, t0), cycleIDPrefix+"legacy")
	if len(c.Attempts) != 1 || c.Attempts[0].Steps == nil || len(c.Attempts[0].Steps) != 0 {
		t.Fatalf("attempts = %+v, want one run without invented steps", c.Attempts)
	}
	if data := jsonString(t, c.Attempts[0]); !strings.Contains(data, `"steps":[]`) {
		t.Errorf("legacy attempt = %s, want an empty step list", data)
	}
}

func TestSummarizeTasksGroupsManyRetriesBeforeLimit(t *testing.T) {
	var runs []RunSummary
	for i := 0; i < 51; i++ {
		r := finishedRun(fmt.Sprintf("retry-%02d", i), "cycle-retry", i+1, time.Duration(i)*time.Minute, StatusFailed, "failed")
		r.Steps = []Step{costStep("implementation", 1, i, i+1, 0.01)}
		runs = append(runs, r)
	}
	for i := 0; i < 49; i++ {
		runs = append(runs, finishedRun(fmt.Sprintf("other-%02d", i), fmt.Sprintf("cycle-%02d", i), 1, time.Duration(60+i)*time.Minute, StatusFailed, "failed"))
	}
	sum := SummarizeTasks(ReduceCycles(runs, nil, at(200)), 50)
	if len(sum.History) != 50 || sum.Counts.Total != 50 {
		t.Fatalf("history = %d, counts = %+v; want all 50 tasks", len(sum.History), sum.Counts)
	}
	for _, c := range sum.History {
		want := 1
		if c.CycleID == "cycle-retry" {
			want = 51
		}
		if len(c.Attempts) != want || c.Runs.Total != want {
			t.Errorf("%s attempts = %d, runs = %d; want %d", c.CycleID, len(c.Attempts), c.Runs.Total, want)
		}
	}
}

func TestSummarizeTasksKeepsWaitingWorkOutsideHistory(t *testing.T) {
	released := RunSummary{RunID: "released", CycleID: "cycle-released", RunSequence: 1, Kind: KindIssue, IssueNumber: 2,
		Status: StatusRunning, Stage: StageWaitingMerge, PRURL: deliveryPR, StartedAt: at(0), UpdatedAt: at(5),
		SlotTransitions: []SlotTransition{{Time: at(1), Slot: 1}, {Time: at(5), Slot: 0}},
		Steps:           []Step{costStep("implementation", 1, 1, 4, 0.5)}}
	ready := finishedRun("ready", "cycle-ready", 1, 0, StatusSucceeded, SummaryReady)
	ready.Stage = StageWaitingMerge
	running := RunSummary{RunID: "running", CycleID: "cycle-running", RunSequence: 1, Kind: KindIssue, IssueNumber: 3,
		Status: StatusRunning, Stage: StageCoding, StartedAt: at(2), UpdatedAt: at(3)}
	runs := []RunSummary{released, ready, running}
	for i := 0; i < 3; i++ {
		runs = append(runs, finishedRun(fmt.Sprintf("done-%d", i), fmt.Sprintf("cycle-done-%d", i), 1, time.Duration(10+i)*time.Hour, StatusFailed, "failed"))
	}

	sum := SummarizeTasks(ReduceCycles(runs, nil, at(30)), 2)
	if sum.Counts.Waiting != 2 || sum.Counts.Running != 1 || sum.Counts.Total != 6 {
		t.Errorf("counts = %+v", sum.Counts)
	}
	ids := func(cycles []CycleOutcome) string {
		var out []string
		for _, c := range cycles {
			out = append(out, c.CycleID)
		}
		return strings.Join(out, ",")
	}
	if got := ids(sum.Waiting); got != "cycle-ready,cycle-released" {
		t.Errorf("waiting = %s", got)
	}
	if got := ids(sum.Active); got != "cycle-running" {
		t.Errorf("active = %s", got)
	}
	if got := ids(sum.History); got != "cycle-done-2,cycle-done-1" {
		t.Errorf("history = %s, want finished cycles only", got)
	}
	w := sum.Waiting[1]
	checkMetric(t, "waiting cost", w.Usage.CostUSD, ptr(0.5), 1, 1)
	if len(w.Attempts) != 1 || w.Attempts[0].Status != StatusRunning || len(w.Attempts[0].Steps) != 1 {
		t.Errorf("waiting attempts = %+v", w.Attempts)
	}
}

func TestCloneTaskSummaryCopiesAttempts(t *testing.T) {
	run := cycleRun("a", 1, 0, 5, StatusFailed, deliveryPR, costStep("implementation", 1, 0, 4, 0.5))
	run.Steps[0].NumTurns = ptr(3)
	orig := SummarizeTasks(ReduceCycles([]RunSummary{run}, nil, at(5)), 0)
	cp := cloneTaskSummary(orig)
	a := &cp.History[0].Attempts[0]
	a.RunID = "mutated"
	*a.FinishedAt = t0
	*a.Usage.CostUSD.Total = 99
	*a.Steps[0].StartedAt = t0.Add(time.Hour)
	*a.Steps[0].NumTurns = 99
	*a.Steps[0].Usage.CostUSD.Total = 99
	*cp.History[0].Usage.CostUSD.Total = 99
	*cp.Usage.CostUSD.Total = 99

	o := orig.History[0]
	got := o.Attempts[0]
	if got.RunID != "a" || !got.FinishedAt.Equal(at(5)) || *got.Usage.CostUSD.Total != 0.5 ||
		!got.Steps[0].StartedAt.Equal(at(0)) || *got.Steps[0].NumTurns != 3 || *got.Steps[0].Usage.CostUSD.Total != 0.5 {
		t.Errorf("clone shares attempts: %+v", got)
	}
	if *o.Usage.CostUSD.Total != 0.5 || *orig.Usage.CostUSD.Total != 0.5 {
		t.Errorf("clone shares usage totals")
	}
}

func TestBuildStateLinksSlotsAndWaitingToCycles(t *testing.T) {
	snap := &Snapshot{
		Active:  []RunSummary{{RunID: "a", CycleID: "cycle-a", Slot: 1, StartedAt: t0}},
		Waiting: []RunSummary{{RunID: "w", CycleID: "cycle-w", IssueNumber: 4, PRURL: deliveryPR, SlotTransitions: []SlotTransition{{Time: t0, Slot: 0}}}},
	}
	st := buildState(FactoryState{Slots: 1}, snap, nil)
	if st.SlotActivity[0].CycleID != "cycle-a" || len(st.Waiting) != 1 || st.Waiting[0].CycleID != "cycle-w" {
		t.Errorf("state = %+v, want cycle links", st)
	}
	legacy := buildState(FactoryState{Slots: 1}, &Snapshot{Active: []RunSummary{{RunID: "l", Slot: 1}}}, nil)
	if data := jsonString(t, legacy); strings.Contains(data, "cycle_id") {
		t.Errorf("legacy slot state = %s, want no empty cycle link", data)
	}
}
