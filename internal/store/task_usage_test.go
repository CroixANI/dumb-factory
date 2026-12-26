package store

import (
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"
)

func costStep(stageID string, attempt, start, end int, cost float64) Step {
	s := workerStep(stageID, start, end)
	s.Attempt, s.CostUSD = attempt, ptr(cost)
	return s
}

func cycleRun(id string, seq, start, end int, status Status, pr string, steps ...Step) RunSummary {
	started, finished := at(start), at(end)
	return RunSummary{RunID: id, CycleID: "c", RunSequence: seq, Repository: "o/r", Kind: KindIssue, IssueNumber: 1,
		Status: status, Stage: StageFailed, PRURL: pr, StartedAt: started, UpdatedAt: finished, FinishedAt: &finished, Steps: steps}
}

func prUsage(t *testing.T, c CycleOutcome, number int) PRUsage {
	t.Helper()
	for _, p := range c.PRs {
		if p.Number == number {
			return p
		}
	}
	t.Fatalf("PR %d missing from %+v", number, c.PRs)
	return PRUsage{}
}

func reconcile(t *testing.T, name string, total Usage, parts ...Usage) {
	t.Helper()
	var sum Usage
	for _, p := range parts {
		sum.merge(p)
	}
	if got, want := jsonString(t, sum), jsonString(t, total); got != want {
		t.Errorf("%s parts = %s, want %s", name, got, want)
	}
}

func TestTaskUsageSplitsPRsAndUnattributedSpend(t *testing.T) {
	first := cycleRun("r1", 1, 0, 10, StatusFailed, cyclePR1, costStep("implementation", 1, 0, 5, 1))
	first.PRClosure = &DeliveryEvidence{Kind: DeliveryClosed, At: at(12), PRURL: cyclePR1}
	early := cycleRun("r2", 2, 20, 30, StatusFailed, "", costStep("implementation", 1, 20, 25, 1.5), costStep("implementation", 2, 25, 28, 0.5))
	second := cycleRun("r3", 3, 40, 60, StatusSucceeded, cyclePR2, costStep("implementation", 1, 40, 45, 1))
	second.Stage, second.Summary = StageCompleted, SummaryMerged
	second.Delivery = &DeliveryEvidence{Kind: DeliveryMerged, At: at(58), PRURL: cyclePR2}
	runs := []RunSummary{first, early, second}

	c := outcomeOf(t, ReduceCycles(runs, nil, at(90)), "c")
	checkMetric(t, "cycle cost", c.Usage.CostUSD, ptr(4.0), 4, 4)
	checkMetric(t, "unattributed cost", c.Unattributed.CostUSD, ptr(2.0), 2, 2)
	if len(c.PRs) != 2 {
		t.Fatalf("PRs = %+v, want two", c.PRs)
	}
	closed, merged := prUsage(t, c, 1), prUsage(t, c, 2)
	checkMetric(t, "PR 1 cost", closed.Usage.CostUSD, ptr(1.0), 1, 1)
	checkMetric(t, "PR 2 cost", merged.Usage.CostUSD, ptr(1.0), 1, 1)
	if closed.Status != PRClosed || closed.Inferred || closed.ResolvedAt == nil || !closed.ResolvedAt.Equal(at(12)) {
		t.Errorf("PR 1 = %+v, want closed at the recorded closure", closed)
	}
	if merged.Status != PRMerged || merged.Inferred || !merged.ResolvedAt.Equal(at(58)) || merged.Repository != "o/r" || merged.URL != cyclePR2 {
		t.Errorf("PR 2 = %+v, want a confirmed merge", merged)
	}
	if closed.Executions != 1 || merged.Executions != 1 || c.Executions != 4 {
		t.Errorf("executions = %d + %d of %d", closed.Executions, merged.Executions, c.Executions)
	}
	reconcile(t, "cycle", c.Usage, closed.Usage, merged.Usage, c.Unattributed)

	sum := SummarizeTasks([]CycleOutcome{c}, 0)
	if got, want := jsonString(t, sum.Usage), jsonString(t, Aggregate(runs, t0).Usage); got != want {
		t.Errorf("task usage = %s, want existing totals %s", got, want)
	}
	reconcile(t, "summary", sum.Usage, sum.Attributed, sum.Unattributed)
	checkMetric(t, "summary attributed cost", sum.Attributed.CostUSD, ptr(2.0), 2, 2)
}

func TestTaskUsagePartialCoverageAndHostWaits(t *testing.T) {
	failed := workerStep("implementation", 0, 4)
	failed.Attempt, failed.Status, failed.InputTokens = 1, StepStatusFailed, ptr(int64(100))
	retry := workerStep("implementation", 5, 8)
	retry.Attempt = 2
	host := Step{StageID: StageIDMergeWait, WorkerID: WorkerHost, Attempt: 1, StartedAt: ptr(at(8)), FinishedAt: ptr(at(20)),
		DurationMS: (12 * time.Minute).Milliseconds(), InputTokens: ptr(int64(7)), CostUSD: ptr(9.0)}
	run := cycleRun("r1", 1, 0, 20, StatusSucceeded, cyclePR1, failed, retry, host)

	c := outcomeOf(t, ReduceCycles([]RunSummary{run}, nil, at(30)), "c")
	checkMetric(t, "input", c.Usage.InputTokens, ptr(int64(100)), 1, 2)
	checkMetric(t, "cost", c.Usage.CostUSD, nil, 0, 2)
	p := prUsage(t, c, 1)
	checkMetric(t, "PR input", p.Usage.InputTokens, ptr(int64(100)), 1, 2)
	if c.Usage.Steps != 3 || p.Usage.Steps != 3 || p.Executions != 3 || c.Unattributed.Steps != 0 {
		t.Errorf("steps = cycle %d, PR %d/%d, unattributed %d", c.Usage.Steps, p.Usage.Steps, p.Executions, c.Unattributed.Steps)
	}
	if c.Timing.WorkerMS != (7*time.Minute).Milliseconds() || c.Timing.HostMS != (12*time.Minute).Milliseconds() {
		t.Errorf("timing = %+v, want 7m of worker time and 12m of host wait", c.Timing)
	}
	if c.Usage.DurationMS != c.Timing.WorkerMS+c.Timing.HostMS || p.Durations.WorkerMS != c.Timing.WorkerMS {
		t.Errorf("durations do not reconcile: usage %d, timing %+v, PR %+v", c.Usage.DurationMS, c.Timing, p.Durations)
	}
	if c.Timing.ElapsedMS != (20*time.Minute).Milliseconds() || c.Timing.ElapsedOpen {
		t.Errorf("elapsed = %d open=%v, want the finished cycle span", c.Timing.ElapsedMS, c.Timing.ElapsedOpen)
	}
}

func TestTaskUsageIncludedCategoriesStaySeparate(t *testing.T) {
	s := workerStep("implementation", 0, 1)
	s.Attempt = 1
	s.InputTokens, s.CacheReadTokens = ptr(int64(100)), ptr(int64(60))
	s.OutputTokens, s.ReasoningTokens = ptr(int64(40)), ptr(int64(15))
	c := outcomeOf(t, ReduceCycles([]RunSummary{cycleRun("r1", 1, 0, 1, StatusFailed, cyclePR1, s)}, nil, at(2)), "c")
	for _, u := range []Usage{c.Usage, prUsage(t, c, 1).Usage} {
		checkMetric(t, "input", u.InputTokens, ptr(int64(100)), 1, 1)
		checkMetric(t, "output", u.OutputTokens, ptr(int64(40)), 1, 1)
		checkMetric(t, "cache read", u.CacheReadTokens, ptr(int64(60)), 1, 1)
		checkMetric(t, "reasoning", u.ReasoningTokens, ptr(int64(15)), 1, 1)
		checkMetric(t, "cache write", u.CacheWriteTokens, nil, 0, 1)
	}
}

func TestTaskUsageCountsRepeatedSummaryOnce(t *testing.T) {
	one := costStep("implementation", 1, 0, 1, 1)
	one.ExecutionID, one.OccurrenceID = "e1", "occ"
	two := costStep("implementation", 2, 2, 3, 2)
	two.ExecutionID, two.OccurrenceID = "e2", "occ"
	run := cycleRun("r1", 1, 0, 3, StatusSucceeded, cyclePR1, one, two, two)
	runs := []RunSummary{run}

	c := outcomeOf(t, ReduceCycles(runs, nil, at(5)), "c")
	checkMetric(t, "cycle cost", c.Usage.CostUSD, ptr(3.0), 2, 2)
	checkMetric(t, "PR cost", prUsage(t, c, 1).Usage.CostUSD, ptr(3.0), 2, 2)
	if c.Executions != 2 || c.Occurrences != 1 || prUsage(t, c, 1).Executions != 2 {
		t.Errorf("executions = %d, occurrences = %d", c.Executions, c.Occurrences)
	}
	agg := Aggregate(runs, t0)
	checkMetric(t, "aggregate cost", agg.Usage.CostUSD, ptr(3.0), 2, 2)
	if agg.Usage.Steps != 2 || findKey(t, agg.ByRole, "").Steps != 2 || agg.ByDay[0].Usage.Steps != 2 {
		t.Errorf("aggregate counted a repeated execution: %+v", agg.Usage)
	}
}

func TestTaskReadyWaitAcrossHandoffsExcludesRepair(t *testing.T) {
	foreground := cycleRun("r1", 1, -5, 3, StatusSucceeded, deliveryPR)
	foreground.Stage, foreground.Summary = StageCompleted, SummaryReady
	record(t, &foreground, milestone(MilestoneApproved, 0, "aaa"), milestone(MilestoneReady, 0, "aaa"))
	recovered := cycleRun("r2", 2, 10, 26, StatusSucceeded, deliveryPR, workerStep(StageIDConflictRepair, 11, 19))
	recovered.Stage, recovered.Summary = StageCompleted, SummaryMerged
	record(t, &recovered, milestone(MilestoneRepairStarted, 10, "aaa"), milestone(MilestoneHeadChanged, 19, "bbb"),
		milestone(MilestoneReady, 20, "bbb"), milestone(MilestoneMerged, 25, ""))
	recovered.Delivery = &DeliveryEvidence{Kind: DeliveryMerged, At: at(25), PRURL: deliveryPR}

	c := outcomeOf(t, ReduceCycles([]RunSummary{foreground, recovered}, nil, at(90)), "c")
	want := (15 * time.Minute).Milliseconds()
	if c.Timing.ReadyWaitMS != want || c.Timing.ReadyWaitOpen {
		t.Errorf("cycle ready wait = %d open=%v, want %d", c.Timing.ReadyWaitMS, c.Timing.ReadyWaitOpen, want)
	}
	p := prUsage(t, c, 42)
	if p.Durations.ReadyWaitMS != want || p.Status != PRMerged || !p.ResolvedAt.Equal(at(25)) {
		t.Errorf("PR = %+v, want 15m of Ready wait and a merge", p)
	}
	if p.Durations.WorkerMS != (8 * time.Minute).Milliseconds() {
		t.Errorf("repair worker time = %d", p.Durations.WorkerMS)
	}
	if _, ok := recovered.CurrentApproval(); ok {
		t.Error("approval survived the repaired head")
	}
}

func TestTaskReadyWaitStaysOpenUntilSettled(t *testing.T) {
	foreground := cycleRun("r1", 1, -5, 3, StatusSucceeded, deliveryPR)
	foreground.Stage, foreground.Summary = StageCompleted, SummaryReady
	record(t, &foreground, milestone(MilestoneReady, 0, "aaa"))

	waiting := outcomeOf(t, ReduceCycles([]RunSummary{foreground}, nil, at(30)), "c")
	if waiting.Status != TaskWaiting || waiting.Timing.ReadyWaitMS != (30*time.Minute).Milliseconds() || !waiting.Timing.ReadyWaitOpen {
		t.Errorf("waiting cycle = %s %+v, want an open 30m Ready wait", waiting.Status, waiting.Timing)
	}
	if !waiting.Timing.ElapsedOpen || waiting.Timing.ElapsedMS != (35*time.Minute).Milliseconds() {
		t.Errorf("elapsed = %+v, want an open 35m span", waiting.Timing)
	}

	foreground.Delivery = &DeliveryEvidence{Kind: DeliveryMerged, At: at(40), PRURL: deliveryPR}
	merged := outcomeOf(t, ReduceCycles([]RunSummary{foreground}, nil, at(90)), "c")
	if merged.Timing.ReadyWaitMS != (40*time.Minute).Milliseconds() || merged.Timing.ReadyWaitOpen || merged.Timing.ElapsedOpen {
		t.Errorf("merged cycle timing = %+v, want 40m closed at the merge", merged.Timing)
	}
	if merged.Timing.ElapsedMS != (45 * time.Minute).Milliseconds() {
		t.Errorf("merged elapsed = %d", merged.Timing.ElapsedMS)
	}

	failed := cycleRun("r1", 1, -5, 3, StatusFailed, deliveryPR)
	record(t, &failed, milestone(MilestoneReady, 0, "aaa"))
	if got := outcomeOf(t, ReduceCycles([]RunSummary{failed}, nil, at(90)), "c"); got.Timing.ReadyWaitMS != (3*time.Minute).Milliseconds() || got.Timing.ReadyWaitOpen {
		t.Errorf("failed cycle timing = %+v, want the wait to end with the run", got.Timing)
	}
}

func TestTaskQuotaWaitsUnionOverlaps(t *testing.T) {
	a := workerStep("implementation", 10, 12)
	a.Attempt, a.WaitMS = 1, (5 * time.Minute).Milliseconds()
	b := workerStep("review", 8, 9)
	b.Attempt, b.WaitMS = 1, (4 * time.Minute).Milliseconds()
	loose := Step{StageID: "fix", Attempt: 1, WorkerID: "coder", WaitMS: (time.Minute).Milliseconds()}
	c := outcomeOf(t, ReduceCycles([]RunSummary{cycleRun("r1", 1, 0, 12, StatusFailed, "", a, b, loose)}, nil, at(20)), "c")
	if got, want := c.Timing.QuotaWaitMS, (7 * time.Minute).Milliseconds(); got != want {
		t.Errorf("quota wait = %d, want %d", got, want)
	}
	if len(c.PRs) != 0 || c.Unattributed.Steps != 3 {
		t.Errorf("PRs = %+v, unattributed = %+v; want all spend unattributed", c.PRs, c.Unattributed)
	}
}

func TestTaskUsageAttributesStepsByPublicationTime(t *testing.T) {
	run := cycleRun("r1", 1, 0, 40, StatusFailed, deliveryOther,
		costStep("implementation", 1, 0, 4, 1), costStep("implementation", 2, 10, 12, 2),
		costStep("implementation", 3, 25, 27, 4), Step{StageID: "x", Attempt: 1, CostUSD: ptr(8.0)})
	record(t, &run,
		DeliveryMilestone{Kind: MilestonePublished, Time: at(5), PRURL: deliveryPR},
		DeliveryMilestone{Kind: MilestonePublished, Time: at(20), PRURL: deliveryOther},
		DeliveryMilestone{Kind: MilestoneClosed, Time: at(22), PRURL: deliveryPR})
	c := outcomeOf(t, ReduceCycles([]RunSummary{run}, nil, at(50)), "c")
	checkMetric(t, "first PR", prUsage(t, c, 42).Usage.CostUSD, ptr(2.0), 1, 1)
	checkMetric(t, "second PR", prUsage(t, c, 43).Usage.CostUSD, ptr(4.0), 1, 1)
	checkMetric(t, "ambiguous", c.Unattributed.CostUSD, ptr(9.0), 2, 2)
	if prUsage(t, c, 42).Status != PRClosed || prUsage(t, c, 43).Status != PRUnresolved {
		t.Errorf("PR statuses = %+v", c.PRs)
	}
	reconcile(t, "cycle", c.Usage, prUsage(t, c, 42).Usage, prUsage(t, c, 43).Usage, c.Unattributed)
}

func TestTaskUsagePRIdentity(t *testing.T) {
	cases := []struct {
		raw, fallback, repo string
		number              int
		ok                  bool
	}{
		{"https://github.com/O/R/pull/7/files?x=1", "x/y", "o/r", 7, true},
		{"https://github.com/o/r/pull/7/", "", "o/r", 7, true},
		{"https://github.com/pull/9", "Owner/Repo", "owner/repo", 9, true},
		{"https://github.com/o/r/pull/07", "o/r", "", 0, false},
		{"https://github.com/o/r/issues/7", "o/r", "", 0, false},
		{"", "o/r", "", 0, false},
	}
	for _, tc := range cases {
		id, ok := identifyPR(tc.raw, tc.fallback)
		if ok != tc.ok || id.repository != tc.repo || id.number != tc.number {
			t.Errorf("identifyPR(%q) = %+v, %v", tc.raw, id, ok)
		}
	}

	malformed := cycleRun("r1", 1, 0, 5, StatusFailed, "https://github.com/o/r/pull/abc", costStep("implementation", 1, 0, 2, 1))
	c := outcomeOf(t, ReduceCycles([]RunSummary{malformed}, nil, at(10)), "c")
	if len(c.PRs) != 0 {
		t.Errorf("malformed PR URL produced %+v", c.PRs)
	}
	checkMetric(t, "unattributed", c.Unattributed.CostUSD, ptr(1.0), 1, 1)

	sameRepo := cycleRun("r2", 2, 10, 15, StatusFailed, strings.ToUpper(cyclePR1)+"/files", costStep("implementation", 1, 10, 12, 1))
	other := cycleRun("r3", 3, 20, 25, StatusFailed, "https://github.com/x/y/pull/1", costStep("implementation", 1, 20, 22, 1))
	plain := cycleRun("r4", 4, 30, 35, StatusFailed, cyclePR1, costStep("implementation", 1, 30, 32, 1))
	c = outcomeOf(t, ReduceCycles([]RunSummary{sameRepo, other, plain}, nil, at(40)), "c")
	if len(c.PRs) != 2 || c.PRs[0].Repository != "o/r" || c.PRs[0].Executions != 2 || c.PRs[1].Repository != "x/y" {
		t.Errorf("PRs = %+v, want one per repository and number", c.PRs)
	}
}

func TestTaskUsageLegacyMergeIsInferred(t *testing.T) {
	legacy := cycleRun("r1", 1, 0, 5, StatusSucceeded, cyclePR1, costStep("implementation", 1, 0, 2, 1))
	legacy.CycleID, legacy.RunSequence, legacy.Stage, legacy.Summary = "", 0, StageCompleted, SummaryMerged
	outcomes := ReduceCycles([]RunSummary{legacy}, nil, at(10))
	if len(outcomes) != 1 || len(outcomes[0].PRs) != 1 {
		t.Fatalf("outcomes = %+v", outcomes)
	}
	if p := outcomes[0].PRs[0]; p.Status != PRMerged || !p.Inferred {
		t.Errorf("legacy PR = %+v, want an inferred merge", p)
	}
	legacy.Delivery = &DeliveryEvidence{Kind: DeliveryMerged, At: at(4), PRURL: cyclePR1}
	if p := ReduceCycles([]RunSummary{legacy}, nil, at(10))[0].PRs[0]; p.Status != PRMerged || p.Inferred || !p.ResolvedAt.Equal(at(4)) {
		t.Errorf("typed PR = %+v, want a confirmed merge", p)
	}
}

func TestTaskSummaryAdvancesOpenIntervalsWithoutSharing(t *testing.T) {
	run := RunSummary{RunID: "r1", CycleID: "c", RunSequence: 1, Kind: KindIssue, IssueNumber: 1, Status: StatusRunning,
		PRURL: deliveryPR, StartedAt: at(0), UpdatedAt: at(5), SlotTransitions: []SlotTransition{{Time: at(5), Slot: 0}}}
	record(t, &run, milestone(MilestoneReady, 5, "aaa"))
	sum := SummarizeTasks(ReduceCycles([]RunSummary{run}, nil, at(10)), 0)
	if len(sum.Waiting) != 1 || len(sum.History) != 0 {
		t.Fatalf("summary = %+v, want one waiting cycle", sum)
	}
	cp := cloneTaskSummary(sum)
	cp.advance(at(30))
	got := cp.Waiting[0]
	if got.Timing.ElapsedMS != (30*time.Minute).Milliseconds() || got.Timing.ReadyWaitMS != (25*time.Minute).Milliseconds() {
		t.Errorf("advanced timing = %+v", got.Timing)
	}
	if got.PRs[0].Durations.ReadyWaitMS != (25 * time.Minute).Milliseconds() {
		t.Errorf("advanced PR = %+v", got.PRs[0].Durations)
	}
	cp.advance(at(20))
	if cp.Waiting[0].Timing.ElapsedMS != (30 * time.Minute).Milliseconds() {
		t.Errorf("advance went backwards: %+v", cp.Waiting[0].Timing)
	}
	if orig := sum.Waiting[0]; orig.Timing.ElapsedMS != (10*time.Minute).Milliseconds() || orig.PRs[0].Durations.ReadyWaitMS != (5*time.Minute).Milliseconds() {
		t.Errorf("advance changed the shared summary: %+v %+v", orig.Timing, orig.PRs[0].Durations)
	}
	cp.Waiting[0].PRs[0].Number = 99
	if sum.Waiting[0].PRs[0].Number != 42 {
		t.Errorf("clone shares PR rows")
	}
	data := jsonString(t, sum.Waiting[0])
	for _, want := range []string{`"unattributed":{`, `"prs":[{"repository":"o/r","number":42`, `"timing":{"elapsed_ms":600000,"elapsed_open":true`, `"ready_wait_open":true`} {
		if !strings.Contains(data, want) {
			t.Errorf("encoded outcome %s missing %s", data, want)
		}
	}
}

type manualClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *manualClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *manualClock) set(t time.Time) {
	c.mu.Lock()
	c.now = t
	c.mu.Unlock()
}

func TestWriterPublishesTaskTimingAtSnapshotTime(t *testing.T) {
	clock := &manualClock{now: at(0)}
	be := newFakeBackend()
	w, _ := newFakeWriter(t, be, WriterOptions{Repository: "o/r", Now: clock.Now})
	r, err := w.Begin(RunSummary{Kind: KindIssue, BlueprintID: BlueprintIssue, IssueNumber: 8, Slot: 1, StartedAt: at(0)})
	if err != nil {
		t.Fatal(err)
	}
	r.PRURL = cyclePR1
	r.Steps = []Step{costStep("implementation", 1, 0, 4, 0.5)}
	r.SlotTransitions = []SlotTransition{{Time: at(5), Slot: 0}}
	record(t, &r, DeliveryMilestone{Kind: MilestoneReady, Time: at(5), PRURL: cyclePR1})
	clock.set(at(10))
	w.Update(r, nil)
	snap := waitFor(t, w, "waiting task", func(s *Snapshot) bool { return len(s.Tasks.Waiting) == 1 && len(s.Tasks.Waiting[0].PRs) == 1 })
	got := snap.Tasks.Waiting[0]
	if got.Timing.ReadyWaitMS != (5*time.Minute).Milliseconds() || !got.Timing.ReadyWaitOpen || got.Timing.WorkerMS != (4*time.Minute).Milliseconds() {
		t.Errorf("timing = %+v", got.Timing)
	}
	checkMetric(t, "PR cost", got.PRs[0].Usage.CostUSD, ptr(0.5), 1, 1)
	checkMetric(t, "task cost", snap.Tasks.Usage.CostUSD, ptr(0.5), 1, 1)
	if got, want := jsonString(t, snap.Tasks.Usage), jsonString(t, snap.Aggregates.Usage); got != want {
		t.Errorf("task usage = %s, want %s", got, want)
	}

	clock.set(at(25))
	w.RecordProvider(ProviderEvent{Time: at(25), Kind: "available", Provider: "claude"})
	next := waitFor(t, w, "republished", func(s *Snapshot) bool { return s != snap && len(s.Providers) == 1 })
	if got := next.Tasks.Waiting[0].Timing; got.ReadyWaitMS != (20*time.Minute).Milliseconds() || got.ElapsedMS != (25*time.Minute).Milliseconds() {
		t.Errorf("timing at snapshot = %+v, want open intervals measured at %s", got, next.GeneratedAt)
	}
	if snap.Tasks.Waiting[0].Timing.ReadyWaitMS != (5 * time.Minute).Milliseconds() {
		t.Errorf("earlier snapshot changed: %+v", snap.Tasks.Waiting[0].Timing)
	}
	if _, err := json.Marshal(next); err != nil {
		t.Fatal(err)
	}
}
