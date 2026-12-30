package delivery

import (
	"context"
	"errors"
	"fmt"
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
		repair := pending.trace.startStep(stepConflict, "claude", "", 0, nil)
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
	agg := store.Aggregate(runs, time.Now())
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
		retry.FailureCause != store.RetryCauseShutdown || retry.FailureStage != store.StagePreparingWorktree {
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

func mergedSnapshot(url string, at time.Time) github.PRSnapshot {
	return github.PRSnapshot{URL: url, State: "MERGED", Merged: true, MergedAt: at, HeadSHA: "pr-head"}
}

func staticObserver(snap github.PRSnapshot) mergeObserver {
	return mergeObserver{
		repo: "o/r", prURL: snap.URL, state: &prRepairState{},
		snapshot: func(context.Context, string, string) (github.PRSnapshot, error) { return snap, nil },
	}
}

func TestMergeObservationRecordsVerifiedMergeEvidence(t *testing.T) {
	now := time.Date(2026, 12, 25, 0, 10, 0, 0, time.UTC)
	env := startTeleEnv(t, 1, func() time.Time { return now })
	mergedAt := time.Date(2026, 12, 24, 23, 58, 0, 0, time.UTC)
	cases := []struct {
		issue    int
		observed *github.PRSnapshot
		wantAt   time.Time
	}{
		{issue: 1, observed: ptrTo(mergedSnapshot(issuePR(1), mergedAt)), wantAt: mergedAt},
		{issue: 2, observed: ptrTo(mergedSnapshot(issuePR(2), time.Time{})), wantAt: now},
		{issue: 3, observed: ptrTo(mergedSnapshot(issuePR(99), mergedAt)), wantAt: now},
		{issue: 4, wantAt: now},
	}
	ids := map[int]string{}
	for _, c := range cases {
		tr := env.tele.beginIssue(1, &github.Issue{Number: c.issue})
		tr.published(issuePR(c.issue), fmt.Sprintf("feat/issue-%d", c.issue))
		if c.observed != nil {
			obs := staticObserver(*c.observed)
			if got := obs.read(withTrace(context.Background(), tr)); got.kind != observedMerged {
				t.Fatalf("issue %d: observation = %v, want merged", c.issue, got.kind)
			}
		}
		tr.finishIssue(ResultMerged)
		ids[c.issue] = tr.sum.RunID
	}
	for _, c := range cases {
		if got := waitTasks(t, env, ids[c.issue], store.TaskSucceeded); got.Reason != store.DeliveryMerged || !got.EffectiveAt.Equal(c.wantAt) {
			t.Errorf("issue %d: outcome = %+v, want merged at %s", c.issue, got, c.wantAt)
		}
	}
	runs := env.runs()
	for _, c := range cases {
		r := runForIssue(t, runs, c.issue)
		if r.Delivery == nil || r.Delivery.Kind != store.DeliveryMerged || r.Delivery.PRURL != issuePR(c.issue) || !r.Delivery.At.Equal(c.wantAt) {
			t.Errorf("issue %d: evidence = %+v, want merge of %s at %s", c.issue, r.Delivery, issuePR(c.issue), c.wantAt)
		}
		if r.Delivery != nil {
			want := ""
			if c.issue == 1 || c.issue == 2 {
				want = "pr-head"
			}
			if r.Delivery.HeadSHA != want {
				t.Errorf("issue %d: merged head = %q, want %q", c.issue, r.Delivery.HeadSHA, want)
			}
		}
	}
}

func ptrTo[T any](v T) *T { return &v }

func issuePR(n int) string { return fmt.Sprintf("https://github.com/o/r/pull/%d", 100+n) }

func TestMergeEvidenceWhenPRClosesBeforeWrite(t *testing.T) {
	env := startTeleEnv(t, 1, nil)
	tr := env.tele.beginIssue(1, &github.Issue{Number: 7})
	tr.published(testPRURL, "feat/issue-7-x")
	ctx := withTrace(context.Background(), tr)
	at := time.Now().Add(-time.Minute).UTC()
	snap := mergedSnapshot(testPRURL, at)
	snap.URLVerified, snap.Number = true, 9
	loop := &reviewLoop{repo: "o/r", prURL: testPRURL, branch: "feat/issue-7-x",
		snapshot: func(context.Context, string, string) (github.PRSnapshot, error) { return snap, nil }}
	if got, ok := reviewEnded(loop.verifyPublishedHead(ctx, "previous", "")); !ok || got != reviewMerged {
		t.Fatalf("admission = %v, %v", got, ok)
	}
	tr.observeMerge(github.PRSnapshot{URL: testPRURL, State: "MERGED"})
	tr.finishIssue(ResultMerged)
	r := runForIssue(t, env.runs(), 7)
	if ev := r.Delivery; ev == nil || ev.HeadSHA != snap.HeadSHA || !ev.At.Equal(at) {
		t.Fatalf("delivery evidence = %+v, want head %s at %s", ev, snap.HeadSHA, at)
	}
}

func TestMergeEvidenceBeforeConflictRepair(t *testing.T) {
	env := startTeleEnv(t, 1, nil)
	snap := mergedSnapshot(testPRURL, time.Now().Add(-time.Minute).UTC())
	snap.URLVerified, snap.Number, snap.HeadRefName = true, 9, "feat/issue-7-x"
	repair := publishedRepair{repo: "o/r", tele: env.tele, logger: env.logger}
	action, err := repair.repair(context.Background(), snap, &prRepairState{})
	if err != nil || !action.stop || action.outcome != monitorMerged {
		t.Fatalf("repair = %+v, %v", action, err)
	}
	ev := runForIssue(t, env.runs(), 7).Delivery
	if ev == nil || ev.Kind != store.DeliveryMerged || ev.HeadSHA != snap.HeadSHA || !ev.At.Equal(snap.MergedAt) {
		t.Fatalf("merge evidence = %+v, want head %s at %s", ev, snap.HeadSHA, snap.MergedAt)
	}
}

func TestNonMergeResultsCarryNoDeliveryEvidence(t *testing.T) {
	env := startTeleEnv(t, 2, nil)
	for i, res := range []Result{ResultHandoff, ResultEscalated, ResultFailed, ResultCanceled} {
		tr := env.tele.beginIssue(1, &github.Issue{Number: 20 + i})
		tr.published(issuePR(20+i), "feat/issue-x")
		tr.finishIssue(res)
	}
	for i, action := range []conflictAction{{head: "abc"}, {stop: true, outcome: monitorClosed}} {
		tr := env.tele.beginRepair(github.PRSnapshot{URL: issuePR(30 + i), HeadRefName: fmt.Sprintf("feat/issue-%d-x", 30+i)})
		tr.finishRepair(false, action, nil)
	}
	for _, r := range env.runs() {
		if r.Delivery != nil {
			t.Errorf("run for issue %d (%s %q) has evidence %+v", r.IssueNumber, r.Status, r.Summary, r.Delivery)
		}
	}
}

func TestRepairObservingMergeCompletesCycle(t *testing.T) {
	env := startTeleEnv(t, 1, nil)
	const pr = "https://github.com/o/r/pull/12"
	first := env.tele.beginIssue(1, &github.Issue{Number: 12})
	first.published(pr, "feat/issue-12-x")
	first.finishIssue(ResultEscalated)

	repaired := env.tele.beginRepair(github.PRSnapshot{URL: pr, HeadRefName: "feat/issue-12-x"})
	repaired.finishRepair(false, conflictAction{head: "abc"}, nil)
	waitTasks(t, env, repaired.sum.RunID, store.TaskWaiting)

	merged := env.tele.beginRepair(github.PRSnapshot{URL: pr, HeadRefName: "feat/issue-12-x"})
	mergedAt := time.Date(2026, 12, 25, 1, 0, 0, 0, time.UTC)
	obs := staticObserver(mergedSnapshot(pr, mergedAt))
	obs.read(withTrace(context.Background(), merged))
	merged.finishRepair(false, conflictAction{stop: true, outcome: monitorMerged}, nil)
	got := waitTasks(t, env, merged.sum.RunID, store.TaskSucceeded)
	if !got.EffectiveAt.Equal(mergedAt) || len(got.RunIDs) != 3 || got.Runs.Escalated != 1 {
		t.Errorf("outcome = %+v, want one cycle merged at %s", got, mergedAt)
	}
	r := runByID(t, env.runs(), merged.sum.RunID)
	if r.Summary != store.SummaryMerged || r.Delivery == nil || r.Status != store.StatusSucceeded {
		t.Errorf("repair run = %s %q %+v, want merged evidence", r.Status, r.Summary, r.Delivery)
	}
}

func waitTasks(t *testing.T, env *teleEnv, runID string, want store.TaskStatus) store.CycleOutcome {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		tasks := env.w.Snapshot().Tasks
		for _, group := range [][]store.CycleOutcome{tasks.Active, tasks.Waiting, tasks.History} {
			for _, c := range group {
				if slices.Contains(c.RunIDs, runID) && c.Status == want {
					return c
				}
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("run %s never reached %s: %+v", runID, want, tasks)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestReadyWatcherMergeRecordsEvidence(t *testing.T) {
	env := startTeleEnv(t, 1, nil)
	const pr = "https://github.com/o/r/pull/14"
	tr := env.tele.beginRecovered(github.PRIssueClaim{IssueNumber: 14, PRURL: pr, HeadRef: "feat/issue-14-x"})
	mergedAt := time.Date(2026, 12, 20, 8, 0, 0, 0, time.UTC)
	p := &PendingReadyPR{
		observer: &readyPRObserver{mergeObserver: staticObserver(mergedSnapshot(pr, mergedAt))},
		issue:    14, trace: tr,
	}
	if got := p.Observe(context.Background()); got.Terminal != readypr.Merged {
		t.Fatalf("observation = %+v, want merged", got)
	}
	p.Finish(readypr.Merged)
	r := runForIssue(t, env.runs(), 14)
	if r.Delivery == nil || !r.Delivery.At.Equal(mergedAt) || r.Delivery.PRURL != pr {
		t.Errorf("evidence = %+v, want merge at %s", r.Delivery, mergedAt)
	}
}

func TestArchiveNoWorkEvidenceAfterFailedRun(t *testing.T) {
	env := startTeleEnv(t, 1, nil)
	ms := github.MilestoneInfo{Number: 5, Title: "release/5"}
	tr := env.tele.BeginArchive(ms, []string{"alpha"})
	tr.Finish("", fmt.Errorf("resume: %w", ErrArchiveNotNeeded))
	waitTasks(t, env, tr.tr.sum.RunID, store.TaskFailed)
	tr.ConfirmNoWork()
	tr.ConfirmNoWork()
	got := waitTasks(t, env, tr.tr.sum.RunID, store.TaskSucceeded)
	if got.Reason != store.DeliveryNoWork || got.PRURL != "" || got.Runs.Failed != 1 {
		t.Errorf("outcome = %+v, want no-work success over a failed run", got)
	}
	var nilTrace *ArchiveTrace
	nilTrace.ConfirmNoWork()
	r := runByID(t, env.runs(), tr.tr.sum.RunID)
	if r.Status != store.StatusFailed || r.Delivery == nil || r.Delivery.Kind != store.DeliveryNoWork {
		t.Errorf("run = %s %+v, want failed physical run with no-work evidence", r.Status, r.Delivery)
	}
}
