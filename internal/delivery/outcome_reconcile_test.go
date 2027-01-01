package delivery

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"dumb-factory/internal/github"
	"dumb-factory/internal/store"
	"dumb-factory/internal/testcmd"
)

type stepClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *stepClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *stepClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

type settledCycle struct {
	cycleID  string
	evidence store.DeliveryEvidence
}

type fakeLedger struct {
	mu      sync.Mutex
	pending []store.UnresolvedDelivery
	settled []settledCycle
	reject  bool
}

func (l *fakeLedger) UnresolvedDeliveries() []store.UnresolvedDelivery {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]store.UnresolvedDelivery(nil), l.pending...)
}

func (l *fakeLedger) SettleCycle(cycleID string, e store.DeliveryEvidence) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.reject {
		return false
	}
	l.settled = append(l.settled, settledCycle{cycleID, e})
	return true
}

func outcomePR(n int) string { return "https://github.com/o/r/pull/" + strconv.Itoa(n) }

func outcomeSnapshot(n int, state, mergedAt, closedAt string) string {
	return renderResponse("outcome-snapshot.json", map[string]any{
		"Number": n, "URL": outcomePR(n), "State": state, "MergedAt": mergedAt, "ClosedAt": closedAt,
	})
}

type outcomeGH struct {
	calls string
	fail  string
}

func installOutcomeGH(t *testing.T, prs map[int]string) outcomeGH {
	t.Helper()
	requireProcessTier(t)
	dir := t.TempDir()
	testcmd.Install(t, filepath.Join(dir, "gh"), "outcome-gh")
	gh := outcomeGH{calls: filepath.Join(dir, "calls"), fail: filepath.Join(dir, "fail")}
	t.Setenv("PATH", dir)
	t.Setenv("OUTCOME_CALLS", gh.calls)
	t.Setenv("OUTCOME_FAIL", gh.fail)
	for n, body := range prs {
		t.Setenv("OUTCOME_PR_"+strconv.Itoa(n), body)
	}
	return gh
}

func (g outcomeGH) viewed(t *testing.T) []string {
	t.Helper()
	raw, err := os.ReadFile(g.calls)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 3 || fields[0] != "pr" || fields[1] != "view" {
			t.Fatalf("unexpected gh call %q", line)
		}
		out = append(out, fields[2])
	}
	return out
}

func beginWaiting(t *testing.T, w *store.Writer, r store.RunSummary, status store.Status, summary string) store.RunSummary {
	t.Helper()
	r, err := w.Begin(r)
	if err != nil {
		t.Fatal(err)
	}
	r.Status, r.Summary = status, summary
	if status == store.StatusSucceeded {
		r.Stage = store.StageCompleted
	} else {
		r.Stage = store.StageWaitingMerge
	}
	now := w.Now()
	r.FinishedAt = &now
	w.Update(r, nil)
	return r
}

func issueAt(n int) store.RunSummary {
	return store.RunSummary{Kind: store.KindIssue, BlueprintID: store.BlueprintIssue, IssueNumber: n, PRURL: outcomePR(n),
		Steps: []store.Step{{StageID: stageIDImplementation, Attempt: 1, Status: "success", DurationMS: 5, CostUSD: ptrTo(2.0)}}}
}

func archiveAt(milestone, pr int) store.RunSummary {
	r := store.RunSummary{Kind: store.KindArchive, BlueprintID: store.BlueprintArchive, MilestoneNumber: milestone, Milestone: "release/" + strconv.Itoa(milestone)}
	if pr > 0 {
		r.PRURL = outcomePR(pr)
	}
	return r
}

func waitUnresolvedCount(t *testing.T, w *store.Writer, want int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for len(w.UnresolvedDeliveries()) != want {
		if time.Now().After(deadline) {
			t.Fatalf("unresolved = %+v, want %d", w.UnresolvedDeliveries(), want)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestOutcomeReconcilerSettlesDowntimeThroughWriter(t *testing.T) {
	const mergedAt, closedAt = "2026-12-24T22:00:00Z", "2026-12-24T23:30:00+01:00"
	gh := installOutcomeGH(t, map[int]string{
		1: outcomeSnapshot(1, "MERGED", mergedAt, mergedAt),
		2: outcomeSnapshot(2, "CLOSED", "", closedAt),
		3: outcomeSnapshot(3, "OPEN", "", ""),
		4: outcomeSnapshot(4, "MERGED", mergedAt, mergedAt),
		5: outcomeSnapshot(5, "CLOSED", "", closedAt),
		6: strings.Replace(outcomeSnapshot(6, "MERGED", mergedAt, mergedAt), outcomePR(6), outcomePR(60), 1),
	})
	writerClock := &stepClock{now: time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)}
	env := startTeleEnv(t, 1, writerClock.Now)
	w := env.w
	ready := beginWaiting(t, w, issueAt(1), store.StatusSucceeded, store.SummaryReady)
	interrupted := beginWaiting(t, w, issueAt(2), store.StatusInterrupted, "")
	open := beginWaiting(t, w, issueAt(3), store.StatusEscalated, "escalated to a human")
	archived := beginWaiting(t, w, archiveAt(4, 4), store.StatusInterrupted, "")
	noWork := beginWaiting(t, w, archiveAt(4, 0), store.StatusFailed, "archive failed")
	closedArchive := beginWaiting(t, w, archiveAt(5, 5), store.StatusInterrupted, "")
	closedNoWork := beginWaiting(t, w, archiveAt(5, 0), store.StatusFailed, "archive failed")
	stale := beginWaiting(t, w, issueAt(6), store.StatusSucceeded, store.SummaryReady)
	for _, id := range []string{noWork.RunID, closedNoWork.RunID} {
		if !w.RecordDelivery(id, store.DeliveryEvidence{Kind: store.DeliveryNoWork, At: w.Now()}) {
			t.Fatal("no-work evidence dropped")
		}
	}
	waitUnresolvedCount(t, w, 6)
	if got := waitTasks(t, env, noWork.RunID, store.TaskFailed); got.Reason != "" {
		t.Fatalf("no-work before the PR check = %+v, want deferred", got)
	}

	clock := &stepClock{now: time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)}
	o := NewOutcomeReconciler("o/r", w, github.FetchPRSnapshot, clock.Now, env.logger)
	rep := o.Reconcile(context.Background())
	if rep.Checked != 6 || rep.Settled != 4 || rep.Failed {
		t.Fatalf("first pass = %+v, want six checks and four settlements", rep)
	}

	merged := time.Date(2026, 12, 24, 22, 0, 0, 0, time.UTC)
	closed := time.Date(2026, 12, 24, 22, 30, 0, 0, time.UTC)
	for _, c := range []struct {
		name   string
		run    string
		status store.TaskStatus
		reason store.DeliveryKind
		at     time.Time
	}{
		{"ready merged", ready.RunID, store.TaskSucceeded, store.DeliveryMerged, merged},
		{"closed without merge", interrupted.RunID, store.TaskFailed, store.DeliveryClosed, closed},
		{"archive merged despite no work", noWork.RunID, store.TaskSucceeded, store.DeliveryMerged, merged},
		{"archive closed then no work", closedNoWork.RunID, store.TaskSucceeded, store.DeliveryNoWork, time.Time{}},
	} {
		got := waitTasks(t, env, c.run, c.status)
		if got.Reason != c.reason || !c.at.IsZero() && !got.EffectiveAt.Equal(c.at) {
			t.Errorf("%s = %s/%q at %s, want %s/%q at %s", c.name, got.Status, got.Reason, got.EffectiveAt, c.status, c.reason, c.at)
		}
	}
	if got := waitTasks(t, env, open.RunID, store.TaskEscalated); got.Reason != "" {
		t.Errorf("open PR outcome = %+v, want unchanged", got)
	}
	if got := waitTasks(t, env, stale.RunID, store.TaskWaiting); got.Reason != "" {
		t.Errorf("stale response outcome = %+v, want unchanged", got)
	}
	if got := waitTasks(t, env, ready.RunID, store.TaskSucceeded); got.Usage.CostUSD.Total == nil || *got.Usage.CostUSD.Total != 2 || got.Runs.Succeeded != 1 {
		t.Errorf("merged usage = %+v runs %+v, want unchanged", got.Usage.CostUSD, got.Runs)
	}
	waitUnresolvedCount(t, w, 2)

	if rep := o.Reconcile(context.Background()); rep.Checked != 0 {
		t.Errorf("repeated read = %+v, want throttled", rep)
	}
	clock.advance(outcomeRecheck)
	if rep := o.Reconcile(context.Background()); rep.Checked != 2 || rep.Settled != 0 {
		t.Errorf("refresh = %+v, want only the open and stale PRs", rep)
	}
	got := gh.viewed(t)
	if len(got) != 8 || strings.Join(got[6:], ",") != "3,6" && strings.Join(got[6:], ",") != "6,3" {
		t.Errorf("gh pr view calls = %v, want six then 3 and 6", got)
	}

	runs := env.runs()
	for _, r := range runs {
		if r.RunID == archived.RunID && (r.Delivery == nil || r.Delivery.Kind != store.DeliveryMerged || r.Status != store.StatusInterrupted) {
			t.Errorf("archive PR run = %s %+v, want merge evidence on the interrupted run", r.Status, r.Delivery)
		}
		if r.RunID == closedArchive.RunID && (r.PRClosure == nil || r.Delivery != nil) {
			t.Errorf("closed archive run = %+v %+v, want closure only", r.Delivery, r.PRClosure)
		}
		if r.RunID == interrupted.RunID && (r.Status != store.StatusInterrupted || r.Delivery != nil) {
			t.Errorf("closed issue run = %s %+v, want physical status kept", r.Status, r.Delivery)
		}
	}
}

func TestOutcomeReconcilerRecordsMergedHeadOnStartup(t *testing.T) {
	requireProcessTier(t)
	before := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	merged := before.Add(time.Hour)
	env := startTeleEnv(t, 1, func() time.Time { return before })
	run := beginWaiting(t, env.w, issueAt(1), store.StatusSucceeded, store.SummaryReady)
	old := runForIssue(t, env.runs(), 1)
	if old.Delivery != nil || old.ChangeSizes != nil {
		t.Fatalf("old run = %+v", old)
	}
	gh := installOutcomeGH(t, map[int]string{1: outcomeSnapshot(1, "MERGED", merged.Format(time.RFC3339), "")})
	restarted := startTeleEnvAt(t, env.root, 1, func() time.Time { return merged.Add(time.Hour) })
	reconciler := NewOutcomeReconciler("o/r", restarted.w, github.FetchPRSnapshot, restarted.w.Now, restarted.logger)
	if got := reconciler.Reconcile(context.Background()); got.Checked != 1 || got.Settled != 1 || got.Failed {
		t.Fatalf("startup reconciliation = %+v", got)
	}
	waitTasks(t, restarted, run.RunID, store.TaskSucceeded)
	recovered := runForIssue(t, restarted.runs(), 1)
	if ev := recovered.Delivery; ev == nil || ev.Kind != store.DeliveryMerged || !ev.At.Equal(merged) || ev.HeadSHA != "abc" {
		t.Fatalf("startup merge evidence = %+v", ev)
	}
	if got := gh.viewed(t); len(got) != 1 || got[0] != "1" {
		t.Fatalf("GitHub reads = %v", got)
	}
}

func TestOutcomeReconcilerGitHubFailureLeavesCyclesEligible(t *testing.T) {
	gh := installOutcomeGH(t, map[int]string{
		1: outcomeSnapshot(1, "MERGED", "2026-12-24T22:00:00Z", ""),
		2: outcomeSnapshot(2, "MERGED", "2026-12-24T22:00:00Z", ""),
	})
	testcmd.Write(gh.fail, "")
	ledger := &fakeLedger{pending: []store.UnresolvedDelivery{
		{CycleID: "c1", Repository: "o/r", PRURL: outcomePR(1)},
		{CycleID: "c2", Repository: "o/r", PRURL: outcomePR(2)},
	}}
	clock := &stepClock{now: time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)}
	o := NewOutcomeReconciler("o/r", ledger, github.FetchPRSnapshot, clock.Now, discardLogger())

	if rep := o.Reconcile(context.Background()); !rep.Failed || rep.Checked != 1 || rep.Settled != 0 {
		t.Fatalf("failed pass = %+v, want one failed lookup and a stop", rep)
	}
	clock.advance(time.Minute)
	if rep := o.Reconcile(context.Background()); rep.Checked != 0 {
		t.Errorf("pass during backoff = %+v, want no lookups", rep)
	}
	if err := os.Remove(gh.fail); err != nil {
		t.Fatal(err)
	}
	clock.advance(outcomeRecheck)
	rep := o.Reconcile(context.Background())
	if rep.Failed || rep.Settled != 2 {
		t.Fatalf("recovered pass = %+v, want both settled", rep)
	}
	if got := gh.viewed(t); len(got) != 3 || got[0] != "1" || got[1] != "2" || got[2] != "1" {
		t.Errorf("gh calls = %v, want the untried PR first after the failure", got)
	}
	if len(ledger.settled) != 2 || ledger.settled[0].cycleID != "c2" || ledger.settled[0].evidence.Kind != store.DeliveryMerged {
		t.Errorf("settled = %+v", ledger.settled)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	clock.advance(outcomeRecheck)
	if rep := o.Reconcile(ctx); rep.Checked != 0 || rep.Failed {
		t.Errorf("canceled pass = %+v", rep)
	}
}

func TestOutcomeReconcilerSelection(t *testing.T) {
	var pending []store.UnresolvedDelivery
	for n := 1; n <= 12; n++ {
		pending = append(pending, store.UnresolvedDelivery{CycleID: "c" + strconv.Itoa(100+n), PRURL: outcomePR(n)})
	}
	pending = append(pending,
		store.UnresolvedDelivery{CycleID: "c201", Repository: "o/r", PRURL: outcomePR(20)},
		store.UnresolvedDelivery{CycleID: "c202", Repository: "O/R", PRURL: outcomePR(20) + "/"},
		store.UnresolvedDelivery{CycleID: "c203", Repository: "x/y", PRURL: "https://github.com/x/y/pull/1"},
		store.UnresolvedDelivery{CycleID: "c204", PRURL: "not a PR"},
	)
	ledger := &fakeLedger{pending: pending}
	var seen []string
	snapshot := func(_ context.Context, repo, prURL string) (github.PRSnapshot, error) {
		if repo != "o/r" {
			t.Errorf("repo = %q", repo)
		}
		seen = append(seen, prURL)
		return github.PRSnapshot{URL: prURL, URLVerified: true, State: "OPEN"}, nil
	}
	clock := &stepClock{now: time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)}
	o := NewOutcomeReconciler("o/r", ledger, snapshot, clock.Now, discardLogger())

	if rep := o.Reconcile(context.Background()); rep.Checked != outcomeBatch || rep.Settled != 0 {
		t.Fatalf("first pass = %+v, want one batch", rep)
	}
	clock.advance(time.Minute)
	if rep := o.Reconcile(context.Background()); rep.Checked != 2 {
		t.Errorf("second pass = %+v, want the two unchecked PRs", rep)
	}
	if len(seen) != 12 || seen[10] != outcomePR(11) || seen[11] != outcomePR(12) {
		t.Errorf("lookups = %v", seen)
	}
	for _, pr := range seen {
		if strings.HasSuffix(pr, "/20") || strings.Contains(pr, "x/y") {
			t.Errorf("ambiguous or foreign PR %s was queried", pr)
		}
	}

	ledger.reject = true
	o = NewOutcomeReconciler("o/r", ledger, func(_ context.Context, _, prURL string) (github.PRSnapshot, error) {
		return github.PRSnapshot{URL: prURL, URLVerified: true, State: "MERGED", Merged: true, MergedAt: clock.Now()}, nil
	}, clock.Now, discardLogger())
	if rep := o.Reconcile(context.Background()); rep.Settled != 0 || rep.Checked != outcomeBatch {
		t.Errorf("dropped settlements = %+v, want none counted", rep)
	}
}

func TestTerminalEvidence(t *testing.T) {
	pr := outcomePR(9)
	mergedAt := time.Date(2026, 12, 24, 1, 0, 0, 0, time.UTC)
	closedAt := mergedAt.Add(time.Minute)
	for _, c := range []struct {
		name string
		snap github.PRSnapshot
		want store.DeliveryKind
		at   time.Time
	}{
		{"merged before closed", github.PRSnapshot{URL: pr, URLVerified: true, State: "MERGED", Merged: true, MergedAt: mergedAt, ClosedAt: closedAt}, store.DeliveryMerged, mergedAt},
		{"merged at only", github.PRSnapshot{URL: pr, URLVerified: true, State: "CLOSED", Merged: true, MergedAt: mergedAt, ClosedAt: closedAt}, store.DeliveryMerged, mergedAt},
		{"closed", github.PRSnapshot{URL: pr, URLVerified: true, State: "CLOSED", ClosedAt: closedAt}, store.DeliveryClosed, closedAt},
		{"merged without time", github.PRSnapshot{URL: pr, URLVerified: true, State: "MERGED"}, "", time.Time{}},
		{"closed without time", github.PRSnapshot{URL: pr, URLVerified: true, State: "CLOSED"}, "", time.Time{}},
		{"open", github.PRSnapshot{URL: pr, URLVerified: true, State: "OPEN"}, "", time.Time{}},
		{"unverified", github.PRSnapshot{URL: pr, State: "MERGED", Merged: true, MergedAt: mergedAt}, "", time.Time{}},
		{"other PR", github.PRSnapshot{URL: outcomePR(8), URLVerified: true, State: "MERGED", Merged: true, MergedAt: mergedAt}, "", time.Time{}},
	} {
		got, ok := terminalEvidence(c.snap, pr)
		if ok != (c.want != "") || got.Kind != c.want || !got.At.Equal(c.at) || ok && got.PRURL != pr {
			t.Errorf("%s = %+v %v, want %q at %s", c.name, got, ok, c.want, c.at)
		}
	}
}

func TestTerminalEvidencePreservesMergedHead(t *testing.T) {
	pr := outcomePR(9)
	snap := github.PRSnapshot{URL: pr, URLVerified: true, State: "MERGED", Merged: true, MergedAt: time.Now(), HeadSHA: "pr-head"}
	got, ok := terminalEvidence(snap, pr)
	if !ok || got.HeadSHA != snap.HeadSHA {
		t.Fatalf("evidence = %+v, %v", got, ok)
	}
}
