package delivery

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/github"
	"dumb-factory/internal/gitobject"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
)

const featureArchiveTestPR = "https://github.com/o/r/pull/31"

func featureComparisonRunner(enabled bool, calls *comparisonCalls) *archiveRunner {
	return &archiveRunner{cfg: &config.Config{Repo: "o/r", CompareArchivePlans: enabled}, repoRoot: "repo",
		comparer: fakeComparer(calls, plannedResult(), gitobject.ArchiveComparison{}, nil)}
}

func tracedFeatureArchive(t *testing.T, enabled bool, change func(*featureArchiveHarness)) (store.RunSummary, *comparisonCalls, error) {
	t.Helper()
	env := startTeleEnv(t, 1, nil)
	tr := env.tele.BeginFeatureArchive(7, []string{"beta", "alpha", "beta"})
	calls := &comparisonCalls{}
	h := newFeatureArchiveHarness()
	h.ctx = tr.Context(context.Background())
	h.observe = featureComparisonRunner(enabled, calls).featureArchiveObserver(7, discardLogger())
	if change != nil {
		change(h)
	}
	pub, err := h.run(t)
	tr.FinishFeature(pub, err)
	runs := env.runs()
	if len(runs) != 1 {
		t.Fatalf("runs = %+v, want one Feature archive run", runs)
	}
	return runs[0], calls, err
}

func TestFeatureArchiveComparisonRecordsFeatureIdentity(t *testing.T) {
	run, calls, err := tracedFeatureArchive(t, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	if calls.collects.Load() != 1 || calls.compares.Load() != 1 {
		t.Errorf("comparison read %d snapshots and %d commits, want 1 and 1", calls.collects.Load(), calls.compares.Load())
	}
	want := store.ArchiveComparison{Outcome: store.ArchiveComparisonMatch, FeatureNumber: 7, BaseSHA: publishedSHA(1), ArchiveSHA: publishedSHA(2)}
	if run.ArchiveComparison == nil || !reflect.DeepEqual(*run.ArchiveComparison, want) {
		t.Fatalf("comparison = %+v, want %+v", run.ArchiveComparison, want)
	}
	if run.FeatureNumber != 7 || run.MilestoneNumber != 0 || run.Kind != store.KindArchive || run.BlueprintID != store.BlueprintArchive ||
		run.Branch != featureArchiveTestBranch || !slices.Equal(run.ArchiveChanges, []string{"alpha", "beta"}) {
		t.Errorf("run identity = %+v", run)
	}
	if run.Status != store.StatusSucceeded || run.Summary != store.SummaryReady || run.PRURL != featureArchiveTestPR {
		t.Errorf("run outcome = %s %q %q, want a ready Feature archive PR", run.Status, run.Summary, run.PRURL)
	}
	if run.CycleID == "" {
		t.Error("Feature archive run has no cycle")
	}
}

func TestFeatureArchiveComparisonDisabledReadsNothing(t *testing.T) {
	run, calls, err := tracedFeatureArchive(t, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if calls.reads() != 0 || calls.plans.Load() != 0 {
		t.Errorf("disabled comparison read %d objects and planned %d times", calls.reads(), calls.plans.Load())
	}
	if run.ArchiveComparison != nil || run.PRURL != featureArchiveTestPR {
		t.Errorf("run = comparison %+v PR %q, want a published run without a comparison", run.ArchiveComparison, run.PRURL)
	}
}

func TestFeatureArchiveComparisonRequiresTheVerifiedHead(t *testing.T) {
	run, calls, err := tracedFeatureArchive(t, true, func(h *featureArchiveHarness) { h.checkout.HeadSHA = publishedSHA(3) })
	if err == nil {
		t.Fatal("a moved checkout was published")
	}
	if calls.reads() != 0 || run.ArchiveComparison != nil {
		t.Errorf("comparison ran on an unverified head: reads %d, result %+v", calls.reads(), run.ArchiveComparison)
	}
	if run.Status != store.StatusFailed || run.PRURL != "" {
		t.Errorf("run = %s %q, want a failed run without a PR", run.Status, run.PRURL)
	}

	var direct comparisonCalls
	got := fakeComparer(&direct, plannedResult(), gitobject.ArchiveComparison{}, nil).observe(context.Background(), archiveComparisonInput{
		target: comparisonTarget{feature: 7}, attempt: comparedAttempt(), checkoutHead: publishedSHA(3),
	})
	want := store.ArchiveComparison{Outcome: store.ArchiveComparisonSkipped, FeatureNumber: 7, BaseSHA: publishedSHA(1),
		ArchiveSHA: publishedSHA(2), Resumed: true, Reasons: []string{comparisonCheckoutMismatch}}
	if !reflect.DeepEqual(got, want) || direct.reads() != 0 {
		t.Errorf("mismatched head comparison = %+v after %d reads, want %+v", got, direct.reads(), want)
	}
}

func TestFeatureArchiveTraceOutcomes(t *testing.T) {
	for _, tc := range []struct {
		name    string
		pub     FeatureArchivePublication
		err     error
		status  store.Status
		summary string
	}{
		{name: "ready", pub: FeatureArchivePublication{URL: featureArchiveTestPR, Head: publishedSHA(2)}, status: store.StatusSucceeded, summary: store.SummaryReady},
		{name: "conflict", err: ErrFeatureArchiveConflict, status: store.StatusEscalated, summary: featureArchiveConflictSummary},
		{name: "canceled", err: context.Canceled, status: store.StatusInterrupted},
		{name: "quota", err: ErrFeatureArchiveQuota, status: store.StatusFailed, summary: featureArchiveFailedSummary},
		{name: "no PR", status: store.StatusFailed, summary: featureArchiveNoPRSummary},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := startTeleEnv(t, 1, nil)
			env.tele.BeginFeatureArchive(9, []string{"alpha"}).FinishFeature(tc.pub, tc.err)
			runs := env.runs()
			if len(runs) != 1 {
				t.Fatalf("runs = %+v", runs)
			}
			r := runs[0]
			if r.Status != tc.status || tc.summary != "" && r.Summary != tc.summary || r.FeatureNumber != 9 || r.PRURL != tc.pub.URL {
				t.Errorf("run = %s %q feature %d PR %q, want %s %q", r.Status, r.Summary, r.FeatureNumber, r.PRURL, tc.status, tc.summary)
			}
		})
	}
	var nilTele *Telemetry
	if tr := nilTele.BeginFeatureArchive(9, nil); tr != nil {
		t.Errorf("nil telemetry returned a trace")
	}
	(*ArchiveTrace)(nil).FinishFeature(FeatureArchivePublication{}, errors.New("ignored"))
}

type featureArchiveSnapshots struct {
	mu    sync.Mutex
	calls []string
	snap  github.PRSnapshot
}

func (f *featureArchiveSnapshots) read(_ context.Context, repo, prURL string) (github.PRSnapshot, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, repo+" "+prURL)
	return f.snap, nil
}

func featureArchiveCycle(t *testing.T, w *store.Writer, feature int, status store.TaskStatus) store.CycleOutcome {
	t.Helper()
	var got store.CycleOutcome
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		tasks := w.Snapshot().Tasks
		for _, group := range [][]store.CycleOutcome{tasks.Active, tasks.Waiting, tasks.History} {
			for _, c := range group {
				if c.FeatureNumber == feature && c.Status == status {
					return c
				}
				if c.FeatureNumber == feature {
					got = c
				}
			}
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("Feature #%d cycle = %+v, want status %s", feature, got, status)
	return got
}

func TestFeatureArchiveMergeReconcilesReadOnlyAfterCommandExit(t *testing.T) {
	root := t.TempDir()
	command := startTeleEnvAt(t, root, 1, nil)
	command.tele.BeginFeatureArchive(7, []string{"alpha"}).FinishFeature(FeatureArchivePublication{URL: featureArchiveTestPR, Number: 31, Head: publishedSHA(2)}, nil)
	waiting := featureArchiveCycle(t, command.w, 7, store.TaskWaiting)
	command.close(5 * time.Second)

	factory := startTeleEnvAt(t, root, 1, nil)
	clock := &stepClock{now: time.Now()}
	snapshots := &featureArchiveSnapshots{snap: github.PRSnapshot{URL: featureArchiveTestPR, URLVerified: true, State: "OPEN", HeadSHA: publishedSHA(2)}}
	reconciler := NewOutcomeReconciler("o/r", factory.w, snapshots.read, clock.Now, discardLogger())
	if rep := reconciler.Reconcile(context.Background()); rep.Checked != 1 || rep.Settled != 0 {
		t.Fatalf("open PR report = %+v, want one check without settlement", rep)
	}
	featureArchiveCycle(t, factory.w, 7, store.TaskWaiting)

	mergedAt := time.Now().Add(-time.Minute).UTC().Truncate(time.Second)
	snapshots.mu.Lock()
	snapshots.snap.State, snapshots.snap.Merged, snapshots.snap.MergedAt = "MERGED", true, mergedAt
	snapshots.mu.Unlock()
	clock.advance(outcomeRecheck + time.Minute)
	if rep := reconciler.Reconcile(context.Background()); rep.Checked != 1 || rep.Settled != 1 {
		t.Fatalf("merged PR report = %+v, want one settlement", rep)
	}
	merged := featureArchiveCycle(t, factory.w, 7, store.TaskSucceeded)
	if merged.CycleID != waiting.CycleID || merged.Reason != store.DeliveryMerged || !merged.EffectiveAt.Equal(mergedAt) ||
		merged.MilestoneNumber != 0 || merged.Kind != store.KindArchive {
		t.Errorf("merged cycle = %+v, want the waiting Feature archive cycle %s merged without a milestone", merged, waiting.CycleID)
	}
	if want := []string{"o/r " + featureArchiveTestPR, "o/r " + featureArchiveTestPR}; !slices.Equal(snapshots.calls, want) {
		t.Errorf("GitHub reads = %v, want only the PR snapshot", snapshots.calls)
	}
	runs := factory.runs()
	if len(runs) != 1 || runs[0].Summary != store.SummaryReady || runs[0].Delivery == nil || runs[0].Delivery.Kind != store.DeliveryMerged {
		t.Fatalf("runs = %+v, want the command run with merge evidence and no repair run", runs)
	}
}

func TestFeatureArchiveTraceRecordsCoderStepAsArchive(t *testing.T) {
	env := startTeleEnv(t, 1, nil)
	tr := env.tele.BeginFeatureArchive(7, []string{"alpha", "beta"})
	h := newFeatureArchiveHarness()
	h.ctx = tr.Context(context.Background())
	h.coder.step = func(int, string, string) (*runner.CoderResult, error) { return success() }
	pub, err := h.run(t)
	tr.FinishFeature(pub, err)
	if err != nil {
		t.Fatal(err)
	}
	runs := env.runs()
	if len(runs) != 1 || len(runs[0].Steps) != 1 || runs[0].Steps[0].StageID != stageIDArchive {
		t.Fatalf("runs = %+v, want one archive step", runs)
	}
}
