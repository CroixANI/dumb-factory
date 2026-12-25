package store

import (
	"strconv"
	"strings"
	"testing"
	"time"
)

const (
	railPR   = "https://github.com/o/r/pull/42"
	railHead = "1111111111111111111111111111111111111111"
	railNext = "2222222222222222222222222222222222222222"
)

var railT0 = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

func railAt(minute int) time.Time { return railT0.Add(time.Duration(minute) * time.Minute) }

func railStep(stageID string, attempt, round, start, end int, status string) Step {
	s, f := railAt(start), railAt(end)
	worker := "coder"
	if stageID == reviewStageID {
		worker = "reviewer"
	}
	if stageID == StageIDMergeWait {
		worker = WorkerHost
	}
	return Step{
		StageID: stageID, Attempt: attempt, Round: round, WorkerID: worker, Role: stageID, Provider: "claude", Model: "opus",
		StartedAt: &s, FinishedAt: &f, DurationMS: f.Sub(s).Milliseconds(), Status: status, CostUSD: ptr(0.5),
	}
}

func railActive(stageID string, attempt, round, start int) *Step {
	s := railStep(stageID, attempt, round, start, start, StepStatusRunning)
	s.FinishedAt, s.DurationMS, s.CostUSD = nil, 0, nil
	return &s
}

func railMove(stage Stage, stageID string, minute int) StageTransition {
	return StageTransition{Time: railAt(minute), Stage: stage, StageID: stageID, Outcome: StatusRunning}
}

func railMark(kind string, minute int, head string) DeliveryMilestone {
	return DeliveryMilestone{Kind: kind, Time: railAt(minute), PRURL: railPR, PR: 42, HeadSHA: head}
}

func railIssueRun(id string, seq int) RunSummary {
	return RunSummary{
		RunID: id, CycleID: "cycle-7", RunSequence: seq, Repository: "o/r", Kind: KindIssue, IssueNumber: 7,
		IssueTitle: "Build projections", BlueprintID: BlueprintIssue, Slot: 1, Status: StatusRunning,
		StartedAt: railAt(0), UpdatedAt: railAt(0),
	}
}

func railArchiveRun(id string) RunSummary {
	return RunSummary{
		RunID: id, CycleID: "cycle-archive", RunSequence: 1, Repository: "o/r", Kind: KindArchive,
		ArchiveChange: "change-a", ArchiveChanges: []string{"change-a"}, Milestone: "release/0.0.10", MilestoneNumber: 3,
		BlueprintID: BlueprintArchive, Slot: 2, Status: StatusRunning, StartedAt: railAt(0), UpdatedAt: railAt(0),
	}
}

func railFinish(r *RunSummary, status Status, minute int) {
	f := railAt(minute)
	r.Status, r.FinishedAt, r.UpdatedAt = status, &f, f
}

func reduceOne(t *testing.T, runs ...RunSummary) CycleOutcome {
	t.Helper()
	out := ReduceCycles(runs, nil, railAt(500))
	if len(out) != 1 {
		t.Fatalf("got %d cycles, want 1: %+v", len(out), out)
	}
	return out[0]
}

func railText(r StageRail) string {
	parts := make([]string, 0, len(r.Stages))
	for _, s := range r.Stages {
		p := string(s.Key) + ":" + string(s.State)
		if s.Count > 0 {
			p += "(" + strconv.Itoa(s.Count) + ")"
		}
		parts = append(parts, p)
	}
	return strings.Join(parts, " ")
}

func wantRail(t *testing.T, c CycleOutcome, want string, active RailStageKey) {
	t.Helper()
	if got := railText(c.Rail); got != want {
		t.Errorf("rail = %q\nwant   %q", got, want)
	}
	if c.Rail.Active != active {
		t.Errorf("active = %q, want %q", c.Rail.Active, active)
	}
}

func codingRun() RunSummary {
	r := railIssueRun("run-1", 1)
	r.Stage = StageCoding
	r.StageTransitions = []StageTransition{
		railMove(StagePreparingWorktree, "", 0),
		railMove(StageCoding, implementationStageID, 1),
	}
	r.ActiveStep = railActive(implementationStageID, 1, 0, 1)
	return r
}

func fixRun() RunSummary {
	r := codingRun()
	r.ActiveStep = nil
	r.PRURL, r.Branch = railPR, "work/issue-7"
	r.Steps = []Step{
		railStep(implementationStageID, 1, 0, 1, 10, "success"),
		railStep(reviewStageID, 1, 1, 12, 15, StepStatusChangesRequested),
	}
	r.StageTransitions = append(r.StageTransitions,
		railMove(StagePublishingPR, "", 10),
		railMove(StageReviewing, reviewStageID, 12),
		railMove(StageFixing, fixStageID, 16),
	)
	r.DeliveryMilestones = []DeliveryMilestone{railMark(MilestonePublished, 11, railHead)}
	r.ActiveStep = railActive(fixStageID, 1, 1, 16)
	r.Stage = StageFixing
	return r
}

func secondReviewRun() RunSummary {
	r := fixRun()
	r.ActiveStep = nil
	r.Steps = append(r.Steps,
		railStep(fixStageID, 1, 1, 16, 20, "success"),
		railStep(reviewStageID, 2, 2, 21, 22, StepStatusFailed),
	)
	r.StageTransitions = append(r.StageTransitions,
		railMove(StageReviewing, reviewStageID, 21),
		StageTransition{Time: railAt(23), Stage: StageReviewing, StageID: reviewStageID, Attempt: 3, Outcome: StatusRunning},
	)
	r.DeliveryMilestones = append(r.DeliveryMilestones, railMark(MilestoneHeadChanged, 20, railNext))
	r.ActiveStep = railActive(reviewStageID, 3, 2, 23)
	r.Stage = StageReviewing
	return r
}

func railReadyRun() RunSummary {
	r := secondReviewRun()
	r.ActiveStep = nil
	r.Steps = append(r.Steps, railStep(reviewStageID, 3, 2, 23, 25, "approve"))
	r.DeliveryMilestones = append(r.DeliveryMilestones,
		railMark(MilestoneApproved, 25, railNext),
		railMark(MilestoneReady, 26, railNext),
	)
	r.StageTransitions = append(r.StageTransitions,
		StageTransition{Time: railAt(26), Stage: StageWaitingMerge, StageID: StageIDMergeWait, Attempt: 1, Reason: ReasonReady, Outcome: StatusRunning},
	)
	r.SlotTransitions = []SlotTransition{{Time: railAt(0), Slot: 1}, {Time: railAt(26), Slot: 0}}
	r.Stage = StageWaitingMerge
	r.UpdatedAt = railAt(26)
	return r
}

func TestRailInitialCodingShowsFixedIssueStagesWithoutCounters(t *testing.T) {
	c := reduceOne(t, codingRun())
	wantRail(t, c, "prepare:done code:active pr:pending review:pending ready:pending merge:pending", RailCode)
	if c.Rail.Workflow != KindIssue || c.Rail.Outcome != "" || c.Rail.Repair != "" {
		t.Errorf("rail = %+v, want running issue rail without outcome or repair", c.Rail)
	}
	if c.Steps != (StepCounts{Started: 1, Active: 1, CodePasses: 1}) {
		t.Errorf("steps = %+v", c.Steps)
	}
	if c.Title != "Build projections" || c.IssueURL != "https://github.com/o/r/issues/7" {
		t.Errorf("title %q issue url %q", c.Title, c.IssueURL)
	}
	if a := c.Attempts[0].Active; a == nil || a.StageID != implementationStageID || a.Status != StepStatusRunning {
		t.Fatalf("active execution = %+v", a)
	}
	if c.Usage.Steps != 0 {
		t.Errorf("active execution counted in usage: %+v", c.Usage)
	}
}

func TestRailRequestedFixKeepsReviewActiveAndCountsCode(t *testing.T) {
	c := reduceOne(t, fixRun())
	wantRail(t, c, "prepare:done code:done(2) pr:done review:active ready:pending merge:pending", RailReview)
	if c.Rail.Repair != RepairReviewFeedback {
		t.Errorf("repair = %q, want review feedback", c.Rail.Repair)
	}
	if c.Steps.ChangeRequests != 1 || c.Steps.ReviewRounds != 1 || c.Steps.CodePasses != 2 {
		t.Errorf("steps = %+v", c.Steps)
	}
	if c.Branch != "work/issue-7" {
		t.Errorf("branch = %q", c.Branch)
	}
}

func TestRailSecondReviewWithRetryCountsLogicalRounds(t *testing.T) {
	c := reduceOne(t, secondReviewRun())
	wantRail(t, c, "prepare:done code:done(2) pr:done review:active(2) ready:pending merge:pending", RailReview)
	if c.Rail.Repair != "" {
		t.Errorf("repair = %q after review restarted", c.Rail.Repair)
	}
	if c.Steps != (StepCounts{Started: 5, Finished: 4, Active: 1, CodePasses: 2, ReviewRounds: 2, ChangeRequests: 1}) {
		t.Errorf("steps = %+v", c.Steps)
	}
	if c.Executions != 5 || len(c.Attempts[0].Steps) != 4 {
		t.Errorf("executions %d, finished attempts %d", c.Executions, len(c.Attempts[0].Steps))
	}
}

func TestRailWaitingForMergeKeepsCountsAfterSlotRelease(t *testing.T) {
	c := reduceOne(t, railReadyRun())
	if c.Status != TaskWaiting {
		t.Fatalf("status = %q, want waiting", c.Status)
	}
	wantRail(t, c, "prepare:done code:done(2) pr:done review:done(2) ready:done merge:active", RailMerge)
}

func TestRailIssueConflictAfterReadyResetsReadyAndMerge(t *testing.T) {
	r := railReadyRun()
	r.DeliveryMilestones = append(r.DeliveryMilestones, railMark(MilestoneRepairStarted, 40, railNext))
	r.StageTransitions = append(r.StageTransitions,
		StageTransition{Time: railAt(40), Stage: StageFixing, Reason: RetryCauseConflict, Outcome: StatusRunning},
		railMove(StageFixing, StageIDConflictRepair, 41),
	)
	r.SlotTransitions = append(r.SlotTransitions, SlotTransition{Time: railAt(40), Slot: 1})
	r.Steps = append(r.Steps, railStep(StageIDMergeWait, 1, 0, 26, 40, "repair"))
	r.ActiveStep = railActive(StageIDConflictRepair, 1, 0, 41)
	r.Stage = StageFixing

	c := reduceOne(t, r)
	wantRail(t, c, "prepare:done code:active(3) pr:done review:done(2) ready:pending merge:pending", RailCode)
	if c.Rail.Repair != RepairConflict {
		t.Errorf("repair = %q, want conflict", c.Rail.Repair)
	}

	r.ActiveStep = nil
	r.Steps = append(r.Steps, railStep(StageIDConflictRepair, 1, 0, 41, 45, "success"))
	r.DeliveryMilestones = append(r.DeliveryMilestones, railMark(MilestoneHeadChanged, 45, railHead))
	r.StageTransitions = append(r.StageTransitions, railMove(StageReviewing, reviewStageID, 46))
	r.ActiveStep = railActive(reviewStageID, 1, 1, 46)
	r.Stage = StageReviewing
	c = reduceOne(t, r)
	wantRail(t, c, "prepare:done code:done(3) pr:done review:active(3) ready:pending merge:pending", RailReview)
}

func TestRailArchiveConflictCountsArchiveAndKeepsMergePending(t *testing.T) {
	r := railArchiveRun("archive-1")
	r.PRURL = railPR
	r.Steps = []Step{railStep(archiveStageID, 1, 0, 1, 5, "success")}
	r.StageTransitions = []StageTransition{
		railMove(StagePreparingWorktree, "", 0),
		railMove(StageArchiving, archiveStageID, 1),
		railMove(StagePublishingPR, "", 5),
		{Time: railAt(7), Stage: StageWaitingMerge, StageID: StageIDMergeWait, Attempt: 1, Outcome: StatusRunning},
	}
	r.DeliveryMilestones = []DeliveryMilestone{railMark(MilestonePublished, 6, railHead), railMark(MilestoneReady, 6, railHead)}
	c := reduceOne(t, r)
	wantRail(t, c, "prepare:done archive:done pr:done merge:active", RailMerge)

	r.DeliveryMilestones = append(r.DeliveryMilestones, railMark(MilestoneRepairStarted, 20, railHead))
	r.Steps = append(r.Steps,
		railStep(StageIDMergeWait, 1, 0, 7, 20, "repair"),
		railStep(StageIDConflictRepair, 1, 0, 21, 22, StepStatusFailed),
	)
	r.StageTransitions = append(r.StageTransitions,
		railMove(StageArchiving, StageIDConflictRepair, 21),
		StageTransition{Time: railAt(23), Stage: StageArchiving, StageID: StageIDConflictRepair, Attempt: 2, Outcome: StatusRunning},
	)
	r.ActiveStep = railActive(StageIDConflictRepair, 2, 0, 23)
	c = reduceOne(t, r)
	wantRail(t, c, "prepare:done archive:active(2) pr:done merge:pending", RailArchive)
	if c.Rail.Repair != RepairConflict {
		t.Errorf("repair = %q", c.Rail.Repair)
	}
	if _, ok := c.Rail.Stage(RailCode); ok {
		t.Error("archive rail has a Code stage")
	}

	r.ActiveStep = nil
	r.Steps = append(r.Steps, railStep(StageIDConflictRepair, 2, 0, 23, 25, "success"))
	r.StageTransitions = append(r.StageTransitions,
		StageTransition{Time: railAt(26), Stage: StageWaitingMerge, StageID: StageIDMergeWait, Attempt: 2, Outcome: StatusRunning})
	c = reduceOne(t, r)
	wantRail(t, c, "prepare:done archive:done(2) pr:done merge:active", RailMerge)

	r.DeliveryMilestones = append(r.DeliveryMilestones, railMark(MilestoneMerged, 30, ""))
	r.Delivery = &DeliveryEvidence{Kind: DeliveryMerged, At: railAt(30), PRURL: railPR}
	r.Stage = StageCompleted
	railFinish(&r, StatusSucceeded, 30)
	c = reduceOne(t, r)
	wantRail(t, c, "prepare:done archive:done(2) pr:done merge:done", "")
	if c.Rail.Outcome != TaskSucceeded || c.Rail.LastStage != RailMerge {
		t.Errorf("outcome %q last %q", c.Rail.Outcome, c.Rail.LastStage)
	}
}

func TestRailArchiveNoWorkSkipsPublication(t *testing.T) {
	r := railArchiveRun("archive-1")
	r.Steps = []Step{railStep(archiveStageID, 1, 0, 1, 5, "success")}
	r.StageTransitions = []StageTransition{railMove(StagePreparingWorktree, "", 0), railMove(StageArchiving, archiveStageID, 1)}
	r.Delivery = &DeliveryEvidence{Kind: DeliveryNoWork, At: railAt(6)}
	railFinish(&r, StatusSucceeded, 6)
	c := reduceOne(t, r)
	wantRail(t, c, "prepare:done archive:done pr:skipped merge:skipped", "")
	if c.Rail.Outcome != TaskSucceeded || c.Rail.LastStage != RailArchive {
		t.Errorf("outcome %q last %q", c.Rail.Outcome, c.Rail.LastStage)
	}
}

func TestRailResumePreservesEarlierObservations(t *testing.T) {
	first := fixRun()
	first.ActiveStep = nil
	first.Steps = append(first.Steps, railStep(fixStageID, 1, 1, 16, 18, StepStatusInterrupted))
	first.StageTransitions = append(first.StageTransitions, StageTransition{Time: railAt(18), Stage: StageFixing, Outcome: StatusInterrupted})
	railFinish(&first, StatusInterrupted, 18)

	c := reduceOne(t, first)
	wantRail(t, c, "prepare:done code:done(2) pr:done review:stopped ready:pending merge:pending", "")
	if c.Rail.Outcome != TaskInterrupted || c.Rail.LastStage != RailReview {
		t.Errorf("outcome %q last %q", c.Rail.Outcome, c.Rail.LastStage)
	}

	resumed := railIssueRun("run-2", 2)
	resumed.Kind, resumed.Slot, resumed.PRURL = KindResume, 3, railPR
	resumed.StartedAt, resumed.UpdatedAt = railAt(60), railAt(60)
	resumed.StageTransitions = []StageTransition{railMove(StagePreparingWorktree, "", 60), railMove(StageFixing, fixStageID, 61)}
	resumed.ActiveStep = railActive(fixStageID, 2, 1, 61)
	resumed.ActiveStep.OccurrenceID = "cycle-7/fix/round-1"
	resumed.ActiveStep.Slot = 3
	c = reduceOne(t, first, resumed)
	wantRail(t, c, "prepare:done code:done(2) pr:done review:active ready:pending merge:pending", RailReview)
	if c.Steps.CodePasses != 2 || c.Steps.ReviewRounds != 1 || c.Steps.Active != 1 || c.Steps.Started != 4 {
		t.Errorf("steps = %+v", c.Steps)
	}
	if c.Kind != KindIssue || len(c.Attempts) != 2 || c.Attempts[1].Active == nil {
		t.Errorf("kind %q attempts %+v", c.Kind, c.Attempts)
	}
}

func TestRailRetryAfterFailureRestartsWithoutNewPass(t *testing.T) {
	first := codingRun()
	first.ActiveStep = nil
	first.Steps = []Step{railStep(implementationStageID, 1, 0, 1, 3, StepStatusError)}
	first.Stage = StageFailed
	railFinish(&first, StatusFailed, 3)
	c := reduceOne(t, first)
	wantRail(t, c, "prepare:done code:failed pr:pending review:pending ready:pending merge:pending", "")
	if c.Rail.Outcome != TaskFailed || c.Rail.LastStage != RailCode {
		t.Errorf("outcome %q last %q", c.Rail.Outcome, c.Rail.LastStage)
	}

	retry := railIssueRun("run-2", 2)
	retry.StartedAt = railAt(10)
	retry.StageTransitions = []StageTransition{railMove(StagePreparingWorktree, "", 10), railMove(StageCoding, implementationStageID, 11)}
	retry.ActiveStep = railActive(implementationStageID, 1, 0, 11)
	c = reduceOne(t, first, retry)
	wantRail(t, c, "prepare:done code:active pr:pending review:pending ready:pending merge:pending", RailCode)
	if c.Steps.CodePasses != 1 {
		t.Errorf("code passes = %d, want 1", c.Steps.CodePasses)
	}
}

func TestRailOmitsDisabledReview(t *testing.T) {
	r := codingRun()
	r.ActiveStep = nil
	r.PRURL = railPR
	r.Steps = []Step{railStep(implementationStageID, 1, 0, 1, 10, "success")}
	r.StageTransitions = append(r.StageTransitions,
		railMove(StagePublishingPR, "", 10),
		StageTransition{Time: railAt(12), Stage: StageWaitingMerge, StageID: StageIDMergeWait, Attempt: 1, Outcome: StatusRunning},
	)
	r.DeliveryMilestones = []DeliveryMilestone{railMark(MilestonePublished, 11, railHead), railMark(MilestoneReady, 11, railHead)}
	c := reduceOne(t, r)
	wantRail(t, c, "prepare:done code:done pr:done ready:done merge:active", RailMerge)
}

func TestRailLegacyGapsStayUnknown(t *testing.T) {
	r := RunSummary{
		RunID: "legacy-1", Repository: "o/r", Kind: KindIssue, IssueNumber: 9, PRURL: railPR,
		Status: StatusSucceeded, Stage: StageCompleted, Summary: SummaryMerged, StartedAt: railAt(0), UpdatedAt: railAt(30),
		Steps: []Step{
			{Role: string(StageCoding), Provider: "claude", DurationMS: 1000, Status: "success"},
			{Role: string(StageReviewing), Provider: "codex", DurationMS: 1000, Status: "approve"},
		},
	}
	railFinish(&r, StatusSucceeded, 30)
	c := reduceOne(t, r)
	if !c.Inferred || c.Status != TaskSucceeded {
		t.Fatalf("status %q inferred %v", c.Status, c.Inferred)
	}
	wantRail(t, c, "prepare:unknown code:done pr:unknown review:unknown ready:unknown merge:done", "")
	if c.Steps.CodePasses != 1 || c.Steps.ReviewRounds != 1 || c.Steps.Finished != 2 {
		t.Errorf("steps = %+v", c.Steps)
	}

	bare := RunSummary{RunID: "legacy-2", Kind: KindIssue, IssueNumber: 10, Status: StatusFailed, StartedAt: railAt(0)}
	railFinish(&bare, StatusFailed, 5)
	c = reduceOne(t, bare)
	wantRail(t, c, "prepare:unknown code:unknown pr:unknown review:unknown ready:unknown merge:unknown", "")
	if c.Rail.Outcome != TaskFailed || c.Rail.LastStage != "" || len(c.Transitions) != 0 || c.IssueURL != "" {
		t.Errorf("rail %+v transitions %v issue url %q", c.Rail, c.Transitions, c.IssueURL)
	}
}

func TestRailClosedPRFailsMerge(t *testing.T) {
	r := railReadyRun()
	r.PRClosure = &DeliveryEvidence{Kind: DeliveryClosed, At: railAt(50), PRURL: railPR}
	r.DeliveryMilestones = append(r.DeliveryMilestones, railMark(MilestoneClosed, 50, ""))
	railFinish(&r, StatusFailed, 50)
	c := reduceOne(t, r)
	wantRail(t, c, "prepare:done code:done(2) pr:done review:done(2) ready:done merge:failed", "")
	if c.Rail.Outcome != TaskFailed || c.Rail.LastStage != RailMerge {
		t.Errorf("outcome %q last %q", c.Rail.Outcome, c.Rail.LastStage)
	}
}

func TestRailCIFollowsCurrentHead(t *testing.T) {
	r := secondReviewRun()
	r.CIObservations = []CIObservation{{Time: railAt(12), PRURL: railPR, PR: 42, HeadSHA: railHead, Conclusion: CIPassed}}
	if c := reduceOne(t, r); c.Rail.CI != nil {
		t.Errorf("CI for replaced head = %+v", c.Rail.CI)
	}
	r.CIObservations = append(r.CIObservations, CIObservation{Time: railAt(24), PRURL: railPR, PR: 42, HeadSHA: railNext, Conclusion: CIPending})
	c := reduceOne(t, r)
	if c.Rail.CI == nil || c.Rail.CI.HeadSHA != railNext || c.Rail.CI.Conclusion != CIPending {
		t.Errorf("CI = %+v", c.Rail.CI)
	}
}

func TestTaskProjectionCollectsTransitionsAndRounds(t *testing.T) {
	r := railReadyRun()
	r.ReviewRounds = []ReviewRound{
		{PRURL: railPR, Round: 1, HeadSHA: railHead, StartedAt: railAt(12), UpdatedAt: railAt(15), Outcome: ReviewRoundChangesRequested, Verdict: ReviewVerdictRequestChanges, Findings: 2},
		{PRURL: railPR, Round: 2, HeadSHA: railNext, StartedAt: railAt(21), UpdatedAt: railAt(25), Outcome: ReviewRoundApproved, Verdict: ReviewVerdictApprove},
	}
	c := reduceOne(t, r)
	if len(c.Transitions) != len(r.StageTransitions) || c.Transitions[0].RunID != "run-1" || c.Transitions[0].Stage != StagePreparingWorktree {
		t.Fatalf("transitions = %+v", c.Transitions)
	}
	if len(c.ReviewRounds) != 2 || c.ReviewRounds[1].Round != 2 || c.ReviewRounds[1].RunID != "run-1" {
		t.Fatalf("rounds = %+v", c.ReviewRounds)
	}
	if c.Steps.ChangeRequests != 1 {
		t.Errorf("change requests = %d", c.Steps.ChangeRequests)
	}

	sum := SummarizeTasks([]CycleOutcome{c}, 0)
	got, ok := sum.Cycle("cycle-7")
	if !ok {
		t.Fatal("waiting cycle missing")
	}
	got.Rail.Stages[0].State = RailFailed
	got.Transitions[0].Stage = StageFailed
	got.ReviewRounds[0].Round = 99
	again, _ := sum.Cycle("cycle-7")
	if again.Rail.Stages[0].State != RailDone || again.Transitions[0].Stage != StagePreparingWorktree || again.ReviewRounds[0].Round != 1 {
		t.Error("Cycle returned shared slices")
	}
	cloned := cloneTaskSummary(sum)
	cloned.Waiting[0].Rail.Stages[0].State = RailFailed
	if sum.Waiting[0].Rail.Stages[0].State != RailDone {
		t.Error("cloneTaskSummary shares rail stages")
	}
	if _, ok := sum.Cycle("cycle-missing"); ok {
		t.Error("missing cycle reported as available")
	}
	if _, ok := sum.Cycle(""); ok {
		t.Error("empty cycle id reported as available")
	}
}

func TestProjectSlotsLinksCardsToCyclesAcrossReuse(t *testing.T) {
	waiting := railReadyRun()
	next := codingRun()
	next.RunID, next.CycleID, next.IssueNumber, next.IssueTitle = "run-9", "cycle-9", 9, "Next issue"
	next.ActiveStep.Model = "sonnet"
	next.ProgressNote = "editing files"
	runs := []RunSummary{waiting, next}
	snap := &Snapshot{
		GeneratedAt: railAt(30),
		Active:      []RunSummary{next},
		Waiting:     []RunSummary{waiting},
		Tasks:       SummarizeTasks(ReduceCycles(runs, nil, railAt(30)), 0),
		Availability: []ProviderAvailability{
			{Provider: "claude", Status: ProviderPaused, Slots: []int{1}},
		},
	}
	cards := ProjectSlots(snap, 2)
	if len(cards) != 2 || !cards[0].Busy || cards[1].Busy || cards[1].Slot != 2 {
		t.Fatalf("cards = %+v", cards)
	}
	card := cards[0]
	if card.CycleID != "cycle-9" || card.Title != "Next issue" || card.Workflow != KindIssue ||
		card.Provider != "claude" || card.Model != "sonnet" || card.Activity != "editing files" || card.PausedBy != "claude" {
		t.Errorf("card = %+v", card)
	}
	if card.Rail == nil || railText(*card.Rail) != "prepare:done code:waiting pr:pending review:pending ready:pending merge:pending" {
		t.Errorf("card rail = %+v", card.Rail)
	}
	if c, _ := snap.Tasks.Cycle("cycle-9"); c.Rail.Stages[1].State != RailActive {
		t.Error("paused card rail changed the shared cycle projection")
	}

	waitingCards := ProjectWaiting(snap)
	if len(waitingCards) != 1 {
		t.Fatalf("waiting cards = %+v", waitingCards)
	}
	w := waitingCards[0]
	if w.CycleID != "cycle-7" || w.RunID != "run-1" || w.PRURL != railPR || w.WaitingSince == nil || !w.WaitingSince.Equal(railAt(26)) {
		t.Errorf("waiting card = %+v", w)
	}
	if railText(w.Rail) != "prepare:done code:done(2) pr:done review:done(2) ready:done merge:active" {
		t.Errorf("waiting rail = %s", railText(w.Rail))
	}
	if c, ok := snap.Tasks.Cycle(w.CycleID); !ok || c.Status != TaskWaiting {
		t.Errorf("original cycle = %+v %v", c.Status, ok)
	}
}

func TestProjectSlotsHandlesEmptyAndUnknownCycles(t *testing.T) {
	if cards := ProjectSlots(nil, 2); len(cards) != 2 || cards[0].Busy || cards[1].Slot != 2 {
		t.Errorf("empty cards = %+v", cards)
	}
	if w := ProjectWaiting(nil); w == nil || len(w) != 0 {
		t.Errorf("empty waiting = %+v", w)
	}
	r := codingRun()
	r.CycleID = ""
	cards := ProjectSlots(&Snapshot{Active: []RunSummary{r}}, 1)
	if len(cards) != 1 || cards[0].Rail == nil || cards[0].Rail.Active != RailCode || cards[0].CycleID != "cycle-run-1" {
		t.Errorf("fallback card = %+v", cards)
	}
}

func TestWriterSnapshotCarriesRailAcrossRestart(t *testing.T) {
	h := newCycleHarness(t)
	r := h.begin(issueRun(7))
	started := h.clock()
	r.Stage = StageCoding
	r.RecordTransition(StageTransition{Time: started, Stage: StageCoding, StageID: implementationStageID, Attempt: 1})
	r.ActiveStep = &Step{StageID: implementationStageID, Attempt: 1, WorkerID: "coder", Provider: "claude", StartedAt: &started, Status: StepStatusRunning}
	h.update(r)
	snap := waitFor(t, h.w, "active coding rail", func(s *Snapshot) bool {
		return len(s.Tasks.Active) == 1 && s.Tasks.Active[0].Rail.Active == RailCode
	})
	c := snap.Tasks.Active[0]
	if c.Steps.Active != 1 || c.Steps.Started != 1 || railText(c.Rail) != "prepare:done code:active pr:pending review:pending ready:pending merge:pending" {
		t.Fatalf("active cycle = %s %+v", railText(c.Rail), c.Steps)
	}
	cycleID := c.CycleID

	h.restart()
	snap = waitFor(t, h.w, "interrupted history", func(s *Snapshot) bool { return len(s.Tasks.History) == 1 })
	c, ok := snap.Tasks.Cycle(cycleID)
	if !ok {
		t.Fatalf("cycle %s missing after restart", cycleID)
	}
	if c.Status != TaskInterrupted || c.Rail.LastStage != RailCode || c.Rail.Active != "" {
		t.Errorf("recovered rail = %+v status %q", c.Rail, c.Status)
	}
	if got := railText(c.Rail); got != "prepare:done code:stopped pr:pending review:pending ready:pending merge:pending" {
		t.Errorf("recovered rail = %s", got)
	}
	if c.Steps.Active != 0 || c.Steps.Finished != 1 || c.Steps.CodePasses != 1 {
		t.Errorf("recovered steps = %+v", c.Steps)
	}
}
