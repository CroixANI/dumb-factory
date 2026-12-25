package store

import (
	"slices"
	"testing"
	"time"
)

const (
	cyclePR1 = "https://github.com/o/r/pull/1"
	cyclePR2 = "https://github.com/o/r/pull/2"
	cyclePR3 = "https://github.com/o/r/pull/3"
)

type cycleHarness struct {
	t     *testing.T
	s     *Store
	w     *Writer
	clock func() time.Time
}

func newCycleHarness(t *testing.T) *cycleHarness {
	t.Helper()
	s, _ := openTest(t)
	h := &cycleHarness{t: t, s: s, clock: fixedClock()}
	h.start()
	t.Cleanup(func() { closeWriter(t, h.w) })
	return h
}

func (h *cycleHarness) start() {
	h.t.Helper()
	rec, err := h.s.Recover(h.clock())
	if err != nil {
		h.t.Fatal(err)
	}
	h.w, err = NewWriter(h.s, rec, WriterOptions{Repository: "O/R", Now: h.clock, Warn: func(err error) { h.t.Log(err) }})
	if err != nil {
		h.t.Fatal(err)
	}
}

func (h *cycleHarness) restart() {
	h.t.Helper()
	closeWriter(h.t, h.w)
	h.start()
}

func (h *cycleHarness) begin(r RunSummary) RunSummary {
	h.t.Helper()
	r, err := h.w.Begin(r)
	if err != nil {
		h.t.Fatal(err)
	}
	return r
}

func (h *cycleHarness) update(r RunSummary) {
	h.t.Helper()
	if !h.w.Update(r, nil) {
		h.t.Fatalf("update %s dropped", r.RunID)
	}
}

func (h *cycleHarness) finish(r RunSummary, status Status, stage Stage, summary string) {
	h.t.Helper()
	r.Status, r.Stage, r.Summary = status, stage, summary
	now := h.clock()
	r.FinishedAt = &now
	h.update(r)
}

func (h *cycleHarness) read(id string) RunSummary {
	h.t.Helper()
	h.restart()
	r, err := h.s.ReadSummary(id)
	if err != nil {
		h.t.Fatal(err)
	}
	return r
}

func (h *cycleHarness) active(id string, steps int) RunSummary {
	h.t.Helper()
	var got RunSummary
	waitFor(h.t, h.w, "active run "+id, func(s *Snapshot) bool {
		for _, r := range s.Active {
			if r.RunID == id && len(r.Steps) == steps {
				got = r
				return true
			}
		}
		return false
	})
	return got
}

func issueRun(n int) RunSummary {
	return RunSummary{Kind: KindIssue, BlueprintID: BlueprintIssue, IssueNumber: n, Stage: StagePreparingWorktree}
}

func archiveRun(milestone int, changes ...string) RunSummary {
	return RunSummary{Kind: KindArchive, BlueprintID: BlueprintArchive, Milestone: "release/1", MilestoneNumber: milestone,
		ArchiveChanges: changes, Stage: StagePreparingWorktree}
}

func identityStep(stageID string, attempt, round int, status string) Step {
	return Step{StageID: stageID, Attempt: attempt, Round: round, Role: stageID, Provider: "claude", DurationMS: 10, Status: status}
}

func checkCycle(t *testing.T, r RunSummary, cycle string, sequence int) {
	t.Helper()
	if r.CycleID != cycle || r.RunSequence != sequence {
		t.Errorf("run %s cycle = %q #%d, want %q #%d", r.RunID, r.CycleID, r.RunSequence, cycle, sequence)
	}
}

func TestCycleIssueSurvivesRestartResumeAndEscalation(t *testing.T) {
	h := newCycleHarness(t)
	first := h.begin(issueRun(5))
	first.Steps = []Step{identityStep("implementation", 1, 0, "error")}
	h.finish(first, StatusFailed, StageFailed, "failed")
	got := h.read(first.RunID)
	cycle := got.CycleID
	if cycle == "" {
		t.Fatal("issue run did not open a cycle")
	}
	checkCycle(t, got, cycle, 1)

	second := h.begin(issueRun(5))
	second.Steps = []Step{identityStep("implementation", 1, 0, "success")}
	second.PRURL, second.Branch = cyclePR1, "feat/issue-5"
	h.update(second)
	h.restart()

	resume := h.begin(RunSummary{Kind: KindResume, BlueprintID: BlueprintIssue, PRURL: "HTTPS://github.com/O/R/pull/1/", Stage: StageFixing})
	h.finish(resume, StatusEscalated, StageEscalated, "escalated to a human")
	third := h.begin(issueRun(5))
	h.finish(third, StatusFailed, StageFailed, "failed")

	interrupted := h.read(second.RunID)
	if interrupted.Status != StatusInterrupted {
		t.Fatalf("second run status = %s, want interrupted", interrupted.Status)
	}
	checkCycle(t, interrupted, cycle, 2)
	checkCycle(t, h.read(resume.RunID), cycle, 3)
	checkCycle(t, h.read(third.RunID), cycle, 4)
	before, after := got.Steps[0], interrupted.Steps[0]
	if before.OccurrenceID == "" || before.OccurrenceID != after.OccurrenceID {
		t.Errorf("implementation occurrences = %q and %q, want one shared occurrence", before.OccurrenceID, after.OccurrenceID)
	}
	if before.ExecutionID == "" || before.ExecutionID == after.ExecutionID {
		t.Errorf("executions = %q and %q, want distinct", before.ExecutionID, after.ExecutionID)
	}
}

func TestCycleReadyHandoffAndReopening(t *testing.T) {
	h := newCycleHarness(t)
	run := h.begin(issueRun(7))
	run.PRURL, run.Stage = cyclePR1, StageWaitingMerge
	run.SlotTransitions = []SlotTransition{{Time: h.clock(), Slot: 0}}
	h.update(run)
	h.restart()

	recovered := h.begin(RunSummary{Kind: KindIssue, BlueprintID: BlueprintIssue, IssueNumber: 7, PRURL: cyclePR1, Stage: StageWaitingMerge})
	h.finish(recovered, StatusSucceeded, StageCompleted, SummaryMerged)
	cycle := h.read(run.RunID).CycleID
	checkCycle(t, h.read(recovered.RunID), cycle, 2)

	reopened := h.begin(issueRun(7))
	h.finish(reopened, StatusFailed, StageFailed, "failed")
	next := h.read(reopened.RunID)
	if next.CycleID == "" || next.CycleID == cycle || next.RunSequence != 1 {
		t.Errorf("reopened run = %q #%d, want a new cycle after %q", next.CycleID, next.RunSequence, cycle)
	}
	replay := h.begin(RunSummary{Kind: KindResume, BlueprintID: BlueprintIssue, IssueNumber: 7, PRURL: cyclePR1})
	h.finish(replay, StatusSucceeded, StageCompleted, SummaryMerged)
	checkCycle(t, h.read(replay.RunID), cycle, 3)
}

func TestCycleForegroundReadyAndRepairStayOpen(t *testing.T) {
	h := newCycleHarness(t)
	run := h.begin(issueRun(9))
	run.PRURL = cyclePR1
	h.finish(run, StatusEscalated, StageEscalated, "escalated")
	ready := h.begin(RunSummary{Kind: KindResume, BlueprintID: BlueprintIssue, PRURL: cyclePR1})
	h.finish(ready, StatusSucceeded, StageCompleted, "ready")
	repair := h.begin(RunSummary{Kind: KindIssue, BlueprintID: BlueprintIssue, IssueNumber: 9, PRURL: cyclePR1, Branch: "feat/issue-9"})
	h.finish(repair, StatusSucceeded, StageCompleted, "conflict repair finished")
	later := h.begin(issueRun(9))
	h.finish(later, StatusFailed, StageFailed, "failed")
	cycle := h.read(run.RunID).CycleID
	for i, id := range []string{ready.RunID, repair.RunID, later.RunID} {
		checkCycle(t, h.read(id), cycle, i+2)
	}
}

func TestCycleDefersUntilResumeIdentityIsKnown(t *testing.T) {
	h := newCycleHarness(t)
	resume := h.begin(RunSummary{Kind: KindResume, BlueprintID: BlueprintIssue, PRURL: cyclePR2, Stage: StageReviewing})
	resume.Steps = []Step{identityStep("review", 1, 2, "approved")}
	h.update(resume)
	if got := h.active(resume.RunID, 1); got.CycleID != "" || got.Steps[0].OccurrenceID != "" || got.Steps[0].ExecutionID == "" {
		t.Fatalf("unbound PR run = %q, step %+v; want a deferred cycle with a known execution", got.CycleID, got.Steps[0])
	}
	earlier := h.begin(issueRun(11))
	h.finish(earlier, StatusFailed, StageFailed, "failed")
	resume.IssueNumber = 11
	h.finish(resume, StatusSucceeded, StageCompleted, "ready")
	got := h.read(resume.RunID)
	checkCycle(t, got, h.read(earlier.RunID).CycleID, 2)
	if want := got.CycleID + "/review/round-2"; got.Steps[0].OccurrenceID != want {
		t.Errorf("deferred step occurrence = %q, want %q", got.Steps[0].OccurrenceID, want)
	}

	anonymous := h.begin(RunSummary{Kind: KindResume, BlueprintID: BlueprintIssue})
	anonymous.Steps = []Step{identityStep("review", 1, 1, "error")}
	h.update(anonymous)
	if got := h.active(anonymous.RunID, 1); got.CycleID != "" {
		t.Errorf("run without identity opened cycle %q", got.CycleID)
	}
}

func TestCycleIsolatesConflictingPREvidence(t *testing.T) {
	h := newCycleHarness(t)
	five := h.begin(issueRun(5))
	five.PRURL = cyclePR1
	h.finish(five, StatusFailed, StageFailed, "failed")
	conflicting := h.begin(RunSummary{Kind: KindIssue, BlueprintID: BlueprintIssue, IssueNumber: 8, PRURL: cyclePR1})
	h.finish(conflicting, StatusFailed, StageFailed, "failed")
	eight := h.begin(issueRun(8))
	h.finish(eight, StatusFailed, StageFailed, "failed")

	a, b, c := h.read(five.RunID), h.read(conflicting.RunID), h.read(eight.RunID)
	if b.CycleID == "" || b.CycleID == a.CycleID || b.CycleID == c.CycleID || c.CycleID == a.CycleID {
		t.Errorf("cycles = %q, %q, %q; want conflicting evidence isolated", a.CycleID, b.CycleID, c.CycleID)
	}
}

func TestCycleArchiveRecoveryKeepsMilestoneIdentity(t *testing.T) {
	h := newCycleHarness(t)
	first := h.begin(archiveRun(12, "beta", "alpha", "beta"))
	first.Steps = []Step{identityStep("archive", 1, 0, "quota")}
	h.update(first)
	first.ArchiveChanges = []string{"gamma", "alpha"}
	h.update(first)
	first.ArchiveChanges = nil
	h.update(first)
	h.restart()

	got := h.read(first.RunID)
	if !slices.Equal(got.ArchiveChanges, []string{"alpha", "gamma"}) || got.MilestoneNumber != 12 {
		t.Errorf("changes = %v milestone = %d, want sorted revalidated set on milestone 12", got.ArchiveChanges, got.MilestoneNumber)
	}
	cycle := got.CycleID

	reuse := h.begin(archiveRun(12))
	reuse.PRURL, reuse.Branch = cyclePR1, "spec/archive-milestone-12"
	h.update(reuse)
	repair := h.begin(RunSummary{Kind: KindArchive, BlueprintID: BlueprintArchive, PRURL: cyclePR1, Branch: "spec/archive-milestone-12"})
	repair.Steps = []Step{identityStep(StageIDConflictRepair, 1, 0, "success")}
	h.finish(repair, StatusSucceeded, StageCompleted, "conflict repair finished")
	h.finish(reuse, StatusSucceeded, StageCompleted, SummaryArchiveMerged)

	reused := h.read(reuse.RunID)
	checkCycle(t, reused, cycle, 2)
	if len(reused.ArchiveChanges) != 0 {
		t.Errorf("PR reuse invented changes %v", reused.ArchiveChanges)
	}
	checkCycle(t, h.read(repair.RunID), cycle, 3)
	if s := h.read(first.RunID).Steps[0]; s.OccurrenceID != cycle+"/archive/round-0" {
		t.Errorf("archive occurrence = %q", s.OccurrenceID)
	}

	remaining := h.begin(archiveRun(12, "delta"))
	h.finish(remaining, StatusFailed, StageFailed, "archive failed")
	fresh := h.read(remaining.RunID)
	if fresh.CycleID == "" || fresh.CycleID == cycle || fresh.RunSequence != 1 {
		t.Errorf("remaining work = %q #%d, want a new cycle after merged %q", fresh.CycleID, fresh.RunSequence, cycle)
	}
	checkCycle(t, h.read(reuse.RunID), cycle, 2)
}

func TestCycleArchiveEarlyFailuresShareOneCycle(t *testing.T) {
	h := newCycleHarness(t)
	var ids []string
	for i := 0; i < 26; i++ {
		r := h.begin(archiveRun(3, "a"))
		h.finish(r, StatusFailed, StageFailed, "archive failed")
		ids = append(ids, r.RunID)
		if i == 12 {
			h.restart()
		}
	}
	last := h.begin(archiveRun(3, "a"))
	last.PRURL = cyclePR1
	h.finish(last, StatusSucceeded, StageCompleted, SummaryArchiveMerged)
	ids = append(ids, last.RunID)
	cycle := h.read(ids[0]).CycleID
	for i, id := range ids {
		got := h.read(id)
		checkCycle(t, got, cycle, i+1)
		if len(got.Steps) != 0 {
			t.Errorf("run %d invented steps %v", i+1, got.Steps)
		}
	}
}

func TestCycleRoundsAndRetriesHaveDistinctOccurrences(t *testing.T) {
	h := newCycleHarness(t)
	var reviews []Step
	for attempt := 1; attempt <= 3; attempt++ {
		r := h.begin(issueRun(4))
		status := "error"
		if attempt == 3 {
			status = "approved"
		}
		r.Steps = []Step{identityStep("review", 1, 1, status)}
		if attempt == 3 {
			r.Steps = append(r.Steps, identityStep("fix", 1, 1, "success"), identityStep("review", 2, 2, "approved"))
		}
		h.update(r)
		h.restart()
		reviews = append(reviews, h.read(r.RunID).Steps...)
	}
	occurrences, executions := map[string]int{}, map[string]bool{}
	for _, s := range reviews {
		if s.StageID == "review" {
			occurrences[s.OccurrenceID]++
			executions[s.ExecutionID] = true
		}
	}
	if len(occurrences) != 2 || len(executions) != 4 {
		t.Errorf("review occurrences = %v, executions = %d; want two logical reviews and four executions", occurrences, len(executions))
	}
	if reviews[len(reviews)-2].OccurrenceID == reviews[len(reviews)-3].OccurrenceID {
		t.Error("fix shares the review occurrence")
	}
}

func TestCycleConflictRepairReentryOpensOccurrence(t *testing.T) {
	h := newCycleHarness(t)
	r := h.begin(issueRun(6))
	r.Steps = []Step{
		identityStep(StageIDConflictRepair, 1, 0, "error"),
		identityStep(StageIDConflictRepair, 2, 0, "success"),
		identityStep("review", 1, 1, "approved"),
		identityStep(StageIDConflictRepair, 3, 1, "success"),
	}
	ev := r.Steps[3]
	if !h.w.Update(r, &Event{Type: EventStep, Step: &ev}) {
		t.Fatal("update dropped")
	}
	h.restart()
	got := h.read(r.RunID).Steps
	if got[0].OccurrenceID != got[1].OccurrenceID || got[1].OccurrenceID == got[3].OccurrenceID {
		t.Errorf("conflict occurrences = %q, %q, %q; want a retry and a distinct repair", got[0].OccurrenceID, got[1].OccurrenceID, got[3].OccurrenceID)
	}
	log, err := h.s.ReadEvents(r.RunID)
	if err != nil || len(log.Events) == 0 {
		t.Fatalf("events = %+v, %v", log, err)
	}
	var last Event
	for _, e := range log.Events {
		if e.Type == EventStep {
			last = e
		}
	}
	if last.Step == nil || last.Step.OccurrenceID != got[3].OccurrenceID || last.Step.ExecutionID != got[3].ExecutionID {
		t.Errorf("step event = %+v, want identities %q and %q", last.Step, got[3].OccurrenceID, got[3].ExecutionID)
	}
}

func TestCycleIdentityIsStableAcrossUpdates(t *testing.T) {
	h := newCycleHarness(t)
	r := h.begin(issueRun(2))
	r.CycleID, r.RunSequence, r.MilestoneNumber = "cycle-stale", 9, 0
	r.Steps = []Step{{StageID: "implementation", Attempt: 1, OccurrenceID: "occ-kept", ExecutionID: "exec-kept"}}
	h.update(r)
	explicit := h.begin(RunSummary{Kind: KindArchive, CycleID: "cycle-explicit", RunSequence: 4, MilestoneNumber: 5})
	h.update(explicit)
	follower := h.begin(archiveRun(5))
	h.update(follower)

	got := h.read(r.RunID)
	if got.CycleID == "cycle-stale" || got.CycleID == "" || got.RunSequence != 1 {
		t.Errorf("cycle = %q #%d, want the original assignment", got.CycleID, got.RunSequence)
	}
	if got.Steps[0].OccurrenceID != "occ-kept" || got.Steps[0].ExecutionID != "exec-kept" {
		t.Errorf("caller step identities replaced: %+v", got.Steps[0])
	}
	checkCycle(t, h.read(explicit.RunID), "cycle-explicit", 4)
	checkCycle(t, h.read(follower.RunID), "cycle-explicit", 5)
}

func writeLegacyRun(t *testing.T, s *Store, r RunSummary) {
	t.Helper()
	r.SchemaVersion = SchemaVersion
	if err := s.CreateRunDir(r.RunID); err != nil {
		t.Fatal(err)
	}
	if err := s.WriteSummary(r); err != nil {
		t.Fatal(err)
	}
}

func legacyArchive(id string, at time.Duration, pr, branch string, status Status) RunSummary {
	finished := t0.Add(at + time.Minute)
	return RunSummary{RunID: id, Kind: KindArchive, BlueprintID: BlueprintArchive, PRURL: pr, Branch: branch,
		Status: status, Stage: StageFailed, StartedAt: t0.Add(at), UpdatedAt: finished, FinishedAt: &finished}
}

func TestCycleLegacyArchivesSharingBranch(t *testing.T) {
	h := newCycleHarness(t)
	closeWriter(t, h.w)
	branch := "spec/archive-milestone-7"
	writeLegacyRun(t, h.s, legacyArchive("legacy-a", 0, cyclePR1, branch, StatusFailed))
	writeLegacyRun(t, h.s, legacyArchive("legacy-b", time.Hour, cyclePR2, branch, StatusFailed))
	writeLegacyRun(t, h.s, legacyArchive("legacy-c", 2*time.Hour, "", branch, StatusFailed))
	writeLegacyRun(t, h.s, legacyArchive("legacy-d", 3*time.Hour, "", "", StatusFailed))
	writeLegacyRun(t, h.s, legacyArchive("legacy-e", 4*time.Hour, "", "", StatusFailed))
	h.start()

	for restart := 0; restart < 2; restart++ {
		a, b, c := h.w.cycles.cycleOf("legacy-a"), h.w.cycles.cycleOf("legacy-b"), h.w.cycles.cycleOf("legacy-c")
		d, e := h.w.cycles.cycleOf("legacy-d"), h.w.cycles.cycleOf("legacy-e")
		if a != "cycle-legacy-a" || b != "cycle-legacy-b" || c != "cycle-legacy-c" || d != "cycle-legacy-d" || e != "cycle-legacy-e" {
			t.Errorf("legacy cycles = %q %q %q %q %q, want each delivery and ambiguous run separate", a, b, c, d, e)
		}
		h.restart()
	}

	repair := h.begin(RunSummary{Kind: KindArchive, BlueprintID: BlueprintArchive, PRURL: cyclePR2, Branch: branch})
	h.finish(repair, StatusSucceeded, StageCompleted, "conflict repair finished")
	checkCycle(t, h.read(repair.RunID), "cycle-legacy-b", 2)
	if r, err := h.s.ReadSummary("legacy-b"); err != nil || r.CycleID != "" {
		t.Errorf("legacy summary rewritten: %+v, %v", r, err)
	}
	branchOnly := h.begin(RunSummary{Kind: KindArchive, BlueprintID: BlueprintArchive, Branch: branch})
	h.finish(branchOnly, StatusFailed, StageFailed, "archive failed")
	if got := h.read(branchOnly.RunID).CycleID; got == "cycle-legacy-a" || got == "cycle-legacy-b" || got == "" {
		t.Errorf("branch-only run bound to %q despite multiple candidates", got)
	}
}

func TestCycleLegacyRepairCannotCompleteCycle(t *testing.T) {
	h := newCycleHarness(t)
	closeWriter(t, h.w)
	branch := "spec/archive-milestone-9"
	writeLegacyRun(t, h.s, legacyArchive("legacy-archive", 0, cyclePR3, branch, StatusEscalated))
	repair := legacyArchive("legacy-repair", time.Hour, cyclePR3, branch, StatusSucceeded)
	repair.Stage, repair.Summary = StageCompleted, "conflict repair finished"
	writeLegacyRun(t, h.s, repair)
	h.start()
	if a, b := h.w.cycles.cycleOf("legacy-archive"), h.w.cycles.cycleOf("legacy-repair"); a == "" || a != b {
		t.Fatalf("legacy repair cycle = %q, archive cycle = %q", b, a)
	}

	next := h.begin(archiveRun(9))
	h.finish(next, StatusSucceeded, StageCompleted, SummaryArchiveMerged)
	checkCycle(t, h.read(next.RunID), "cycle-legacy-archive", 3)
	after := h.begin(archiveRun(9))
	h.finish(after, StatusFailed, StageFailed, "archive failed")
	if got := h.read(after.RunID).CycleID; got == "cycle-legacy-archive" {
		t.Error("run after a merged legacy cycle reused it")
	}
}

func TestCycleLegacyTitleFallback(t *testing.T) {
	h := newCycleHarness(t)
	closeWriter(t, h.w)
	for i, id := range []string{"legacy-t1", "legacy-t2"} {
		r := legacyArchive(id, time.Duration(i)*time.Hour, "", "", StatusFailed)
		r.Milestone, r.ArchiveChange = "release/2", "b,a"
		writeLegacyRun(t, h.s, r)
	}
	other := legacyArchive("legacy-t3", 2*time.Hour, "", "", StatusFailed)
	other.Milestone, other.ArchiveChange = "release/2", "c"
	writeLegacyRun(t, h.s, other)
	h.start()
	if a, b, c := h.w.cycles.cycleOf("legacy-t1"), h.w.cycles.cycleOf("legacy-t2"), h.w.cycles.cycleOf("legacy-t3"); a != b || a == c {
		t.Errorf("title fallback cycles = %q %q %q", a, b, c)
	}
	upgraded := h.begin(RunSummary{Kind: KindArchive, BlueprintID: BlueprintArchive, Milestone: "release/2",
		MilestoneNumber: 4, ArchiveChanges: []string{"a", "b"}})
	h.update(upgraded)
	checkCycle(t, h.read(upgraded.RunID), "cycle-legacy-t1", 3)
}
