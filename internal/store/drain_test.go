package store

import (
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

type drainReports struct {
	mu   sync.Mutex
	list []DrainReport
}

func (d *drainReports) add(r DrainReport) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.list = append(d.list, r)
}

func (d *drainReports) wait(t *testing.T, n int) []DrainReport {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		d.mu.Lock()
		got := slices.Clone(d.list)
		d.mu.Unlock()
		if len(got) >= n {
			return got
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for drain report #%d; have %+v", n, got)
		}
		time.Sleep(time.Millisecond)
	}
}

func slotRuns(slots []SlotState) []string {
	var out []string
	for _, s := range slots {
		out = append(out, s.Describe())
	}
	return out
}

func TestDrainingStatusFromRunningToStopped(t *testing.T) {
	reports := &drainReports{}
	h := newHeartbeatWriterWith(t, 3, reports.add)
	h.waitState(t, 1, nil)
	first, err := h.w.Begin(RunSummary{Kind: KindIssue, IssueNumber: 7, Slot: 1, Stage: StageCoding})
	if err != nil {
		t.Fatal(err)
	}
	second, err := h.w.Begin(RunSummary{Kind: KindIssue, IssueNumber: 8, Slot: 2, Stage: StageReviewing})
	if err != nil {
		t.Fatal(err)
	}
	h.waitState(t, 2, func(s FactoryState) bool { return s.BusySlots == 2 && s.Status == ProcessRunning })

	signal := h.clock.Advance(time.Second)
	if !h.w.Drain() {
		t.Fatal("drain request refused")
	}
	st := h.waitState(t, 3, func(s FactoryState) bool { return s.Status == ProcessDraining })
	if st.DrainingSince == nil || !st.DrainingSince.Equal(signal) || st.BusySlots != 2 || !st.HeartbeatAt.Equal(signal) {
		t.Fatalf("draining state = %+v", st)
	}
	snap := waitFor(t, h.w, "draining snapshot", func(s *Snapshot) bool { return s.Status == ProcessDraining })
	if snap.DrainingSince == nil || !snap.DrainingSince.Equal(signal) || len(snap.Active) != 2 {
		t.Fatalf("draining snapshot = %+v", snap)
	}
	started := reports.wait(t, 1)[0]
	if !started.Started || !started.Since.Equal(signal) || len(started.Finished) != 0 ||
		!slices.Equal(slotRuns(started.Remaining), []string{"slot 1: issue #7 stage coding", "slot 2: issue #8 stage reviewing"}) {
		t.Fatalf("drain start report = %+v", started)
	}

	h.clock.Advance(time.Second)
	if !h.w.Drain() {
		t.Fatal("repeated drain request refused")
	}
	waitDequeued(t, h.w)
	for i := 1; i <= 90; i++ {
		before := len(h.states())
		at := h.clock.Advance(DefaultHeartbeatInterval)
		h.ticker.tick(t, at)
		hb := h.waitState(t, before+1, nil)
		if hb.Status != ProcessDraining || !hb.HeartbeatAt.Equal(at) || hb.DrainingSince == nil || !hb.DrainingSince.Equal(signal) || hb.BusySlots != 2 {
			t.Fatalf("heartbeat %d during the drain = %+v", i, hb)
		}
	}
	if got := reports.wait(t, 1); len(got) != 1 {
		t.Fatalf("repeated drain or heartbeats reported again: %+v", got)
	}

	done := h.clock.Advance(time.Second)
	first.Status, first.Stage, first.FinishedAt = StatusSucceeded, StageCompleted, &done
	h.w.Update(first, &Event{Type: EventStage, Stage: StageCompleted, Status: StatusSucceeded})
	st = h.waitState(t, 1, func(s FactoryState) bool { return s.BusySlots == 1 })
	if st.Status != ProcessDraining || !st.DrainingSince.Equal(signal) || st.SlotActivity[0].Busy || st.SlotActivity[1].RunID != second.RunID {
		t.Fatalf("state after one slot finished = %+v", st)
	}
	finished := reports.wait(t, 2)[1]
	if finished.Started || !slices.Equal(slotRuns(finished.Finished), []string{"slot 1: issue #7 stage coding"}) ||
		!slices.Equal(slotRuns(finished.Remaining), []string{"slot 2: issue #8 stage reviewing"}) {
		t.Fatalf("slot finished report = %+v", finished)
	}
	if got, _ := h.be.summary(first.RunID); got.Status != StatusSucceeded {
		t.Errorf("finished run lost its own outcome: %+v", got)
	}

	stopped := h.clock.Advance(time.Second)
	second.Status, second.FinishedAt = StatusInterrupted, &stopped
	second.FailureCause, second.FailureStage = ShutdownAttribution(&second)
	h.w.Update(second, &Event{Type: EventStage, Stage: StageReviewing, Status: StatusInterrupted})
	closeWriter(t, h.w)

	final := h.states()[len(h.states())-1]
	if final.Status != ProcessStopped || final.BusySlots != 0 || final.DrainingSince == nil || !final.DrainingSince.Equal(signal) {
		t.Fatalf("final state = %+v", final)
	}
	last := h.lastSnapshot()
	if last == nil || last.Status != ProcessStopped || len(last.Active) != 0 || len(last.Recent) != 2 {
		t.Fatalf("final snapshot = %+v", last)
	}
	outcomes := map[int]Status{}
	for _, r := range last.Recent {
		outcomes[r.IssueNumber] = r.Status
	}
	if outcomes[7] != StatusSucceeded || outcomes[8] != StatusInterrupted {
		t.Errorf("final outcomes = %v", outcomes)
	}
	if got, _ := h.be.summary(second.RunID); got.FailureCause != RetryCauseShutdown || got.FailureStage != StageReviewing {
		t.Errorf("stopped run cause = %q at %q", got.FailureCause, got.FailureStage)
	}
	ops := strings.Join(h.ops(), ",")
	drainAt := strings.Index(ops, "state:draining")
	if drainAt < 0 || strings.Contains(ops[drainAt:], "state:running") || !strings.HasSuffix(ops, "state:stopped") {
		t.Errorf("state sequence = %s", ops)
	}
}

func TestDrainAfterCloseIsRefused(t *testing.T) {
	h := newHeartbeatWriter(t, 1)
	h.waitState(t, 1, nil)
	closeWriter(t, h.w)
	if h.w.Drain() {
		t.Fatal("closed writer accepted a drain")
	}
	if st, _ := h.w.State(); st.Status != ProcessStopped || st.DrainingSince != nil {
		t.Errorf("state = %+v", st)
	}
}

func TestStoppedRunCausesDiffer(t *testing.T) {
	r := RunSummary{Stage: StageCoding, Steps: []Step{{WorkerID: "coder", Status: StepStatusError}}}
	failed, _ := FailureAttribution(&r, StatusFailed)
	crashed, _ := FailureAttribution(&r, StatusInterrupted)
	stopped, stage := ShutdownAttribution(&r)
	if failed != RetryCauseWorkerFailure || crashed != RetryCauseInterruption || stopped != RetryCauseShutdown || stage != StageCoding {
		t.Errorf("causes failure %q crash %q shutdown %q at %q", failed, crashed, stopped, stage)
	}
	done := RunSummary{Stage: StageCompleted}
	if _, stage := ShutdownAttribution(&done); stage != "" {
		t.Errorf("terminal stage kept: %q", stage)
	}
}
