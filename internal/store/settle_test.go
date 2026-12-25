package store

import (
	"testing"
	"time"
)

func unresolvedFor(w *Writer, cycleID string) (UnresolvedDelivery, bool) {
	for _, u := range w.UnresolvedDeliveries() {
		if u.CycleID == cycleID {
			return u, true
		}
	}
	return UnresolvedDelivery{}, false
}

func waitUnresolved(t *testing.T, w *Writer, cycleID string, want bool) {
	t.Helper()
	waitFor(t, w, "unresolved state of "+cycleID, func(*Snapshot) bool {
		_, ok := unresolvedFor(w, cycleID)
		return ok == want
	})
}

func countEvents(be *fakeBackend, runID, typ string) int {
	n := 0
	for _, got := range be.eventTypes(runID) {
		if got == typ {
			n++
		}
	}
	return n
}

func readyRun(t *testing.T, w *Writer, r RunSummary) RunSummary {
	t.Helper()
	r.PRURL = cyclePR1
	r, err := w.Begin(r)
	if err != nil {
		t.Fatal(err)
	}
	r.Status, r.Stage, r.Summary = StatusSucceeded, StageCompleted, SummaryReady
	w.Update(r, nil)
	waitOutcome(t, w, r.RunID, TaskWaiting)
	return r
}

func TestReduceCycleClosedWithoutMerge(t *testing.T) {
	ready := finishedRun("r1", "c", 1, 0, StatusSucceeded, SummaryReady)
	ready.Stage, ready.PRURL = StageCompleted, cyclePR1
	if got := outcomeOf(t, ReduceCycles([]RunSummary{ready}, nil, t0), "c"); got.Status != TaskWaiting {
		t.Fatalf("ready cycle = %s, want waiting", got.Status)
	}
	closedAt := t0.Add(5 * time.Hour)
	ready.PRClosure = &DeliveryEvidence{Kind: DeliveryClosed, At: closedAt, PRURL: cyclePR1}
	got := outcomeOf(t, ReduceCycles([]RunSummary{ready}, nil, t0), "c")
	if got.Status != TaskFailed || got.Reason != DeliveryClosed || !got.EffectiveAt.Equal(closedAt) || got.Runs.Succeeded != 1 {
		t.Errorf("closed cycle = %+v, want failure at closure with the physical run kept", got)
	}
	if u := UnresolvedDeliveries([]CycleOutcome{got}); len(u) != 0 {
		t.Errorf("closed cycle still unresolved: %+v", u)
	}

	after := finishedRun("r2", "c", 2, 6*time.Hour, StatusInterrupted, "")
	if got := outcomeOf(t, ReduceCycles([]RunSummary{ready, after}, nil, t0), "c"); got.Status != TaskInterrupted || got.Reason != "" {
		t.Errorf("work after closure = %s/%q, want the later run to decide", got.Status, got.Reason)
	}

	before := finishedRun("r0", "c", 0, -time.Hour, StatusEscalated, "escalated")
	before.RunSequence = 0
	ready.RunSequence = 0
	if got := outcomeOf(t, ReduceCycles([]RunSummary{before, ready}, nil, t0), "c"); got.Status != TaskFailed {
		t.Errorf("closure after the last run = %s, want failed", got.Status)
	}

	other := ready
	other.PRClosure = &DeliveryEvidence{Kind: DeliveryClosed, At: closedAt, PRURL: cyclePR2}
	if got := outcomeOf(t, ReduceCycles([]RunSummary{other}, nil, t0), "c"); got.Status != TaskWaiting {
		t.Errorf("closure of another PR = %s, want waiting", got.Status)
	}
}

func TestReduceCycleDefersNoWorkUntilPRChecked(t *testing.T) {
	bound := finishedRun("a1", "c", 1, 0, StatusInterrupted, "")
	bound.Kind, bound.IssueNumber, bound.MilestoneNumber, bound.PRURL = KindArchive, 0, 4, cyclePR1
	noWork := finishedRun("a2", "c", 2, time.Hour, StatusFailed, "archive failed")
	noWork.Kind, noWork.IssueNumber, noWork.MilestoneNumber = KindArchive, 0, 4
	noWork.Delivery = &DeliveryEvidence{Kind: DeliveryNoWork, At: t0.Add(2 * time.Hour)}

	got := outcomeOf(t, ReduceCycles([]RunSummary{bound, noWork}, nil, t0), "c")
	if got.Status != TaskFailed || got.Reason != "" {
		t.Errorf("unchecked PR = %s/%q, want no-work deferred", got.Status, got.Reason)
	}
	if u := UnresolvedDeliveries([]CycleOutcome{got}); len(u) != 1 || u[0].PRURL != cyclePR1 || u[0].Kind != KindArchive {
		t.Errorf("unresolved = %+v, want the bound archive PR", u)
	}

	closed := bound
	closed.PRClosure = &DeliveryEvidence{Kind: DeliveryClosed, At: t0.Add(30 * time.Minute), PRURL: cyclePR1}
	got = outcomeOf(t, ReduceCycles([]RunSummary{closed, noWork}, nil, t0), "c")
	if got.Status != TaskSucceeded || got.Reason != DeliveryNoWork || !got.EffectiveAt.Equal(t0.Add(2*time.Hour)) {
		t.Errorf("checked PR = %+v, want no-work success", got)
	}

	merged := bound
	mergedAt := t0.Add(45 * time.Minute)
	merged.Delivery = &DeliveryEvidence{Kind: DeliveryMerged, At: mergedAt, PRURL: cyclePR1}
	got = outcomeOf(t, ReduceCycles([]RunSummary{merged, noWork}, nil, t0), "c")
	if got.Status != TaskSucceeded || got.Reason != DeliveryMerged || !got.EffectiveAt.Equal(mergedAt) || got.PRURL != cyclePR1 {
		t.Errorf("merged PR = %+v, want merge to win over no-work", got)
	}
}

func TestUnresolvedDeliveriesSelection(t *testing.T) {
	outcomes := []CycleOutcome{
		{CycleID: "a", PRURL: cyclePR1, Status: TaskWaiting, Kind: KindIssue, Repository: "o/r"},
		{CycleID: "b", PRURL: cyclePR2, Status: TaskInterrupted},
		{CycleID: "c", PRURL: cyclePR3, Status: TaskEscalated},
		{CycleID: "d", PRURL: cyclePR1, Status: TaskSucceeded},
		{CycleID: "e", PRURL: cyclePR1, Status: TaskRunning},
		{CycleID: "f", Status: TaskFailed},
		{CycleID: "g", PRURL: cyclePR2, Status: TaskFailed, prChecked: true},
	}
	var ids []string
	for _, u := range UnresolvedDeliveries(outcomes) {
		ids = append(ids, u.CycleID)
	}
	if got := len(ids); got != 3 || ids[0] != "a" || ids[1] != "b" || ids[2] != "c" {
		t.Errorf("unresolved = %v, want a b c", ids)
	}
}

func TestWriterSettlesMergeOutsideFactory(t *testing.T) {
	be := newFakeBackend()
	w, ws := newFakeWriter(t, be, WriterOptions{Repository: "o/r"})
	r := readyRun(t, w, RunSummary{Kind: KindIssue, BlueprintID: BlueprintIssue, IssueNumber: 5, Repository: "o/r",
		Steps: []Step{{StageID: "implementation", Attempt: 1, Status: "success", DurationMS: 10, CostUSD: ptr(1.5)}}})
	cycle := cycleOfRun(t, be, r.RunID)
	waitUnresolved(t, w, cycle, true)
	u, _ := unresolvedFor(w, cycle)
	if u.PRURL != cyclePR1 || u.Kind != KindIssue || u.Repository != "o/r" {
		t.Fatalf("unresolved = %+v", u)
	}

	mergedAt := t0.Add(-time.Hour)
	ev := DeliveryEvidence{Kind: DeliveryMerged, At: mergedAt, PRURL: "HTTPS://github.com/O/R/pull/1/"}
	for i := 0; i < 3; i++ {
		if !w.SettleCycle(u.CycleID, ev) {
			t.Fatal("settlement dropped")
		}
	}
	got := waitOutcome(t, w, r.RunID, TaskSucceeded)
	waitUnresolved(t, w, u.CycleID, false)
	closeWriter(t, w)

	if got.Reason != DeliveryMerged || !got.EffectiveAt.Equal(mergedAt) || got.Runs.Succeeded != 1 || got.Runs.Total != 1 {
		t.Errorf("outcome = %+v, want one merged cycle at the confirmed time", got)
	}
	if got.Usage.CostUSD.Total == nil || *got.Usage.CostUSD.Total != 1.5 || got.Executions != 1 {
		t.Errorf("usage = %+v executions %d, want unchanged", got.Usage, got.Executions)
	}
	stored, _ := be.summary(r.RunID)
	if stored.Status != StatusSucceeded || stored.Summary != SummaryReady || stored.Delivery == nil || !stored.Delivery.At.Equal(mergedAt) {
		t.Errorf("stored = %s %q %+v, want the physical run unchanged with merge evidence", stored.Status, stored.Summary, stored.Delivery)
	}
	if n := countEvents(be, r.RunID, EventDelivery); n != 1 {
		t.Errorf("delivery events = %d, want 1", n)
	}
	if n := ws.matching("reconciled"); n != 0 {
		t.Errorf("warnings = %v", ws.list)
	}
}

func TestWriterSettlesClosureOnce(t *testing.T) {
	be := newFakeBackend()
	w, ws := newFakeWriter(t, be, WriterOptions{Repository: "o/r"})
	r := readyRun(t, w, RunSummary{Kind: KindIssue, BlueprintID: BlueprintIssue, IssueNumber: 6})
	waitUnresolved(t, w, cycleOfRun(t, be, r.RunID), true)
	cycle := cycleOfRun(t, be, r.RunID)

	closedAt := t0.Add(time.Hour)
	w.SettleCycle(cycle, DeliveryEvidence{Kind: DeliveryClosed, At: closedAt, PRURL: cyclePR1})
	w.SettleCycle(cycle, DeliveryEvidence{Kind: DeliveryClosed, At: closedAt.Add(time.Hour), PRURL: cyclePR1})
	got := waitOutcome(t, w, r.RunID, TaskFailed)
	waitUnresolved(t, w, cycle, false)
	closeWriter(t, w)

	if got.Reason != DeliveryClosed || !got.EffectiveAt.Equal(closedAt) {
		t.Errorf("outcome = %+v, want failure at the first closure", got)
	}
	stored, _ := be.summary(r.RunID)
	if stored.Delivery != nil || stored.PRClosure == nil || !stored.PRClosure.At.Equal(closedAt) || stored.Status != StatusSucceeded {
		t.Errorf("stored = %+v closure %+v, want closure without merge", stored.Delivery, stored.PRClosure)
	}
	if n := countEvents(be, r.RunID, EventDelivery); n != 1 {
		t.Errorf("delivery events = %d, want 1", n)
	}
	if len(ws.list) != 0 {
		t.Errorf("warnings = %v", ws.list)
	}
}

func TestWriterIgnoresStaleOrUnsupportedSettlement(t *testing.T) {
	be := newFakeBackend()
	w, ws := newFakeWriter(t, be, WriterOptions{Repository: "o/r"})
	first := readyRun(t, w, RunSummary{Kind: KindIssue, BlueprintID: BlueprintIssue, IssueNumber: 7})
	cycle := cycleOfRun(t, be, first.RunID)
	second, err := w.Begin(RunSummary{Kind: KindIssue, BlueprintID: BlueprintIssue, IssueNumber: 7, PRURL: cyclePR2})
	if err != nil {
		t.Fatal(err)
	}
	second.Status, second.Stage = StatusInterrupted, StageWaitingMerge
	w.Update(second, nil)
	waitOutcome(t, w, second.RunID, TaskInterrupted)
	if got := cycleOfRun(t, be, second.RunID); got != cycle {
		t.Fatalf("second run cycle = %q, want %q", got, cycle)
	}
	waitFor(t, w, "current PR", func(*Snapshot) bool {
		u, ok := unresolvedFor(w, cycle)
		return ok && u.PRURL == cyclePR2
	})

	at := t0.Add(time.Hour)
	w.SettleCycle(cycle, DeliveryEvidence{Kind: DeliveryMerged, At: at, PRURL: cyclePR1})
	w.SettleCycle(cycle, DeliveryEvidence{Kind: DeliveryNoWork, At: at, PRURL: cyclePR2})
	w.SettleCycle(cycle, DeliveryEvidence{Kind: DeliveryMerged, PRURL: cyclePR2})
	w.SettleCycle(cycle, DeliveryEvidence{Kind: DeliveryMerged, At: at})
	w.SettleCycle("cycle-missing", DeliveryEvidence{Kind: DeliveryMerged, At: at, PRURL: cyclePR2})
	closeWriter(t, w)

	if ws.matching(ErrStaleDelivery.Error()) != 1 || ws.matching(ErrUnsupportedDelivery.Error()) != 3 || ws.matching("without a bound PR") != 1 {
		t.Errorf("warnings = %v", ws.list)
	}
	for _, id := range []string{first.RunID, second.RunID} {
		if stored, _ := be.summary(id); stored.Delivery != nil || stored.PRClosure != nil {
			t.Errorf("run %s gained evidence %+v %+v", id, stored.Delivery, stored.PRClosure)
		}
	}
	if _, ok := unresolvedFor(w, cycle); !ok {
		t.Error("cycle no longer eligible for a later check")
	}
}

func TestWriterRestoresSettledOutcomes(t *testing.T) {
	h := newCycleHarness(t)
	r := h.begin(issueRun(8))
	r.PRURL = cyclePR1
	h.finish(r, StatusSucceeded, StageCompleted, SummaryReady)
	waitOutcome(t, h.w, r.RunID, TaskWaiting)
	cycle := h.read(r.RunID).CycleID
	waitUnresolved(t, h.w, cycle, true)

	closedAt := time.Date(2026, 12, 25, 0, 0, 1, 0, time.UTC)
	h.w.SettleCycle(cycle, DeliveryEvidence{Kind: DeliveryClosed, At: closedAt, PRURL: cyclePR1})
	waitOutcome(t, h.w, r.RunID, TaskFailed)
	h.restart()
	got := waitOutcome(t, h.w, r.RunID, TaskFailed)
	if got.Reason != DeliveryClosed || !got.EffectiveAt.Equal(closedAt) {
		t.Errorf("restored = %+v, want closure kept", got)
	}
	waitUnresolved(t, h.w, cycle, false)

	next := h.begin(issueRun(8))
	next.PRURL = cyclePR2
	h.finish(next, StatusSucceeded, StageCompleted, SummaryReady)
	if again := h.read(next.RunID); again.CycleID != cycle {
		t.Errorf("work after closure opened cycle %q, want reuse of %q", again.CycleID, cycle)
	}
	waitOutcome(t, h.w, next.RunID, TaskWaiting)
	waitUnresolved(t, h.w, cycle, true)
}

func cycleOfRun(t *testing.T, be *fakeBackend, runID string) string {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if r, ok := be.summary(runID); ok && r.CycleID != "" {
			return r.CycleID
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("run %s has no cycle", runID)
	return ""
}
