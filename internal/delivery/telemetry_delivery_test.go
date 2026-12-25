package delivery

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"dumb-factory/internal/github"
	"dumb-factory/internal/readypr"
	"dumb-factory/internal/store"
)

func mergedSnapshot(url string, at time.Time) github.PRSnapshot {
	return github.PRSnapshot{URL: url, State: "MERGED", Merged: true, MergedAt: at}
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
	}
}

func ptrTo[T any](v T) *T { return &v }

func issuePR(n int) string { return fmt.Sprintf("https://github.com/o/r/pull/%d", 100+n) }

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
		for _, c := range env.w.Snapshot().Tasks.History {
			if slices.Contains(c.RunIDs, runID) && c.Status == want {
				return c
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("run %s never reached %s: %+v", runID, want, env.w.Snapshot().Tasks.History)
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
