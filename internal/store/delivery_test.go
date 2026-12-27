package store

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"
)

const (
	deliveryPR    = "https://github.com/o/r/pull/42"
	deliveryOther = "https://github.com/o/r/pull/43"
)

func at(minutes int) time.Time { return t0.Add(time.Duration(minutes) * time.Minute) }

func milestone(kind string, minutes int, head string) DeliveryMilestone {
	return DeliveryMilestone{Kind: kind, Time: at(minutes), HeadSHA: head}
}

func record(t *testing.T, r *RunSummary, ms ...DeliveryMilestone) {
	t.Helper()
	for _, m := range ms {
		if _, ok := r.RecordMilestone(m); !ok {
			t.Fatalf("milestone %+v rejected", m)
		}
	}
}

func workerStep(stageID string, start, end int) Step {
	s, e := at(start), at(end)
	return Step{StageID: stageID, WorkerID: "coder", StartedAt: &s, FinishedAt: &e, DurationMS: e.Sub(s).Milliseconds(), Status: "success"}
}

func kinds(ms []DeliveryMilestone) []string {
	var out []string
	for _, m := range ms {
		out = append(out, m.Kind)
	}
	return out
}

func TestPRNumber(t *testing.T) {
	cases := map[string]int{
		deliveryPR:                              42,
		"HTTPS://github.com/O/R/pull/7/files?x": 7,
		"https://github.com/o/r/pull/07":        0,
		"https://github.com/o/r/pull/":          0,
		"https://github.com/o/r/issues/5":       0,
		"":                                      0,
	}
	for url, want := range cases {
		if got := PRNumber(url); got != want {
			t.Errorf("PRNumber(%q) = %d, want %d", url, got, want)
		}
	}
}

func TestRecordMilestoneNormalizesAndDeduplicates(t *testing.T) {
	r := RunSummary{PRURL: deliveryPR}
	local := time.FixedZone("local", 3600)
	m, ok := r.RecordMilestone(DeliveryMilestone{Kind: MilestoneReady, Time: at(1).In(local), HeadSHA: " ABC "})
	if !ok || m.PRURL != deliveryPR || m.PR != 42 || m.HeadSHA != "abc" || m.Time.Location() != time.UTC {
		t.Fatalf("recorded = %+v, %v", m, ok)
	}
	rejected := []DeliveryMilestone{
		{Kind: MilestoneReady, Time: at(2), HeadSHA: "abc"},
		{Kind: "human_review", Time: at(2)},
		{Kind: MilestoneApproved},
		{Kind: MilestoneHeadChanged, Time: at(2), HeadSHA: "ABC"},
		{Kind: MilestoneHeadChanged, Time: at(2)},
	}
	for _, m := range rejected {
		if got, ok := r.RecordMilestone(m); ok {
			t.Errorf("accepted %+v", got)
		}
	}
	record(t, &r, milestone(MilestoneHeadChanged, 3, "def"), milestone(MilestoneMerged, 4, ""))
	for _, m := range []DeliveryMilestone{milestone(MilestoneMerged, 5, ""), milestone(MilestoneClosed, 5, ""), milestone(MilestoneReady, 5, "def")} {
		if got, ok := r.RecordMilestone(m); ok {
			t.Errorf("accepted %+v after merge", got)
		}
	}
	other := milestone(MilestoneReady, 6, "fff")
	other.PRURL = deliveryOther
	record(t, &r, other)
	if got := kinds(r.DeliveryMilestones); !slices.Equal(got, []string{MilestoneReady, MilestoneHeadChanged, MilestoneMerged, MilestoneReady}) {
		t.Errorf("milestones = %v", got)
	}
	if last := r.DeliveryMilestones[3]; last.PR != 43 || last.PRURL != deliveryOther {
		t.Errorf("other PR identity = %+v", last)
	}
}

func TestRecordMilestoneBoundsHistory(t *testing.T) {
	r := RunSummary{PRURL: deliveryPR}
	shared := make([]DeliveryMilestone, 0, MaxDeliveryMilestones+1)
	for i := 0; len(shared) < MaxDeliveryMilestones; i++ {
		kind := MilestoneReady
		if i%2 == 1 {
			kind = MilestoneRepairStarted
		}
		shared = append(shared, DeliveryMilestone{Kind: kind, Time: at(i), PRURL: deliveryPR, PR: 42})
	}
	r.DeliveryMilestones = shared
	alias := shared[:len(shared):cap(shared)]
	record(t, &r, milestone(MilestoneReady, 1000, ""))
	if len(r.DeliveryMilestones) != MaxDeliveryMilestones || !r.DeliveryMilestones[len(r.DeliveryMilestones)-1].Time.Equal(at(1000)) {
		t.Fatalf("bounded history = %d entries, last %+v", len(r.DeliveryMilestones), r.DeliveryMilestones[len(r.DeliveryMilestones)-1])
	}
	if !alias[0].Time.Equal(at(0)) {
		t.Errorf("bounding mutated a shared history: %+v", alias[0])
	}
}

func TestReadyWaitExcludesRepairAndInvalidatesApproval(t *testing.T) {
	r := RunSummary{PRURL: deliveryPR}
	record(t, &r, milestone(MilestoneApproved, 0, "aaa"), milestone(MilestoneReady, 0, "aaa"))
	if got, ok := r.CurrentApproval(); !ok || got.HeadSHA != "aaa" || got.PR != 42 {
		t.Fatalf("approval before repair = %+v, %v", got, ok)
	}
	record(t, &r, milestone(MilestoneRepairStarted, 10, "aaa"))
	r.Steps = append(r.Steps, workerStep(StageIDConflictRepair, 11, 19))
	record(t, &r, milestone(MilestoneHeadChanged, 19, "bbb"), milestone(MilestoneReady, 20, "bbb"), milestone(MilestoneMerged, 25, ""))
	finished := at(26)
	r.FinishedAt = &finished
	if got := r.ReadyWait(at(90)); got != 15*time.Minute {
		t.Errorf("ready wait = %v, want 15m", got)
	}
	want := []Interval{{Start: at(0), End: at(10)}, {Start: at(20), End: at(25)}}
	if got := r.ReadyIntervals(at(90)); !reflect.DeepEqual(got, want) {
		t.Errorf("ready intervals = %+v, want %+v", got, want)
	}
	if got, ok := r.CurrentApproval(); ok {
		t.Errorf("approval for the old head survived the new head: %+v", got)
	}
}

func TestReadyWaitWithoutHandoffExcludesWorkerAndQuotaTime(t *testing.T) {
	r := RunSummary{PRURL: deliveryPR}
	record(t, &r, milestone(MilestoneReady, 0, "aaa"))
	repair := workerStep(StageIDConflictRepair, 12, 15)
	repair.WaitMS = (2 * time.Minute).Milliseconds()
	overlap := workerStep("fix", 14, 16)
	r.Steps = []Step{repair, overlap, {StageID: StageIDMergeWait, WorkerID: WorkerHost, StartedAt: ptr(at(0)), FinishedAt: ptr(at(30))}, {StageID: "review", WorkerID: "reviewer"}}
	if got := r.ReadyWait(at(30)); got != 24*time.Minute {
		t.Errorf("open ready wait at snapshot = %v, want 24m", got)
	}
	if got := r.ReadyWait(at(40)); got != 34*time.Minute {
		t.Errorf("open ready wait advances with the snapshot: %v", got)
	}
	if got := (&RunSummary{}).ReadyWait(at(40)); got != 0 {
		t.Errorf("ready wait without evidence = %v", got)
	}
}

func TestUnionDurationMergesOverlaps(t *testing.T) {
	in := []Interval{
		{Start: at(5), End: at(15)},
		{Start: at(0), End: at(10)},
		{Start: at(20), End: at(20)},
		{Start: at(30), End: at(25)},
		{Start: at(15), End: at(16)},
	}
	if got := UnionDuration(in); got != 16*time.Minute {
		t.Errorf("union = %v, want 16m", got)
	}
	if got := MergeIntervals(in); len(got) != 1 || !got[0].Start.Equal(at(0)) || !got[0].End.Equal(at(16)) {
		t.Errorf("merged = %+v", got)
	}
}

func TestFailureAttribution(t *testing.T) {
	cases := []struct {
		name      string
		status    Status
		stage     Stage
		steps     []Step
		cause     string
		failStage Stage
	}{
		{"succeeded", StatusSucceeded, StageCoding, nil, "", ""},
		{"running", StatusRunning, StageCoding, nil, "", ""},
		{"preparation", StatusFailed, StagePreparingWorktree, nil, RetryCausePreparation, StagePreparingWorktree},
		{"interrupted", StatusInterrupted, StageReviewing, nil, RetryCauseInterruption, StageReviewing},
		{"quota", StatusFailed, StageCoding, []Step{{WorkerID: "coder", StageID: "implementation", Status: StepStatusQuota}}, RetryCauseQuota, StageCoding},
		{"worker error", StatusFailed, StageCoding, []Step{{WorkerID: "coder", StageID: "implementation", Status: StepStatusError}}, RetryCauseWorkerFailure, StageCoding},
		{"worker failed", StatusFailed, StageCoding, []Step{{WorkerID: "coder", StageID: "implementation", Status: StepStatusFailed}}, RetryCauseWorkerFailure, StageCoding},
		{"canceled worker", StatusFailed, StageCoding, []Step{{WorkerID: "coder", StageID: "implementation", Status: StepStatusCanceled}}, RetryCauseInterruption, StageCoding},
		{"conflict", StatusFailed, StageFixing, []Step{{WorkerID: "coder", StageID: StageIDConflictRepair, Status: "success"}}, RetryCauseConflict, StageFixing},
		{"review feedback", StatusEscalated, StageReviewing, []Step{{WorkerID: "reviewer", StageID: "review", Status: StepStatusChangesRequested}}, RetryCauseReviewFeedback, StageReviewing},
		{"host step ignored", StatusFailed, StageWaitingMerge, []Step{{WorkerID: "coder", StageID: "implementation", Status: StepStatusQuota}, {WorkerID: WorkerHost, StageID: StageIDMergeWait, Status: "failed"}}, RetryCauseQuota, StageWaitingMerge},
		{"unknown after success", StatusFailed, StagePublishingPR, []Step{{WorkerID: "coder", StageID: "implementation", Status: "success"}}, RetryCauseUnknown, StagePublishingPR},
		{"unknown without steps", StatusFailed, StagePublishingPR, nil, RetryCauseUnknown, StagePublishingPR},
		{"terminal stage unknown", StatusFailed, StageFailed, nil, RetryCauseUnknown, ""},
	}
	for _, tc := range cases {
		r := RunSummary{Stage: tc.stage, Steps: tc.steps}
		cause, stage := FailureAttribution(&r, tc.status)
		if cause != tc.cause || stage != tc.failStage {
			t.Errorf("%s: attribution = %q %q, want %q %q", tc.name, cause, stage, tc.cause, tc.failStage)
		}
	}
}

func (h *cycleHarness) fail(r RunSummary, status Status) {
	h.t.Helper()
	r.FailureCause, r.FailureStage = FailureAttribution(&r, status)
	stage := StageFailed
	if status == StatusEscalated {
		stage = StageEscalated
	}
	h.finish(r, status, stage, string(status))
}

func (h *cycleHarness) snapshotRun(id string) RunSummary {
	h.t.Helper()
	var got RunSummary
	waitFor(h.t, h.w, "run "+id, func(s *Snapshot) bool {
		for _, r := range append(slices.Clone(s.Active), s.Recent...) {
			if r.RunID == id {
				got = r
				return true
			}
		}
		return false
	})
	return got
}

func TestRetryAfterPreparationFailureKeepsCategoryWithoutUsage(t *testing.T) {
	h := newCycleHarness(t)
	failed := h.begin(issueRun(7))
	h.fail(failed, StatusFailed)
	retry := h.begin(issueRun(7))
	retry.Steps = []Step{identityStep("implementation", 1, 0, "success")}
	h.update(retry)
	h.finish(retry, StatusSucceeded, StageCompleted, SummaryMerged)

	got := h.read(failed.RunID)
	if got.FailureCause != RetryCausePreparation || got.FailureStage != StagePreparingWorktree || got.RetryCause != "" {
		t.Errorf("failed run attribution = %q %q retry %q", got.FailureCause, got.FailureStage, got.RetryCause)
	}
	if len(got.Steps) != 0 || got.Summary != string(StatusFailed) {
		t.Errorf("failed run invented work or kept raw text: %+v", got)
	}
	agg := Aggregate([]RunSummary{got}, t0)
	if agg.Usage.Steps != 0 || agg.Usage.InputTokens.Total != nil || agg.Usage.CostUSD.Total != nil {
		t.Errorf("failed run usage = %+v", agg.Usage)
	}
	next := h.read(retry.RunID)
	if next.CycleID != got.CycleID || next.RetryCause != RetryCausePreparation || next.RetryStage != StagePreparingWorktree {
		t.Errorf("retry = cycle %q cause %q stage %q, want cycle %q", next.CycleID, next.RetryCause, next.RetryStage, got.CycleID)
	}
	if next.Steps[0].RetryCause != "" {
		t.Errorf("first execution in a run marked as retry: %+v", next.Steps[0])
	}
}

func TestRetryWithoutKnownCauseStaysUnknown(t *testing.T) {
	h := newCycleHarness(t)
	legacy := h.begin(issueRun(8))
	h.finish(legacy, StatusFailed, StageFailed, "failed")
	retry := h.begin(issueRun(8))
	got := h.snapshotRun(retry.RunID)
	if got.RetryCause != RetryCauseUnknown || got.RetryStage != "" {
		t.Errorf("retry without cause = %q %q", got.RetryCause, got.RetryStage)
	}
	retry.Steps = []Step{{StageID: "implementation", WorkerID: "coder", Attempt: 1}, {StageID: "implementation", WorkerID: "coder", Attempt: 2}}
	h.update(retry)
	got = h.active(retry.RunID, 2)
	if got.RetryCause != RetryCauseUnknown || got.Steps[1].RetryCause != RetryCauseUnknown || got.Steps[1].StartedAt != nil || got.Steps[1].FinishedAt != nil {
		t.Errorf("unknown step retry = %+v", got.Steps[1])
	}
}

func TestRetryCausesAcrossRunsAndRestart(t *testing.T) {
	h := newCycleHarness(t)
	quota := h.begin(issueRun(9))
	quota.Stage = StageCoding
	quota.Steps = []Step{{StageID: "implementation", WorkerID: "coder", Attempt: 1, Status: StepStatusQuota}}
	h.update(quota)
	h.fail(quota, StatusFailed)

	interrupted := h.begin(issueRun(9))
	interrupted.Stage = StageReviewing
	h.update(interrupted)
	h.restart()
	recovered := h.read(interrupted.RunID)
	if recovered.Status != StatusInterrupted || recovered.FailureCause != RetryCauseInterruption || recovered.FailureStage != StageReviewing ||
		recovered.RetryCause != RetryCauseQuota || recovered.RetryStage != StageCoding {
		t.Errorf("recovered run = status %s failure %q %q retry %q %q", recovered.Status, recovered.FailureCause, recovered.FailureStage, recovered.RetryCause, recovered.RetryStage)
	}

	after := h.begin(issueRun(9))
	if got := h.snapshotRun(after.RunID); got.RetryCause != RetryCauseInterruption || got.RetryStage != StageReviewing {
		t.Errorf("retry after restart = %q %q", got.RetryCause, got.RetryStage)
	}
	after.PRURL = cyclePR1
	h.fail(after, StatusEscalated)

	resume := h.begin(RunSummary{Kind: KindResume, BlueprintID: BlueprintIssue, IssueNumber: 9, PRURL: cyclePR1, Stage: StageReviewing})
	if got := h.snapshotRun(resume.RunID); got.RetryCause != RetryCauseManual || got.RetryStage != StagePreparingWorktree {
		t.Errorf("resume retry = %q %q", got.RetryCause, got.RetryStage)
	}
	resume.Stage = StageWaitingMerge
	h.update(resume)
	h.finish(resume, StatusSucceeded, StageCompleted, "conflict repair finished")
	repair := h.begin(RunSummary{Kind: KindIssue, BlueprintID: BlueprintIssue, IssueNumber: 9, PRURL: cyclePR1, Stage: StageFixing})
	if got := h.snapshotRun(repair.RunID); got.RetryCause != "" || got.RetryStage != "" {
		t.Errorf("work after a successful run marked as retry: %q %q", got.RetryCause, got.RetryStage)
	}
}

func TestStepRetryCauses(t *testing.T) {
	h := newCycleHarness(t)
	r := h.begin(issueRun(11))
	r.Steps = []Step{
		{StageID: "implementation", WorkerID: "coder", Attempt: 1, Status: StepStatusQuota},
		{StageID: "implementation", WorkerID: "coder", Attempt: 2, Status: StepStatusError},
		{StageID: "implementation", WorkerID: "coder", Attempt: 3, Status: "success"},
		{StageID: "review", WorkerID: "reviewer", Attempt: 1, Round: 1, Status: StepStatusChangesRequested},
		{StageID: "fix", WorkerID: "coder", Attempt: 1, Round: 1, Status: "success"},
		{StageID: "review", WorkerID: "reviewer", Attempt: 2, Round: 2, Status: "approve"},
		{StageID: StageIDConflictRepair, WorkerID: "coder", Attempt: 1, Status: StepStatusCanceled},
		{StageID: StageIDConflictRepair, WorkerID: "coder", Attempt: 2, Status: "success"},
		{StageID: "review", WorkerID: "reviewer", Attempt: 3, Round: 2, Status: "approve"},
		{StageID: StageIDMergeWait, WorkerID: WorkerHost, Attempt: 1, Status: "released"},
		{StageID: StageIDMergeWait, WorkerID: WorkerHost, Attempt: 2, Status: "repair"},
		{StageID: StageIDConflictRepair, WorkerID: "coder", Attempt: 3, Status: "success"},
	}
	h.update(r)
	got := h.active(r.RunID, len(r.Steps))
	var causes []string
	for _, s := range got.Steps {
		causes = append(causes, s.RetryCause)
	}
	want := []string{"", RetryCauseQuota, RetryCauseWorkerFailure, "", "", "", "", RetryCauseInterruption, RetryCauseConflict, "", "", ""}
	if !slices.Equal(causes, want) {
		t.Errorf("step retry causes = %q, want %q", causes, want)
	}
}

func TestDeliveryFieldsRoundTripAndPreviousReader(t *testing.T) {
	s, _ := openTest(t)
	r := identitySummary()
	r.FailureCause, r.FailureStage = RetryCauseQuota, StageArchiving
	r.RetryCause, r.RetryStage = RetryCausePreparation, StagePreparingWorktree
	r.Steps[0].RetryCause = RetryCauseWorkerFailure
	local := time.FixedZone("local", -7200)
	r.DeliveryMilestones = []DeliveryMilestone{{Kind: MilestoneReady, Time: t0.In(local), PRURL: deliveryPR, PR: 42, HeadSHA: "abc"}}
	written, err := s.StartRun(r, t0)
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.ReadSummary(written.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if got.FailureCause != RetryCauseQuota || got.FailureStage != StageArchiving || got.RetryCause != RetryCausePreparation ||
		got.RetryStage != StagePreparingWorktree || got.Steps[0].RetryCause != RetryCauseWorkerFailure {
		t.Errorf("attribution round trip = %+v", got)
	}
	if len(got.DeliveryMilestones) != 1 || got.DeliveryMilestones[0].Time.Location() != time.UTC || !got.DeliveryMilestones[0].Time.Equal(t0) || got.DeliveryMilestones[0].PR != 42 {
		t.Errorf("milestones round trip = %+v", got.DeliveryMilestones)
	}
	dir, _ := s.RunDir(written.RunID)
	data, err := os.ReadFile(filepath.Join(dir, SummaryFileName))
	if err != nil {
		t.Fatal(err)
	}
	if old, err := readWithPreviousReader(data); err != nil || old.SchemaVersion != SchemaVersion || old.RunID != written.RunID {
		t.Errorf("previous reader = %+v, %v", old, err)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal([]byte(legacySummaryJSON), &raw); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"failure_cause", "retry_cause", "delivery_milestones"} {
		if _, ok := raw[key]; ok {
			t.Errorf("legacy fixture already has %s", key)
		}
	}
	writeRawSummary(t, s, "legacy-1", legacySummaryJSON)
	legacy, err := s.ReadSummary("legacy-1")
	if err != nil {
		t.Fatal(err)
	}
	if legacy.FailureCause != "" || legacy.RetryCause != "" || legacy.DeliveryMilestones != nil || legacy.ReadyWait(t0) != 0 {
		t.Errorf("legacy run invented attribution: %+v", legacy)
	}
}

func TestWriterClonesDeliveryMilestones(t *testing.T) {
	be := newFakeBackend()
	w, _ := newFakeWriter(t, be, WriterOptions{})
	r, err := w.Begin(RunSummary{Kind: KindIssue, IssueNumber: 3, PRURL: deliveryPR, Stage: StageWaitingMerge})
	if err != nil {
		t.Fatal(err)
	}
	m, _ := r.RecordMilestone(milestone(MilestoneReady, 1, "abc"))
	w.Update(r, &Event{Type: EventMilestone, Milestone: &m})
	snap := waitFor(t, w, "milestone", func(s *Snapshot) bool { return len(s.Active) == 1 && len(s.Active[0].DeliveryMilestones) == 1 })
	r.DeliveryMilestones[0].HeadSHA = "caller"
	m.HeadSHA = "caller"
	snap.Active[0].DeliveryMilestones[0].HeadSHA = "reader"
	w.Progress(r.RunID, "next", 1)
	next := waitFor(t, w, "progress", func(s *Snapshot) bool { return s != snap && len(s.Active) == 1 && s.Active[0].CurrentTurn == 1 })
	if got := next.Active[0].DeliveryMilestones[0]; got.HeadSHA != "abc" || got.PR != 42 {
		t.Errorf("writer milestone mutated: %+v", got)
	}
	var logged []DeliveryMilestone
	be.set(func(f *fakeBackend) {
		for _, e := range f.events[r.RunID] {
			if e.Type == EventMilestone && e.Milestone != nil {
				logged = append(logged, *e.Milestone)
			}
		}
	})
	if len(logged) != 1 || logged[0].HeadSHA != "abc" || logged[0].Kind != MilestoneReady {
		t.Errorf("logged milestones = %+v", logged)
	}
}

func taskOutcome(s *Snapshot, runID string) (CycleOutcome, bool) {
	for _, group := range [][]CycleOutcome{s.Tasks.Active, s.Tasks.Waiting, s.Tasks.History} {
		for _, c := range group {
			if slices.Contains(c.RunIDs, runID) {
				return c, true
			}
		}
	}
	return CycleOutcome{}, false
}

func waitOutcome(t *testing.T, w *Writer, runID string, want TaskStatus) CycleOutcome {
	t.Helper()
	var got CycleOutcome
	waitFor(t, w, "outcome of "+runID, func(s *Snapshot) bool {
		c, ok := taskOutcome(s, runID)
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
	if got, ok := taskOutcome(w.Snapshot(), r.RunID); !ok || got.Status != TaskSucceeded || got.Reason != DeliveryMerged {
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
	if got, _ := taskOutcome(w.Snapshot(), issue.RunID); got.Status != TaskFailed {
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
	if got, ok := taskOutcome(w.Snapshot(), r.RunID); !ok || got.Status != TaskSucceeded || got.Inferred {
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
		got, ok := taskOutcome(snap, id)
		if !ok || got.Status != want || !got.Inferred {
			t.Errorf("%s = %+v, want inferred %s", id, got, want)
		}
	}
	if got, _ := taskOutcome(snap, "legacy-archive"); len(got.RunIDs) != 2 {
		t.Errorf("legacy repair group = %v, want it joined to the archive", got.RunIDs)
	}
	if snap.Tasks.Counts != (TaskCounts{Total: 4, Succeeded: 1, Waiting: 2, Unknown: 1}) {
		t.Errorf("task counts = %+v", snap.Tasks.Counts)
	}
	if stored, err := h.s.ReadSummary("legacy-merged"); err != nil || stored.CycleID != "" || stored.Delivery != nil {
		t.Errorf("legacy summary rewritten: %+v %v", stored, err)
	}
}
