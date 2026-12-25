package dashboard

import (
	"testing"
	"time"

	"dumb-factory/internal/store"
)

func TestStatusExposesSlotAndWaitingProjections(t *testing.T) {
	waiting := cycleRun("waiting", "cycle-waiting", 1, t0, store.StatusRunning)
	waiting.Stage, waiting.PRURL, waiting.IssueTitle = store.StageWaitingMerge, taskPR, "Waiting issue"
	waiting.StageTransitions = []store.StageTransition{
		{Time: t0, Stage: store.StagePreparingWorktree, Outcome: store.StatusRunning},
		{Time: t0.Add(time.Minute), Stage: store.StageCoding, StageID: "implementation", Attempt: 1, Outcome: store.StatusRunning},
		{Time: t0.Add(5 * time.Minute), Stage: store.StageWaitingMerge, StageID: store.StageIDMergeWait, Attempt: 1, Outcome: store.StatusRunning},
	}
	waiting.DeliveryMilestones = []store.DeliveryMilestone{
		{Kind: store.MilestonePublished, Time: t0.Add(4 * time.Minute), PRURL: taskPR},
		{Kind: store.MilestoneReady, Time: t0.Add(5 * time.Minute), PRURL: taskPR},
	}
	waiting.SlotTransitions = []store.SlotTransition{{Time: t0, Slot: 1}, {Time: t0.Add(5 * time.Minute), Slot: 0}}

	active := cycleRun("active", "cycle-active", 1, t0.Add(10*time.Minute), store.StatusRunning)
	active.Stage, active.Slot, active.IssueNumber, active.IssueTitle = store.StageCoding, 1, 8, "Active issue"
	active.Steps = nil
	started := t0.Add(11 * time.Minute)
	active.StageTransitions = []store.StageTransition{
		{Time: t0.Add(10 * time.Minute), Stage: store.StagePreparingWorktree, Outcome: store.StatusRunning},
		{Time: started, Stage: store.StageCoding, StageID: "implementation", Attempt: 1, Outcome: store.StatusRunning},
	}
	active.ActiveStep = &store.Step{StageID: "implementation", Attempt: 1, WorkerID: "coder", Provider: "claude", Model: "opus", StartedAt: &started, Status: store.StepStatusRunning}

	s := NewServer(ServerOptions{Repository: "o/r", Slots: 2})
	s.Publish(groupedSnapshot(t0.Add(time.Hour), []store.RunSummary{waiting, active}))
	st, _ := decodeStatus(t, s)

	if len(st.SlotCards) != 2 || st.SlotCards[1].Busy || st.SlotCards[1].Slot != 2 {
		t.Fatalf("slot cards = %+v", st.SlotCards)
	}
	card := st.SlotCards[0]
	if !card.Busy || card.CycleID != "cycle-active" || card.Title != "Active issue" || card.Model != "opus" || card.Rail == nil {
		t.Fatalf("busy card = %+v", card)
	}
	if card.Rail.Active != store.RailCode || len(card.Rail.Stages) != 6 {
		t.Errorf("busy card rail = %+v", card.Rail)
	}
	if len(st.WaitingPRs) != 1 || st.WaitingPRs[0].CycleID != "cycle-waiting" || st.WaitingPRs[0].Rail.Active != store.RailMerge {
		t.Fatalf("waiting PRs = %+v", st.WaitingPRs)
	}
	if len(st.Tasks.Waiting) != 1 || st.Tasks.Waiting[0].Rail.Active != store.RailMerge || st.Tasks.Waiting[0].Title != "Waiting issue" {
		t.Errorf("waiting task = %+v", st.Tasks.Waiting)
	}
	if ready, ok := st.Tasks.Waiting[0].Rail.Stage(store.RailReady); !ok || ready.State != store.RailDone {
		t.Errorf("ready stage = %+v %v", ready, ok)
	}
}

func TestStatusProjectionsAreEmptyListsWithoutData(t *testing.T) {
	s := NewServer(ServerOptions{Slots: 1})
	_, raw := decodeStatus(t, s)
	if string(raw["waiting_prs"]) != "[]" {
		t.Errorf("waiting_prs = %s, want an empty list", raw["waiting_prs"])
	}
	if string(raw["slot_cards"]) != `[{"slot":1,"busy":false}]` {
		t.Errorf("slot_cards = %s, want one free slot", raw["slot_cards"])
	}
}
