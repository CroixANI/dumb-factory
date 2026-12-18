package main

import (
	"context"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"dumb-factory/internal/factory"
	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
)

// TestRepairRunTerminalStatus checks the terminal record of a conflict repair
// run started by idle reconciliation: only a repair that left the PR to its
// monitor succeeds, escalations and hand-offs escalate, a closed PR or an
// error fails and a shutdown interrupts the run.
func TestRepairRunTerminalStatus(t *testing.T) {
	cases := []struct {
		name     string
		issue    int
		canceled bool
		action   conflictAction
		err      error
		status   store.Status
		stage    store.Stage
	}{
		{"repaired before shutdown", 11, true, conflictAction{head: "abc"}, nil, store.StatusSucceeded, store.StageCompleted},
		{"merged", 12, false, conflictAction{stop: true, outcome: monitorMerged}, nil, store.StatusSucceeded, store.StageCompleted},
		{"unsafe escalation", 13, false, conflictAction{stop: true, outcome: monitorEscalated, escalate: conflictUnsafe}, nil, store.StatusEscalated, store.StageEscalated},
		{"review hand-off", 14, false, conflictAction{stop: true, outcome: monitorHandoff}, nil, store.StatusEscalated, store.StageEscalated},
		{"closed", 15, false, conflictAction{stop: true, outcome: monitorClosed}, nil, store.StatusFailed, store.StageFailed},
		{"error before shutdown", 16, true, conflictAction{}, errRepairSkipped, store.StatusFailed, store.StageFailed},
		{"shutdown error", 17, false, conflictAction{}, context.Canceled, store.StatusInterrupted, store.StageCoding},
		{"shutdown without outcome", 18, true, conflictAction{}, nil, store.StatusInterrupted, store.StageCoding},
		{"canceled outcome", 19, false, conflictAction{stop: true, outcome: monitorCanceled}, nil, store.StatusInterrupted, store.StageCoding},
	}
	env := startTeleEnv(t, 2, nil)
	for _, tc := range cases {
		snap := runner.PRSnapshot{URL: "https://github.com/o/r/pull/9", HeadRefName: "feat/issue-" + strconv.Itoa(tc.issue) + "-x"}
		tr := env.tele.beginRepair(snap)
		if tr == nil {
			t.Fatalf("%s: repair run not started", tc.name)
		}
		tr.stage(store.StageCoding)
		tr.finishRepair(tc.canceled, tc.action, tc.err)
	}
	runs := env.runs()
	for _, tc := range cases {
		r := runForIssue(t, runs, tc.issue)
		if r.Status != tc.status || r.Stage != tc.stage || r.FinishedAt == nil {
			t.Errorf("%s: status %s stage %s finished=%v, want %s %s", tc.name, r.Status, r.Stage, r.FinishedAt != nil, tc.status, tc.stage)
		}
		if r.Slot != 0 || r.Kind != store.KindIssue || r.BlueprintID != store.BlueprintIssue {
			t.Errorf("%s: run = slot %d kind %s blueprint %s", tc.name, r.Slot, r.Kind, r.BlueprintID)
		}
	}
}

// TestProviderTransitionListsOnlyWorkerSlots checks that archive and idle
// repair runs, which have no worker slot, are not reported as affected slots.
func TestProviderTransitionListsOnlyWorkerSlots(t *testing.T) {
	env := startTeleEnv(t, 2, nil)
	ctx := context.Background()
	coder := staticCoder{res: &runner.CoderResult{Status: "success"}}

	issueTr := env.tele.beginIssue(2, &github.Issue{Number: 3})
	archiveTr := env.tele.beginArchive(github.MilestoneInfo{Title: "release/1"}, []string{"c"})
	repairTr := env.tele.beginRepair(runner.PRSnapshot{URL: "https://github.com/o/r/pull/4", HeadRefName: "feat/issue-4-x"})
	for _, tr := range []*runTrace{issueTr, archiveTr, repairTr} {
		if _, err := tracedCoderRun(withTrace(ctx, tr), coder, roleImplementation, "claude", "p", "d"); err != nil {
			t.Fatal(err)
		}
	}
	if got := env.tele.slotsUsing("claude"); len(got) != 1 || got[0] != 2 {
		t.Errorf("slots using claude = %v, want [2]", got)
	}
	for _, tr := range []*runTrace{issueTr, archiveTr, repairTr} {
		tr.finish(store.StatusSucceeded, store.StageCompleted, "")
	}
}

// advancingCoder moves a test clock while it runs.
type advancingCoder struct {
	now *atomic.Int64
	d   time.Duration
}

func (c advancingCoder) Run(context.Context, string, string) (*runner.CoderResult, error) {
	c.now.Add(int64(c.d))
	return &runner.CoderResult{Status: "success"}, nil
}

// TestMergeWaitExcludesConflictRepairTime checks that a repair during a merge
// wait is recorded as its own step and its time is not counted as waiting.
func TestMergeWaitExcludesConflictRepairTime(t *testing.T) {
	start := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	var now atomic.Int64
	now.Store(start.UnixNano())
	clock := func() time.Time { return time.Unix(0, now.Load()).UTC() }
	env := startTeleEnv(t, 1, clock)

	tr := env.tele.beginIssue(1, &github.Issue{Number: 21})
	ctx := withTrace(context.Background(), tr)
	end := tr.waitMerge()
	now.Add(int64(10 * time.Minute))
	repair := advancingCoder{now: &now, d: 3 * time.Minute}
	if _, err := tracedCoderRun(ctx, repair, roleConflict, "claude", "p", "d"); err != nil {
		t.Fatal(err)
	}
	now.Add(int64(2 * time.Minute))
	end("merged")
	tr.finishIssue(factory.WorkMerged)

	run := runForIssue(t, env.runs(), 21)
	if len(run.Steps) != 2 {
		t.Fatalf("steps = %d, want the repair and the merge wait", len(run.Steps))
	}
	repairStep, wait := run.Steps[0], run.Steps[1]
	if repairStep.StageID != stageIDConflictRepair || repairStep.DurationMS != (3*time.Minute).Milliseconds() {
		t.Errorf("repair step = %s duration %d ms", stepSummary(repairStep), repairStep.DurationMS)
	}
	if wait.StageID != stageIDMergeWait || wait.DurationMS != (12*time.Minute).Milliseconds() {
		t.Errorf("merge wait = %s duration %d ms, want 12 minutes of the 15 elapsed", stepSummary(wait), wait.DurationMS)
	}
}

// TestImplementBehindActivePauseRecordsWait starts an implementation while
// another slot already paused the provider: the run reports the pause as its
// progress and the time until admission as wait time of its first attempt.
func TestImplementBehindActivePauseRecordsWait(t *testing.T) {
	env := startTeleEnv(t, 2, nil)
	start := time.Now().Truncate(time.Second)
	clock := &firingClock{now: start}
	pc := runner.NewPauseCoordinator(runner.PauseOptions{Clock: clock, Logger: discardLogger(), Observer: env.tele.observePause})
	gate := newProviderGate(pc, clock, false, "claude", discardLogger())
	reset := start.Add(time.Hour)
	pauseProvider(t, pc, reset)

	issue := github.Issue{Number: 31}
	tr := env.tele.beginIssue(2, &issue)
	ctx := withTrace(context.Background(), tr)
	w := &issueWorker{gate: gate, poll: 5 * time.Millisecond, tele: env.tele}
	done := make(chan error, 1)
	go func() {
		_, err := w.implement(ctx, discardLogger(), &issue, "p", t.TempDir(), staticCoder{res: &runner.CoderResult{Status: "success"}}, "claude")
		done <- err
	}()

	waitFor(t, "slot asleep behind the pause", func() bool { return clock.timerCount() == 1 })
	waitFor(t, "pause progress", func() bool {
		for _, r := range env.tele.w.Snapshot().Active {
			if r.IssueNumber == 31 && strings.Contains(r.ProgressNote, describePause("claude")) {
				return true
			}
		}
		return false
	})
	clock.advance(reset)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("implement: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("implementation did not resume after the pause")
	}
	tr.finishIssue(factory.WorkMerged)

	run := runForIssue(t, env.runs(), 31)
	if len(run.Steps) != 1 {
		t.Fatalf("steps = %d, want one invocation: %v", len(run.Steps), run.Steps)
	}
	checkStep(t, run.Steps[0], store.BlueprintIssue, stageIDImplementation, workerCoder, "coding", 1, 0, "success")
	if run.Steps[0].WaitMS != time.Hour.Milliseconds() {
		t.Errorf("wait = %d ms, want one hour", run.Steps[0].WaitMS)
	}
}

// TestSlotWaitingBehindPauseIsListed checks a slot that waits for an already
// paused provider before its first invocation: it counts as affected by the
// provider's later transitions, and its whole wait is recorded as wait time
// apart from execution.
func TestSlotWaitingBehindPauseIsListed(t *testing.T) {
	env := startTeleEnv(t, 2, nil)
	start := time.Now().Truncate(time.Second)
	clock := &firingClock{now: start}
	pc := runner.NewPauseCoordinator(runner.PauseOptions{Clock: clock, Logger: discardLogger(), Observer: env.tele.observePause})
	gate := newProviderGate(pc, clock, false, "claude", discardLogger())
	reset := start.Add(time.Hour)
	pauseProvider(t, pc, reset)

	tr := env.tele.beginIssue(2, &github.Issue{Number: 41})
	ctx := withTrace(context.Background(), tr)
	waited := make(chan error, 1)
	go func() { waited <- gate.waitAvailable(ctx, "claude") }()

	waitFor(t, "slot listed while it waits", func() bool {
		got := env.tele.slotsUsing("claude")
		return len(got) == 1 && got[0] == 2
	})
	waitFor(t, "slot asleep behind the pause", func() bool { return clock.timerCount() == 1 })
	clock.advance(reset)
	select {
	case err := <-waited:
		if err != nil {
			t.Fatalf("waitAvailable: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("wait did not end after the pause")
	}
	coder := staticCoder{res: &runner.CoderResult{Status: "success"}}
	if _, err := tracedCoderRun(ctx, coder, roleImplementation, "claude", "p", "d"); err != nil {
		t.Fatal(err)
	}
	tr.finishIssue(factory.WorkMerged)

	run := runForIssue(t, env.runs(), 41)
	if len(run.Steps) != 1 || run.Steps[0].WaitMS != time.Hour.Milliseconds() {
		t.Errorf("steps = %v, want one step waiting one hour", run.Steps)
	}
}
