package delivery

import (
	"time"

	"dumb-factory/internal/github"
	"dumb-factory/internal/store"
)

type mergeWaitInterval struct {
	started   time.Time
	firstStep int
	attempt   int
	slot      int
}

func (tr *runTrace) beginMergeWaitLocked(now time.Time) *mergeWaitInterval {
	tr.mergeWait = &mergeWaitInterval{
		started: now, firstStep: len(tr.sum.Steps),
		attempt: tr.sum.NextAttempt(stageIDMergeWait), slot: tr.sum.CurrentSlot(),
	}
	return tr.mergeWait
}

func (tr *runTrace) waitMerge() func(outcome string) {
	if tr == nil {
		return func(string) {}
	}
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if tr.finished || tr.sum.SlotReleased() {
		return func(string) {}
	}
	if tr.mergeWait == nil {
		wait := tr.beginMergeWaitLocked(tr.t.w.Now())
		tr.setStage(store.StageWaitingMerge, store.Event{StageID: stageIDMergeWait, WorkerID: workerHost, Attempt: wait.attempt}, "")
	}
	wait := tr.mergeWait
	return func(outcome string) {
		tr.mu.Lock()
		defer tr.mu.Unlock()
		if tr.finished {
			return
		}
		now := tr.t.w.Now()
		if tr.mergeWait == wait {
			tr.endMergeWaitLocked(now, outcome)
		}
		tr.deliveryOutcomeLocked(now, outcome)
	}
}

func (tr *runTrace) endMergeWaitLocked(end time.Time, outcome string) {
	wait := tr.mergeWait
	if wait == nil {
		return
	}
	tr.mergeWait = nil
	var busy int64
	for _, step := range tr.sum.Steps[wait.firstStep:] {
		busy += step.DurationMS + step.WaitMS
	}
	tr.appendStepLocked(store.Step{
		Slot: wait.slot, BlueprintID: tr.blueprint, StageID: stageIDMergeWait,
		WorkerID: workerHost, Attempt: wait.attempt, Role: string(store.StageWaitingMerge),
		StartedAt: &wait.started, FinishedAt: &end,
		DurationMS: max(end.Sub(wait.started).Milliseconds()-busy, 0), Status: outcome,
	})
}

func (tr *runTrace) releaseSlot() {
	if tr == nil {
		return
	}
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if tr.finished || tr.sum.CurrentSlot() <= 0 || tr.sum.PRURL == "" || tr.blueprint != store.BlueprintIssue {
		return
	}
	tr.moveMergeWaitLocked(0, "released", store.EventSlotReleased)
}

func (tr *runTrace) holdSlot(slot int) {
	if tr == nil {
		return
	}
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if tr.finished || tr.sum.CurrentSlot() == slot && tr.mergeWait != nil {
		return
	}
	tr.moveMergeWaitLocked(slot, "assigned", store.EventSlotAssigned)
}

func (tr *runTrace) waitInSlot(slot int) {
	if slot > 0 {
		tr.holdSlot(slot)
		return
	}
	tr.releaseSlot()
}

func (tr *runTrace) moveMergeWaitLocked(slot int, outcome, event string) {
	now := tr.t.w.Now()
	tr.endMergeWaitLocked(now, outcome)
	tr.transitionLocked(now, store.StageTransition{Stage: store.StageWaitingMerge, StageID: stageIDMergeWait,
		Attempt: tr.sum.NextAttempt(stageIDMergeWait), Reason: store.ReasonReady})
	tr.recordSlotLocked(now, slot, store.StageWaitingMerge, event)
	tr.beginMergeWaitLocked(now)
}

func (tr *runTrace) assignRepairSlot(slot int) {
	tr.assignRepairSlotFor(slot, "")
}

func (tr *runTrace) assignRepairSlotFor(slot int, reason string) {
	if tr == nil || slot <= 0 {
		return
	}
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if tr.finished || !tr.sum.SlotReleased() && (tr.sum.CurrentSlot() != slot || tr.mergeWait == nil) {
		return
	}
	now := tr.t.w.Now()
	tr.endMergeWaitLocked(now, "repair")
	tr.transitionLocked(now, store.StageTransition{Stage: store.StageFixing, Reason: reason})
	tr.recordSlotLocked(now, slot, store.StageFixing, store.EventRepairAssigned)
}

func (tr *runTrace) recordSlotLocked(now time.Time, slot int, stage store.Stage, event string) {
	tr.provider = ""
	tr.sum.Stage = stage
	tr.sum.ProgressNote, tr.sum.CurrentTurn = "", 0
	tr.sum.SlotTransitions = append(tr.sum.SlotTransitions, store.SlotTransition{Time: now, Slot: slot})
	tr.send(&store.Event{Time: now, Type: event, Stage: stage, Status: tr.sum.Status, BlueprintID: tr.blueprint})
}

func (t *Telemetry) beginRecovered(claim github.PRIssueClaim) *runTrace {
	if t == nil {
		return nil
	}
	now := t.w.Now()
	tr := t.begin(store.BlueprintIssue, store.RunSummary{
		Kind: store.KindIssue, IssueNumber: claim.IssueNumber, PRURL: claim.PRURL, Branch: claim.HeadRef,
		Stage: store.StageWaitingMerge, StartedAt: now, SlotTransitions: []store.SlotTransition{{Time: now}},
	})
	if tr != nil {
		tr.mu.Lock()
		tr.beginMergeWaitLocked(now)
		tr.phaseLocked(now, store.ReadyObserved, claim.HeadSHA)
		tr.milestoneLocked(now, store.MilestoneReady, claim.PRURL, claim.HeadSHA)
		tr.mu.Unlock()
	}
	return tr
}

func (tr *runTrace) repairStarted(slot int, prURL, head, reason string) {
	kind := store.RepairCI
	if reason == store.RetryCauseConflict {
		kind = store.RepairConflict
	}
	tr.phaseMilestone(store.MilestoneRepairStarted, prURL, head, kind)
	tr.assignRepairSlotFor(slot, reason)
}

func (tr *runTrace) readyAgain(prURL, head string, slot int) {
	tr.phaseMilestone(store.MilestoneReady, prURL, head, store.ReadyConfirmed)
	tr.waitInSlot(slot)
}
