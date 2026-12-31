package delivery

import (
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
)

func TestWaitingRunUsesRepairSlotAndCountsIntervalsOnce(t *testing.T) {
	var nanos atomic.Int64
	clock := func() time.Time { return time.Unix(0, nanos.Load()).UTC() }
	env := startTeleEnv(t, 2, clock)
	tr := env.tele.beginIssue(1, &github.Issue{Number: 10})
	tr.releaseSlot()
	if tr.sum.SlotReleased() {
		t.Fatal("released unpublished run")
	}
	tr.published("https://github.com/o/r/pull/42", "work/issue-10")
	tokens := int64(7)
	out := stepOutcome{status: "success", metrics: runner.Metrics{InputTokens: &tokens}}
	step := tr.startStep(stepImplement, "claude", "", 0, nil)
	nanos.Add(int64(time.Second))
	tr.finishStep(step, out)
	tr.finishStep(step, out)
	inline := tr.waitMerge()
	nanos.Add(int64(2 * time.Second))
	tr.releaseSlot()
	tr.releaseSlot()
	inline("stale")
	tr.assignRepairSlot(0)
	if slots := env.tele.affectedBy("claude").Slots; len(slots) != 0 {
		t.Fatalf("released slot still using provider: %v", slots)
	}
	other := env.tele.beginIssue(1, &github.Issue{Number: 12})
	var waiting *store.Snapshot
	waitFor(t, "slot reused during background wait", func() bool {
		waiting = env.w.Snapshot()
		return len(waiting.Waiting) == 1 && len(waiting.Active) == 1 && waiting.Active[0].RunID == other.sum.RunID
	})
	nanos.Add(int64(3 * time.Second))
	tr.assignRepairSlot(2)
	tr.assignRepairSlot(1)
	repair := tr.startStep(stepConflict, "claude", "", 0, nil)
	if slots := env.tele.affectedBy("claude").Slots; !slices.Equal(slots, []int{2}) {
		t.Fatalf("repair provider slots = %v", slots)
	}
	waitFor(t, "repair in slot 2", func() bool {
		st, ok := env.w.State()
		return ok && st.BusySlots == 2 && st.SlotActivity[1].RunID == tr.sum.RunID
	})
	nanos.Add(int64(4 * time.Second))
	tr.finishStep(repair, out)
	tr.releaseSlot()
	nanos.Add(int64(5 * time.Second))
	tr.finishIssue(ResultMerged)
	tr.assignRepairSlot(1)
	tr.finishIssue(ResultFailed)
	other.finishIssue(ResultFailed)

	runs := env.runs()
	r := runForIssue(t, runs, 10)
	if r.RunID != tr.sum.RunID || r.Status != store.StatusSucceeded || r.Slot != 1 || r.DurationMS != 15000 || len(r.SlotTransitions) != 3 {
		t.Fatalf("completed run = %+v", r)
	}
	var durations []int64
	var slots []int
	for _, s := range r.Steps {
		durations = append(durations, s.DurationMS)
		slots = append(slots, s.Slot)
	}
	if !slices.Equal(durations, []int64{1000, 2000, 3000, 4000, 5000}) || !slices.Equal(slots, []int{1, 1, 0, 2, 0}) {
		t.Fatalf("step durations = %v, slots = %v", durations, slots)
	}
	w := waiting.Waiting[0]
	if w.RunID != r.RunID || w.PRURL != r.PRURL || w.CurrentSlot() != 0 || len(w.SlotTransitions) != 1 || len(w.Steps) != 2 || waiting.Aggregates.Runs.Running != 2 {
		t.Fatalf("snapshot from first handoff = %+v", waiting)
	}
	for _, agg := range []store.Aggregates{store.Aggregate(runs, time.Now()), env.w.Snapshot().Aggregates} {
		if agg.Runs.Total != 2 || agg.Runs.Succeeded != 1 || agg.Usage.DurationMS != 15000 || agg.Usage.InputTokens.Total == nil || *agg.Usage.InputTokens.Total != 14 || agg.Usage.InputTokens.Eligible != 2 {
			t.Fatalf("aggregates = %+v", agg)
		}
	}
	log, err := env.store().ReadEvents(r.RunID)
	if err != nil {
		t.Fatal(err)
	}
	var transitions []int
	var stepSlots []int
	var terminal int
	for _, e := range log.Events {
		switch e.Type {
		case store.EventSlotReleased, store.EventRepairAssigned:
			transitions = append(transitions, e.Slot)
		case store.EventStep:
			stepSlots = append(stepSlots, e.Slot)
		}
		if e.Status != store.StatusRunning {
			terminal++
		}
	}
	if !slices.Equal(transitions, []int{0, 2, 0}) || !slices.Equal(slots, stepSlots) || terminal != 1 {
		t.Fatalf("logged transitions = %v, step slots = %v, terminal events = %d", transitions, stepSlots, terminal)
	}
}

func TestRecoveredRunWaitsAndIsRepairedInItsSlot(t *testing.T) {
	env := startTeleEnv(t, 2, nil)
	tr := env.tele.beginRecovered(github.PRIssueClaim{IssueNumber: 7, PRURL: testPRURL, HeadRef: "feat/issue-7"})
	p := &PendingReadyPR{trace: tr}
	shown := func(what string, slot int, stage store.Stage) {
		t.Helper()
		waitFor(t, what, func() bool {
			s := env.w.Snapshot()
			if slot == 0 {
				return len(s.Active) == 0 && len(s.Waiting) == 1
			}
			return len(s.Waiting) == 0 && len(s.Active) == 1 && s.Active[0].CurrentSlot() == slot && s.Active[0].Stage == stage
		})
	}
	shown("recovered run in the background", 0, "")
	p.Assign(0)
	p.Assign(2)
	p.Assign(2)
	shown("wait in slot 2", 2, store.StageWaitingMerge)
	tr.assignRepairSlot(1)
	shown("wait in slot 2 after a repair of another slot", 2, store.StageWaitingMerge)
	tr.assignRepairSlot(2)
	shown("repair in slot 2", 2, store.StageFixing)
	tr.readyAgain(testPRURL, publishedSHA(1), p.slot)
	shown("wait in slot 2 after the repair", 2, store.StageWaitingMerge)
	p.Assign(0)
	shown("wait in the background", 0, "")
	tr.finishIssue(ResultMerged)

	r := runForIssue(t, env.runs(), 7)
	var slots []int
	for _, step := range r.Steps {
		slots = append(slots, step.Slot)
	}
	log, err := env.store().ReadEvents(r.RunID)
	if err != nil {
		t.Fatal(err)
	}
	var events []string
	for _, e := range log.Events {
		switch e.Type {
		case store.EventSlotAssigned, store.EventRepairAssigned, store.EventSlotReleased:
			events = append(events, e.Type)
		}
	}
	want := []string{store.EventSlotAssigned, store.EventRepairAssigned, store.EventSlotAssigned, store.EventSlotReleased}
	if r.Status != store.StatusSucceeded || !slices.Equal(slots, []int{0, 2, 2, 0}) || !slices.Equal(events, want) {
		t.Fatalf("status = %s, step slots = %v, events = %v", r.Status, slots, events)
	}
}

func TestContinuousResumeHandoffKeepsOutcomeSeparateFromClosure(t *testing.T) {
	p := reserveResumeFixture(t, newAuthEnv(t, atReview(t)))
	root := t.TempDir()
	st, err := store.Open(root, "o", "r")
	if err != nil {
		t.Fatal(err)
	}
	priorTokens := int64(11)
	priorCommands := runner.CommandTime{TestsMS: 1200, ChecksMS: 400, OtherMS: 50, TestCommands: 2, Partial: true}
	prior, err := st.StartRun(store.RunSummary{
		Kind: store.KindIssue, IssueNumber: p.Issue.Number, Slot: 2, PRURL: p.PRURL,
		Stage: store.StageWaitingMerge, Steps: []store.Step{{Role: "coding", InputTokens: &priorTokens, CommandTime: &priorCommands}},
	}, time.Now().Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	env := startTeleEnvAt(t, root, 1, nil)
	req := store.ResumeRequest{ID: "test-request", PR: p.auth.target.PR, ObservedSHA: p.auth.target.Head}
	tr, accepted := env.tele.beginResume(req, p, 1, false)
	result := ResumeResult{Target: p.auth.target, Action: ResumeActionPromote, Round: 1}
	tokens := int64(3)
	tr.finishStep(tr.startStep(stepReview, "claude", "", 1, nil), stepOutcome{status: "success", metrics: runner.Metrics{InputTokens: &tokens, CommandTime: &runner.CommandTime{}}})
	tr.resumeOutcome(accepted, result, "ready", true)
	tr.releaseSlot()
	tr.resumeOutcome(accepted, result, "ready", true)
	other := env.tele.beginIssue(1, &github.Issue{Number: 12})
	tr.finishIssue(ResultFailed)
	tr.resumeOutcome(accepted, result, "ready", true)
	tr.finishIssue(ResultMerged)
	other.finishIssue(ResultMerged)
	runs := env.runs()
	r, err := st.ReadSummary(tr.sum.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 3 || r.RunID == prior.RunID || r.Kind != store.KindResume || r.PRURL != p.PRURL || r.Status != store.StatusFailed || len(r.Steps) != 2 || r.Steps[1].StageID != stageIDMergeWait {
		t.Fatalf("runs after closure = %+v", runs)
	}
	if got := r.Steps[0].CommandTime; got == nil || *got != (runner.CommandTime{}) || r.Steps[1].CommandTime != nil {
		t.Fatalf("resumed steps should distinguish measured zero from unknown: %+v", r.Steps)
	}
	recovered, err := st.ReadSummary(prior.RunID)
	if err != nil || recovered.Status != store.StatusInterrupted || len(recovered.Steps) != 1 {
		t.Fatalf("recovered run = %+v, error = %v", recovered, err)
	}
	if got := recovered.Steps[0].CommandTime; got == nil || *got != priorCommands {
		t.Fatalf("recovered command time = %+v, want %+v", got, priorCommands)
	}
	agg := env.w.Snapshot().Aggregates
	if agg.Runs.Interrupted != 1 || agg.Runs.Failed != 1 || agg.Runs.Succeeded != 1 || agg.Usage.InputTokens.Total == nil || *agg.Usage.InputTokens.Total != priorTokens+tokens {
		t.Fatalf("resume aggregates = %+v", agg)
	}
	ready := accepted
	ready.Step, ready.Round, ready.Reason = string(result.Action), result.Round, "ready"
	wantResumeEvents(t, env.store(), r.RunID, []store.ResumeEvent{accepted, ready})
}
