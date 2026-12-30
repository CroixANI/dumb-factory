package delivery

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
)

type pauseStopClock struct {
	*manualClock
	cancel context.CancelFunc
}

func (c pauseStopClock) NewTimer(time.Duration) runner.Timer {
	c.set(c.Now().Add(20 * time.Minute))
	c.cancel()
	return idleTimer{}
}

func TestPhaseTelemetryPause(t *testing.T) {
	for _, outcome := range []string{"work", "failed launch", "stop"} {
		t.Run(outcome, func(t *testing.T) {
			start := time.Date(2026, 12, 2, 20, 0, 0, 0, time.FixedZone("offset", 3600))
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var clock runner.Clock = advancingResumeClock{&firingClock{now: start}}
			reset := start.Add(20 * time.Minute)
			if outcome == "stop" {
				clock = pauseStopClock{&manualClock{now: start}, cancel}
				reset = start.Add(time.Hour)
			}
			env := startTeleEnv(t, 1, clock.Now)
			tr := env.tele.begin(store.BlueprintIssue, store.RunSummary{Kind: store.KindResume, IssueNumber: 1, Slot: 1})
			g := newProviderGate(nil, clock, false, "claude", discardLogger())
			pauseProvider(t, g.pauses, reset)
			if outcome == "failed launch" {
				g.authorize = func(context.Context, github.Issue) error { return errors.New("launch denied") }
			}
			w := issueWorker{gate: g}
			coder := staticCoder{res: &runner.CoderResult{Status: "success"}}
			_, err := w.implement(withTrace(ctx, tr), discardLogger(), &github.Issue{Number: 1}, "p", t.TempDir(), coder, "claude", fakeImplementationSnapshot)
			if (err == nil) != (outcome == "work") || (outcome == "stop" && !errors.Is(err, context.Canceled)) {
				t.Fatalf("implementation: %v", err)
			}
			if outcome == "stop" {
				tr.finishStopped()
			} else {
				tr.finishIssue(ResultFailed)
			}
			run := runForIssue(t, env.runs(), 1)
			if run.Phases == nil || len(run.Phases.LimitPauses) != 1 {
				t.Fatalf("phases: %+v", run.Phases)
			}
			pause := run.Phases.LimitPauses[0]
			if pause.Provider != "claude" || pause.Start != start.UTC() || pause.End == nil || *pause.End != start.UTC().Add(20*time.Minute) {
				t.Fatalf("pause: %+v", pause)
			}
			if (len(run.Steps) == 1) != (outcome == "work") {
				t.Fatalf("steps: %+v", run.Steps)
			}
			file, err := store.ReadTasks(env.store().TasksPath())
			if err != nil || len(file.Tasks) != 1 || file.Tasks[0].Phases.LimitPause != 20*time.Minute {
				t.Fatalf("file: %+v, %v", file, err)
			}
		})
	}
}

func TestPhaseTelemetryDraftAndRecovery(t *testing.T) {
	clock, advance := steppedClock()
	env := startTeleEnv(t, 1, clock)
	head := publishedSHA(0)
	tr := env.tele.beginIssue(1, &github.Issue{Number: 7})
	tr.published(testPRURL, "feat/issue-7-x")
	tr.phaseMilestone(store.MilestoneReady, testPRURL, head, store.ReadyConfirmed)
	tr.releaseSlot()
	o := readyObserverFixture()
	s := snap("MERGEABLE", "OPEN", head)
	reads := 0
	o.snapshot = func(context.Context, string, string) (github.PRSnapshot, error) { reads++; return s, nil }
	o.ciStatus = ciStatusOf(github.CIPassed, nil)
	p := PendingReadyPR{trace: tr, observer: o, registry: newPRRegistry()}
	advance(5 * time.Minute)
	p.Observe(context.Background())
	advance(55 * time.Minute)
	s.IsDraft = true
	draftAt := clock()
	p.Observe(context.Background())
	advance(time.Hour)
	p.Observe(context.Background())
	advance(11 * time.Hour)
	s.IsDraft = false
	s.State = "MERGED"
	p.Observe(context.Background())
	p.Finish(PRMerged)
	if reads != 4 {
		t.Fatalf("reads = %d", reads)
	}
	recovered := env.tele.beginRecovered(github.PRIssueClaim{PRURL: "https://github.com/o/r/pull/12", IssueNumber: 12, HeadSHA: head})
	recovered.finishIssue(ResultCanceled)
	runs := env.runs()
	events := runForIssue(t, runs, 7).Phases.Events
	if len(events) != 2 || events[0].Kind != store.ReadyConfirmed || events[1].Kind != store.DraftObserved || events[1].Time != draftAt {
		t.Fatalf("events: %+v", events)
	}
	events = runForIssue(t, runs, 12).Phases.Events
	if len(events) != 1 || events[0].Kind != store.ReadyObserved {
		t.Fatalf("recovered events: %+v", events)
	}
	file, err := store.ReadTasks(env.store().TasksPath())
	if err != nil || len(file.Tasks) != 1 {
		t.Fatalf("file: %+v, %v", file, err)
	}
	phases := file.Tasks[0].Phases
	if !phases.AfterReadyUnknown || len(phases.HumanWaits) != 1 || phases.HumanWaits[0].End.Sub(phases.HumanWaits[0].Start) != 55*time.Minute || len(phases.UnknownWaits) != 1 || *phases.UnknownWaits[0].Start != draftAt || *phases.UnknownWaits[0].End != clock() {
		t.Fatalf("phases: %+v", phases)
	}
}

func TestPhaseTelemetryRepairWithoutHandoff(t *testing.T) {
	clock, advance := steppedClock()
	env := startTeleEnv(t, 1, clock)
	old, head := publishedSHA(0), publishedSHA(1)
	tr := env.tele.beginIssue(1, &github.Issue{Number: 7})
	tr.published(testPRURL, "feat/issue-7-x")
	tr.phaseMilestone(store.MilestoneReady, testPRURL, old, store.ReadyConfirmed)
	end := tr.waitMerge()
	advance(10 * time.Minute)
	s := scriptedMonitor{snaps: []github.PRSnapshot{snap("MERGEABLE", "OPEN", old), snap("", "MERGED", head)}}
	m := s.monitor(old)
	m.onCI = func(ctx context.Context, snap github.PRSnapshot, _ *prRepairState) (conflictAction, error) {
		tr.observeCI(snap, github.CIStatus{Conclusion: github.CIFailed})
		tr.phase(store.RepairCI, old)
		step := tr.startStep(stepFix, "claude", "", 0, nil)
		snap.IsDraft = true
		reportWatchSnapshot(ctx, snap)
		advance(20 * time.Minute)
		tr.finishStep(step, stepOutcome{status: "success"})
		return conflictAction{head: head}, nil
	}
	m.sleep = func(context.Context, time.Duration) error { advance(time.Hour); return nil }
	if got := m.run(withTrace(context.Background(), tr)); got != monitorMerged || s.reads != 2 {
		t.Fatalf("monitor: %v, reads %d", got, s.reads)
	}
	end("merged")
	tr.finishIssue(ResultMerged)
	run := runForIssue(t, env.runs(), 7)
	if len(run.Phases.Events) != 3 || run.Phases.Events[2].HeadSHA != head || run.Phases.Events[2].Kind != store.ReadyConfirmed {
		t.Fatalf("events: %+v", run.Phases)
	}
	file, err := store.ReadTasks(env.store().TasksPath())
	if err != nil || len(file.Tasks) != 1 {
		t.Fatalf("file: %+v, %v", file, err)
	}
	p := file.Tasks[0].Phases
	if p.Fix != 20*time.Minute || p.AfterReady != 70*time.Minute || len(p.HumanWaits) != 0 || len(p.UnknownWaits) != 1 || p.UnknownWaits[0].Reason != store.WaitAfterReady {
		t.Fatalf("phases: %+v", p)
	}
}

func TestPhaseTelemetryForegroundResume(t *testing.T) {
	f := newResumeReviewFixture(t, approve())
	confirmUnheldApproval(t, f)
	p := newUnheldPromotionFixture(t, f)
	clock, _ := steppedClock()
	env := startTeleEnv(t, 1, clock)
	d := New(Options{Config: f.cfg, Owner: "o", Repo: "r", Slots: 1, Once: true, ReviewRecords: f.recs, Telemetry: env.tele, Logger: discardLogger()})
	result, err := d.runForegroundResume(context.Background(), 1, p.auth, &ResumeStep{})
	if err != nil {
		t.Fatal(err)
	}
	runs := env.runs()
	if len(runs) != 1 || runs[0].Kind != store.KindResume || runs[0].Phases == nil || len(runs[0].Phases.Events) != 1 {
		t.Fatalf("runs: %+v", runs)
	}
	e := runs[0].Phases.Events[0]
	if e.Kind != store.ReadyConfirmed || e.HeadSHA != result.Target.Head || e.Time != clock() {
		t.Fatalf("event: %+v", e)
	}
}

func TestPhaseTelemetryIncompleteCI(t *testing.T) {
	for _, result := range []string{"cancelled", "action_required"} {
		t.Run(result, func(t *testing.T) {
			clock, advance := steppedClock()
			env := startTeleEnv(t, 1, clock)
			head := publishedSHA(0)
			s := snap("MERGEABLE", "OPEN", head)
			tr := env.tele.beginIssue(1, &github.Issue{Number: 7})
			tr.published(s.URL, s.HeadRefName)
			tr.phaseMilestone(store.MilestoneReady, s.URL, head, store.ReadyConfirmed)
			advance(2 * time.Minute)
			tr.observeCI(s, github.CIStatus{Conclusion: github.CIPending})
			ctx := withTrace(context.Background(), tr)
			client := github.NewClient(func(context.Context, ...string) (string, error) {
				return strings.Replace(observedRunsJSON, "failure", result, 1), nil
			})
			advance(time.Minute)
			if f, err := observeFailedCI(ctx, client, "o/r", s); err != nil || f != nil {
				t.Fatalf("status: %v, %v", f, err)
			}
			if len(tr.sum.CIObservations) != 1 || tr.sum.CIObservations[0].Conclusion != store.CIPending {
				t.Fatalf("CI: %+v", tr.sum.CIObservations)
			}
			advance(7 * time.Minute)
			tr.repairStarted(1, s.URL, head, store.RetryCauseConflict)
			tr.finishIssue(ResultFailed)
			env.close(5 * time.Second)
			file, err := store.ReadTasks(env.store().TasksPath())
			if err != nil || len(file.Tasks) != 1 {
				t.Fatalf("file: %+v, %v", file, err)
			}
			p := file.Tasks[0].Phases
			if p.AfterReady != 10*time.Minute || len(p.HumanWaits) != 0 || len(p.UnknownWaits) != 0 {
				t.Fatalf("phases: %+v", p)
			}
		})
	}
}
