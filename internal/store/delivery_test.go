package store

import (
	"slices"
	"testing"
	"time"
)

func historyOutcome(s *Snapshot, runID string) (CycleOutcome, bool) {
	for _, c := range s.Tasks.History {
		if slices.Contains(c.RunIDs, runID) {
			return c, true
		}
	}
	return CycleOutcome{}, false
}

func waitOutcome(t *testing.T, w *Writer, runID string, want TaskStatus) CycleOutcome {
	t.Helper()
	var got CycleOutcome
	waitFor(t, w, "outcome of "+runID, func(s *Snapshot) bool {
		c, ok := historyOutcome(s, runID)
		got = c
		return ok && c.Status == want
	})
	return got
}

func TestWriterJoinsNoWorkEvidenceAfterRunEnds(t *testing.T) {
	h := newCycleHarness(t)
	run := h.begin(archiveRun(6, "alpha"))
	h.finish(run, StatusFailed, StageFailed, "archive failed")
	waitOutcome(t, h.w, run.RunID, TaskFailed)

	confirmed := time.Date(2026, 12, 25, 0, 0, 1, 0, time.UTC)
	if !h.w.RecordDelivery(run.RunID, DeliveryEvidence{Kind: DeliveryNoWork, At: confirmed}) {
		t.Fatal("no-work evidence dropped")
	}
	got := waitOutcome(t, h.w, run.RunID, TaskSucceeded)
	if got.Reason != DeliveryNoWork || got.PRURL != "" || !got.EffectiveAt.Equal(confirmed) || got.Runs.Failed != 1 {
		t.Errorf("outcome = %+v, want one no-work success over the failed run", got)
	}
	if day := h.w.Snapshot().Tasks.ByDay; len(day) != 1 || day[0].Day != "2026-12-25" {
		t.Errorf("task days = %+v, want the confirmation date", day)
	}

	stored := h.read(run.RunID)
	if stored.Status != StatusFailed || stored.Delivery == nil || stored.Delivery.Kind != DeliveryNoWork {
		t.Fatalf("stored run = %s %+v, want failed run with no-work evidence", stored.Status, stored.Delivery)
	}
	if got := waitOutcome(t, h.w, run.RunID, TaskSucceeded); got.CycleID != stored.CycleID {
		t.Errorf("restored cycle = %q, want %q", got.CycleID, stored.CycleID)
	}

	next := h.begin(archiveRun(6, "beta"))
	h.finish(next, StatusFailed, StageFailed, "archive failed")
	if again := h.read(next.RunID); again.CycleID == stored.CycleID {
		t.Error("new archive work joined the cycle completed without work")
	}
}

func TestWriterDeliveryDuplicatesAndPrecedence(t *testing.T) {
	be := newFakeBackend()
	w, ws := newFakeWriter(t, be, WriterOptions{Repository: "o/r"})
	r, err := w.Begin(RunSummary{Kind: KindArchive, BlueprintID: BlueprintArchive, MilestoneNumber: 2, PRURL: cyclePR1, Stage: StageWaitingMerge})
	if err != nil {
		t.Fatal(err)
	}
	r.Status, r.Stage, r.Summary = StatusFailed, StageFailed, "archive PR closed"
	w.Update(r, nil)
	waitOutcome(t, w, r.RunID, TaskFailed)

	merged := DeliveryEvidence{Kind: DeliveryMerged, At: t0.Add(time.Hour)}
	w.RecordDelivery(r.RunID, merged)
	w.RecordDelivery(r.RunID, DeliveryEvidence{Kind: DeliveryMerged, At: t0.Add(2 * time.Hour), PRURL: "HTTPS://github.com/O/R/pull/1/"})
	w.RecordDelivery(r.RunID, DeliveryEvidence{Kind: DeliveryNoWork, At: t0.Add(3 * time.Hour)})
	closeWriter(t, w)

	stored, _ := be.summary(r.RunID)
	if stored.Delivery == nil || stored.Delivery.Kind != DeliveryMerged || !stored.Delivery.At.Equal(merged.At) || stored.Delivery.PRURL != cyclePR1 {
		t.Errorf("stored evidence = %+v, want the first verified merge", stored.Delivery)
	}
	if stored.Status != StatusFailed || stored.Revision != 3 {
		t.Errorf("stored run = %s revision %d, want unchanged physical status and one evidence revision", stored.Status, stored.Revision)
	}
	var deliveries int
	for _, typ := range be.eventTypes(r.RunID) {
		if typ == EventDelivery {
			deliveries++
		}
	}
	if deliveries != 1 {
		t.Errorf("delivery events = %d, want 1", deliveries)
	}
	if got, ok := historyOutcome(w.Snapshot(), r.RunID); !ok || got.Status != TaskSucceeded || got.Reason != DeliveryMerged {
		t.Errorf("outcome = %+v, want merged", got)
	}
	if n := ws.matching("delivery"); n != 0 {
		t.Errorf("duplicate evidence warned %d times", n)
	}
}

func TestWriterRejectsDeliveryForMissingOrMismatchedTargets(t *testing.T) {
	be := newFakeBackend()
	w, ws := newFakeWriter(t, be, WriterOptions{Repository: "o/r"})
	issue, err := w.Begin(RunSummary{Kind: KindIssue, BlueprintID: BlueprintIssue, IssueNumber: 3, PRURL: cyclePR1})
	if err != nil {
		t.Fatal(err)
	}
	issue.Status, issue.Stage = StatusFailed, StageFailed
	w.Update(issue, nil)
	waitOutcome(t, w, issue.RunID, TaskFailed)

	w.RecordDelivery("20261218-020702-missing", DeliveryEvidence{Kind: DeliveryMerged})
	w.RecordDelivery(issue.RunID, DeliveryEvidence{Kind: DeliveryMerged, PRURL: cyclePR2})
	w.RecordDelivery(issue.RunID, DeliveryEvidence{Kind: DeliveryNoWork})
	w.RecordDelivery(issue.RunID, DeliveryEvidence{Kind: "abandoned"})
	closeWriter(t, w)

	if ws.matching("unknown run") != 1 || ws.matching(ErrStaleDelivery.Error()) != 1 || ws.matching(ErrUnsupportedDelivery.Error()) != 2 {
		t.Errorf("warnings = %v", ws.list)
	}
	stored, _ := be.summary(issue.RunID)
	if stored.Delivery != nil || stored.Revision != 2 {
		t.Errorf("stored = %+v revision %d, want no evidence", stored.Delivery, stored.Revision)
	}
	if got, _ := historyOutcome(w.Snapshot(), issue.RunID); got.Status != TaskFailed {
		t.Errorf("outcome = %s, want failed", got.Status)
	}
}

func TestWriterCarriesDeliveryAcrossUpdates(t *testing.T) {
	be := newFakeBackend()
	w, ws := newFakeWriter(t, be, WriterOptions{Repository: "o/r"})
	r, err := w.Begin(RunSummary{Kind: KindIssue, BlueprintID: BlueprintIssue, IssueNumber: 4, PRURL: cyclePR1, Stage: StageWaitingMerge})
	if err != nil {
		t.Fatal(err)
	}
	stale := r
	stale.Delivery = &DeliveryEvidence{Kind: DeliveryMerged, At: t0, PRURL: cyclePR2}
	w.Update(stale, nil)
	merged := r
	merged.Delivery = &DeliveryEvidence{Kind: DeliveryMerged, At: t0.Add(time.Minute)}
	w.Update(merged, nil)
	w.Update(r, nil)
	r.Status, r.Stage, r.Summary = StatusSucceeded, StageCompleted, SummaryMerged
	w.Update(r, nil)
	closeWriter(t, w)

	stored, _ := be.summary(r.RunID)
	if stored.Delivery == nil || stored.Delivery.PRURL != cyclePR1 || !stored.Delivery.At.Equal(t0.Add(time.Minute)) {
		t.Errorf("stored evidence = %+v, want the matching merge kept through later updates", stored.Delivery)
	}
	if ws.matching(ErrStaleDelivery.Error()) != 1 {
		t.Errorf("warnings = %v, want one stale evidence warning", ws.list)
	}
	if got, ok := historyOutcome(w.Snapshot(), r.RunID); !ok || got.Status != TaskSucceeded || got.Inferred {
		t.Errorf("outcome = %+v, want verified success", got)
	}
}

func TestWriterReducesArchiveRecoveryBeforeLimits(t *testing.T) {
	be := newFakeBackend()
	w, _ := newFakeWriter(t, be, WriterOptions{Repository: "o/r", RecentLimit: 5})
	var last RunSummary
	for i := 0; i < 27; i++ {
		r, err := w.Begin(RunSummary{Kind: KindArchive, BlueprintID: BlueprintArchive, Milestone: "release/1", MilestoneNumber: 3})
		if err != nil {
			t.Fatal(err)
		}
		r.Status, r.Stage, r.Summary = StatusFailed, StageFailed, "archive failed"
		if i == 26 {
			r.PRURL = cyclePR1
			r.Status, r.Stage, r.Summary = StatusSucceeded, StageCompleted, SummaryArchiveMerged
			r.Delivery = &DeliveryEvidence{Kind: DeliveryMerged, At: t0.Add(time.Hour)}
		}
		w.Update(r, nil)
		last = r
	}
	snap := waitFor(t, w, "recovered archive", func(s *Snapshot) bool { return s.Aggregates.Runs.Total == 27 && s.Aggregates.Runs.Running == 0 })
	if snap.Tasks.Counts != (TaskCounts{Total: 1, Succeeded: 1}) {
		t.Errorf("task counts = %+v, want one successful task", snap.Tasks.Counts)
	}
	if len(snap.Recent) != 5 || len(snap.Tasks.History) != 1 {
		t.Fatalf("recent = %d, history = %d; want limited runs and one group", len(snap.Recent), len(snap.Tasks.History))
	}
	got := snap.Tasks.History[0]
	if got.Runs.Total != 27 || got.Runs.Failed != 26 || got.Executions != 0 || got.RunIDs[26] != last.RunID {
		t.Errorf("group = %+v, want 27 runs without invented steps", got)
	}
}

func TestWriterKeepsWaitingCyclesOutOfHistory(t *testing.T) {
	be := newFakeBackend()
	w, _ := newFakeWriter(t, be, WriterOptions{Repository: "o/r"})
	r, err := w.Begin(RunSummary{Kind: KindIssue, BlueprintID: BlueprintIssue, IssueNumber: 8, Slot: 1, PRURL: cyclePR1, Stage: StageWaitingMerge})
	if err != nil {
		t.Fatal(err)
	}
	r.SlotTransitions = []SlotTransition{{Time: t0, Slot: 0}}
	w.Update(r, nil)
	snap := waitFor(t, w, "waiting", func(s *Snapshot) bool { return len(s.Waiting) == 1 })
	if snap.Tasks.Counts != (TaskCounts{Total: 1, Waiting: 1}) || len(snap.Tasks.History) != 0 {
		t.Errorf("tasks = %+v, want one waiting task outside history", snap.Tasks)
	}

	snap.Tasks.ByDay[0].Tasks.Waiting = 99
	r.ProgressNote = "poll"
	w.Update(r, nil)
	next := waitFor(t, w, "republish", func(s *Snapshot) bool { return s != snap })
	if next.Tasks.ByDay[0].Tasks.Waiting != 1 {
		t.Errorf("snapshot tasks shared with reader: %+v", next.Tasks.ByDay)
	}
}

func TestWriterInfersLegacyOutcomesWithoutRewriting(t *testing.T) {
	h := newCycleHarness(t)
	closeWriter(t, h.w)
	merged := legacyArchive("legacy-merged", 0, cyclePR1, "spec/archive-milestone-1", StatusSucceeded)
	merged.Stage, merged.Summary = StageCompleted, SummaryArchiveMerged
	ready := legacyArchive("legacy-ready", time.Hour, "", "", StatusInterrupted)
	ready.Kind, ready.BlueprintID, ready.IssueNumber, ready.PRURL = KindIssue, BlueprintIssue, 4, cyclePR2
	ready.Stage, ready.SlotTransitions = StageWaitingMerge, []SlotTransition{{Time: t0.Add(time.Hour), Slot: 0}}
	generic := legacyArchive("legacy-generic", 2*time.Hour, "", "", StatusSucceeded)
	generic.Kind, generic.BlueprintID, generic.IssueNumber, generic.Stage = KindIssue, BlueprintIssue, 5, StageCompleted
	archive := legacyArchive("legacy-archive", 3*time.Hour, cyclePR3, "spec/archive-milestone-9", StatusEscalated)
	repair := legacyArchive("legacy-repair", 4*time.Hour, cyclePR3, "spec/archive-milestone-9", StatusSucceeded)
	repair.Stage, repair.Summary = StageCompleted, SummaryConflictRepaired
	for _, r := range []RunSummary{merged, ready, generic, archive, repair} {
		writeLegacyRun(t, h.s, r)
	}
	h.start()

	snap := h.w.Snapshot()
	for id, want := range map[string]TaskStatus{
		"legacy-merged": TaskSucceeded, "legacy-ready": TaskWaiting, "legacy-generic": TaskUnknown, "legacy-repair": TaskWaiting,
	} {
		got, ok := historyOutcome(snap, id)
		if !ok || got.Status != want || !got.Inferred {
			t.Errorf("%s = %+v, want inferred %s", id, got, want)
		}
	}
	if got, _ := historyOutcome(snap, "legacy-archive"); len(got.RunIDs) != 2 {
		t.Errorf("legacy repair group = %v, want it joined to the archive", got.RunIDs)
	}
	if snap.Tasks.Counts != (TaskCounts{Total: 4, Succeeded: 1, Waiting: 2, Unknown: 1}) {
		t.Errorf("task counts = %+v", snap.Tasks.Counts)
	}
	if stored, err := h.s.ReadSummary("legacy-merged"); err != nil || stored.CycleID != "" || stored.Delivery != nil {
		t.Errorf("legacy summary rewritten: %+v %v", stored, err)
	}
}
