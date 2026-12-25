package delivery

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"dumb-factory/internal/github"
	"dumb-factory/internal/readypr"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
)

func milestoneKinds(r store.RunSummary) []string {
	var out []string
	for _, m := range r.DeliveryMilestones {
		out = append(out, m.Kind)
	}
	return out
}

func steppedClock() (func() time.Time, func(time.Duration)) {
	var nanos atomic.Int64
	base := time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)
	return func() time.Time { return base.Add(time.Duration(nanos.Load())) },
		func(d time.Duration) { nanos.Add(int64(d)) }
}

func TestStepStatusesMatchRunnerVerdicts(t *testing.T) {
	if store.StepStatusChangesRequested != runner.VerdictRequestChanges {
		t.Errorf("changes requested status = %q, runner verdict %q", store.StepStatusChangesRequested, runner.VerdictRequestChanges)
	}
}

func TestReadyRepairRecordsIntervalsAndInvalidatesApproval(t *testing.T) {
	clock, advance := steppedClock()
	env := startTeleEnv(t, 2, clock)
	tr := env.tele.beginIssue(1, &github.Issue{Number: 7})
	tr.published(testPRURL, "feat/issue-7-x")
	oldHead, newHead := publishedSHA(0), publishedSHA(1)
	tr.milestone(store.MilestonePublished, testPRURL, oldHead)
	tr.milestone(store.MilestoneApproved, testPRURL, oldHead)
	tr.milestone(store.MilestoneReady, testPRURL, oldHead)
	tr.releaseSlot()

	p := &PendingReadyPR{observer: readyObserverFixture(), registry: newPRRegistry(), trace: tr}
	p.repair = func(_ context.Context, slot int, pending *PendingReadyPR, request readypr.Repair) readypr.Outcome {
		if slot != 2 || request.Head != oldHead {
			t.Errorf("repair slot %d head %q", slot, request.Head)
		}
		repair := pending.trace.startStep(stepConflict, "claude", "", 0)
		advance(3 * time.Minute)
		pending.trace.finishStep(repair, stepOutcome{status: "success"})
		pending.observer.state.recordPush(oldHead, newHead)
		pending.trace.milestone(store.MilestoneHeadChanged, testPRURL, newHead)
		return ""
	}
	advance(10 * time.Minute)
	if got := p.Repair(context.Background(), 2, readypr.Repair{Head: oldHead, Conflict: true}); got != "" {
		t.Fatalf("repair outcome = %q", got)
	}
	if !tr.sum.SlotReleased() {
		t.Fatal("repaired PR did not return to waiting")
	}
	advance(5 * time.Minute)
	p.Finish(readypr.Merged)

	r := runForIssue(t, env.runs(), 7)
	want := []string{store.MilestoneClaimed, store.MilestonePublished, store.MilestoneApproved, store.MilestoneReady,
		store.MilestoneRepairStarted, store.MilestoneHeadChanged, store.MilestoneReady, store.MilestoneMerged}
	if got := milestoneKinds(r); !slices.Equal(got, want) {
		t.Fatalf("milestones = %v, want %v", got, want)
	}
	for _, m := range r.DeliveryMilestones[1:] {
		if m.PR != 9 || m.PRURL != testPRURL {
			t.Errorf("milestone without PR identity: %+v", m)
		}
	}
	if repair := r.DeliveryMilestones[4]; repair.HeadSHA != oldHead {
		t.Errorf("repair started on head %q, want %q", repair.HeadSHA, oldHead)
	}
	if ready := r.DeliveryMilestones[6]; ready.HeadSHA != newHead {
		t.Errorf("ready after repair on head %q, want %q", ready.HeadSHA, newHead)
	}
	if got := r.ReadyWait(clock().Add(time.Hour)); got != 15*time.Minute {
		t.Errorf("ready wait = %v, want 15m", got)
	}
	if got, ok := r.CurrentApproval(); ok {
		t.Errorf("approval for %s survived the repaired head: %+v", oldHead, got)
	}
	if r.Status != store.StatusSucceeded || r.FailureCause != "" || r.RetryCause != "" {
		t.Errorf("merged run = status %s failure %q retry %q", r.Status, r.FailureCause, r.RetryCause)
	}
	var waits []int64
	for _, s := range r.Steps {
		if s.StageID == stageIDMergeWait {
			waits = append(waits, s.DurationMS)
		}
	}
	if !slices.Equal(waits, []int64{(10 * time.Minute).Milliseconds(), (5 * time.Minute).Milliseconds()}) {
		t.Errorf("merge wait steps = %v", waits)
	}
	log, err := env.store().ReadEvents(r.RunID)
	if err != nil {
		t.Fatal(err)
	}
	var logged []string
	for _, e := range log.Events {
		if e.Type == store.EventMilestone && e.Milestone != nil {
			logged = append(logged, e.Milestone.Kind)
		}
	}
	if !slices.Equal(logged, want) {
		t.Errorf("logged milestones = %v, want %v", logged, want)
	}
}

func TestEarlyArchiveFailuresCarryPreparationCause(t *testing.T) {
	clock, advance := steppedClock()
	env := startTeleEnv(t, 1, clock)
	ms := github.MilestoneInfo{Number: 12, Title: "release/0.0.10"}
	for i := 0; i < 26; i++ {
		env.tele.BeginArchive(ms, []string{"alpha"}).Finish("", errors.New("gh: secret token rejected"))
		advance(time.Second)
	}
	last := env.tele.BeginArchive(ms, []string{"alpha"})
	last.Published(github.ArchivePR{URL: "https://github.com/o/r/pull/50", Number: 50, Branch: "spec/archive-milestone-12", HeadSHA: "ABC", MilestoneNumber: 12})
	end := last.WaitMerge()
	end(PRMerged)
	last.Finish(PRMerged, nil)

	runs := env.runs()
	if len(runs) != 27 {
		t.Fatalf("runs = %d, want 27", len(runs))
	}
	cycle := runs[0].CycleID
	for i, r := range runs {
		if r.CycleID != cycle || cycle == "" {
			t.Fatalf("run %d cycle %q, want %q", i, r.CycleID, cycle)
		}
		if i < 26 {
			if r.Status != store.StatusFailed || r.FailureCause != store.RetryCausePreparation || r.FailureStage != store.StagePreparingWorktree ||
				len(r.Steps) != 0 || r.Summary != "archive failed" {
				t.Errorf("early failure %d = %+v", i, r)
			}
		}
		wantRetry := store.RetryCausePreparation
		if i == 0 {
			wantRetry = ""
		}
		if r.RetryCause != wantRetry {
			t.Errorf("run %d retry cause %q, want %q", i, r.RetryCause, wantRetry)
		}
	}
	final := runs[26]
	if final.Status != store.StatusSucceeded || final.FailureCause != "" {
		t.Errorf("final run = %+v", final)
	}
	if got := milestoneKinds(final); !slices.Equal(got, []string{store.MilestonePublished, store.MilestoneReady, store.MilestoneMerged}) {
		t.Errorf("archive milestones = %v", got)
	}
	if m := final.DeliveryMilestones[0]; m.PR != 50 || m.HeadSHA != "abc" {
		t.Errorf("archive publication identity = %+v", m)
	}
	agg := store.Aggregate(runs)
	if agg.Runs.Total != 27 || agg.Runs.Failed != 26 || agg.Runs.Succeeded != 1 || agg.Usage.InputTokens.Eligible != 0 {
		t.Errorf("aggregates = %+v", agg)
	}
}

func TestQuotaPauseRecordsWaitAndRetryCause(t *testing.T) {
	clock, advance := steppedClock()
	env := startTeleEnv(t, 1, clock)
	ctx := context.Background()
	quota := &runner.QuotaError{Provider: "claude", Reason: "usage limit"}

	paused := env.tele.beginIssue(1, &github.Issue{Number: 21})
	pctx := withTrace(ctx, paused)
	if _, err := tracedCoderRun(pctx, staticCoder{err: quota}, roleImplementation, "claude", "p", "d"); !errors.Is(err, quota) {
		t.Fatalf("quota run err = %v", err)
	}
	advance(4 * time.Minute)
	paused.noteWait(4 * time.Minute)
	if _, err := tracedCoderRun(pctx, staticCoder{err: errors.New("exit status 1")}, roleImplementation, "claude", "p", "d"); err == nil {
		t.Fatal("worker failure was not returned")
	}
	if _, err := tracedCoderRun(pctx, staticCoder{res: &runner.CoderResult{Status: "success"}}, roleImplementation, "claude", "p", "d"); err != nil {
		t.Fatal(err)
	}
	paused.finishIssue(ResultFailed)

	stopped := env.tele.beginIssue(1, &github.Issue{Number: 22})
	if _, err := tracedCoderRun(withTrace(ctx, stopped), staticCoder{err: quota}, roleImplementation, "claude", "p", "d"); err == nil {
		t.Fatal("quota error was not returned")
	}
	stopped.finishIssue(ResultFailed)
	next := env.tele.beginIssue(1, &github.Issue{Number: 22})
	next.finishIssue(ResultCanceled)

	runs := env.runs()
	r := runForIssue(t, runs, 21)
	var causes, statuses []string
	for _, s := range r.Steps {
		causes = append(causes, s.RetryCause)
		statuses = append(statuses, s.Status)
	}
	if !slices.Equal(statuses, []string{stepStatusQuota, stepStatusError, "success"}) ||
		!slices.Equal(causes, []string{"", store.RetryCauseQuota, store.RetryCauseWorkerFailure}) {
		t.Fatalf("steps = %v causes %v", statuses, causes)
	}
	if r.Steps[1].WaitMS != (4*time.Minute).Milliseconds() || r.Steps[0].WaitMS != 0 || r.Steps[1].DurationMS != 0 {
		t.Errorf("quota pause recorded as %+v", r.Steps)
	}
	if r.FailureCause != store.RetryCauseUnknown || r.FailureStage != store.StageCoding {
		t.Errorf("failure after successful worker = %q %q", r.FailureCause, r.FailureStage)
	}
	var quotaRun, retry store.RunSummary
	for _, run := range runs {
		if run.IssueNumber != 22 {
			continue
		}
		if run.Status == store.StatusFailed {
			quotaRun = run
		} else {
			retry = run
		}
	}
	if quotaRun.FailureCause != store.RetryCauseQuota || quotaRun.FailureStage != store.StageCoding {
		t.Errorf("quota run = %q %q", quotaRun.FailureCause, quotaRun.FailureStage)
	}
	if retry.RetryCause != store.RetryCauseQuota || retry.RetryStage != store.StageCoding ||
		retry.FailureCause != store.RetryCauseInterruption || retry.FailureStage != store.StagePreparingWorktree {
		t.Errorf("retry after quota = retry %q %q failure %q %q", retry.RetryCause, retry.RetryStage, retry.FailureCause, retry.FailureStage)
	}
}

func TestTerminalDeliveryMilestonesRecordedOnce(t *testing.T) {
	env := startTeleEnv(t, 1, nil)
	inline := env.tele.beginIssue(1, &github.Issue{Number: 31})
	inline.published("https://github.com/o/r/pull/31", "feat/issue-31-x")
	end := inline.waitMerge()
	end(monitorClosed.String())
	end(monitorMerged.String())
	inline.finishIssue(ResultFailed)
	inline.deliveryOutcome(string(PRMerged))

	repair := env.tele.beginRepair(github.PRSnapshot{URL: "https://github.com/o/r/pull/32", HeadRefName: "feat/issue-32-x", HeadSHA: "DEF"})
	repair.finishRepair(false, conflictAction{stop: true, outcome: monitorMerged}, nil)

	skipped := env.tele.beginRepair(github.PRSnapshot{URL: "https://github.com/o/r/pull/33", HeadRefName: "feat/issue-33-x"})
	skipped.finishRepair(false, conflictAction{stop: true, outcome: monitorClosed}, errRepairSkipped)

	handoff := &PendingReadyPR{observer: readyObserverFixture(), registry: newPRRegistry(), trace: env.tele.beginIssue(1, &github.Issue{Number: 34})}
	handoff.trace.published(testPRURL, "feat/issue-34-x")
	handoff.Finish(readypr.Closed)

	runs := env.runs()
	cases := []struct {
		issue int
		want  []string
	}{
		{31, []string{store.MilestoneClaimed, store.MilestoneClosed}},
		{32, []string{store.MilestoneRepairStarted, store.MilestoneMerged}},
		{33, []string{store.MilestoneRepairStarted}},
		{34, []string{store.MilestoneClaimed, store.MilestoneClosed}},
	}
	for _, tc := range cases {
		r := runForIssue(t, runs, tc.issue)
		if got := milestoneKinds(r); !slices.Equal(got, tc.want) {
			t.Errorf("issue %d milestones = %v, want %v", tc.issue, got, tc.want)
		}
	}
	if m := runForIssue(t, runs, 32).DeliveryMilestones[0]; m.PR != 32 || m.HeadSHA != "def" {
		t.Errorf("repair start identity = %+v", m)
	}
	if r := runForIssue(t, runs, 31); r.FailureCause != store.RetryCauseUnknown || r.DeliveryMilestones[0].PR != 0 || !r.DeliveryMilestones[0].Time.Equal(r.StartedAt) {
		t.Errorf("closed run = failure %q milestones %+v", r.FailureCause, r.DeliveryMilestones)
	}
	if r := runForIssue(t, runs, 33); r.FailureCause != store.RetryCausePreparation || r.FailureStage != store.StagePreparingWorktree {
		t.Errorf("skipped repair = %q %q", r.FailureCause, r.FailureStage)
	}
}
