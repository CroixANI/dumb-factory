package delivery

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/github"
	"dumb-factory/internal/readypr"
	"dumb-factory/internal/store"
	"dumb-factory/internal/testcmd"
)

func transitionLabels(r store.RunSummary) []string {
	var out []string
	for _, t := range r.StageTransitions {
		label := string(t.Stage)
		if t.StageID != "" {
			label += "/" + t.StageID
		}
		if t.Outcome != store.StatusRunning {
			label += "=" + string(t.Outcome)
		}
		if t.Reason != "" {
			label += "(" + t.Reason + ")"
		}
		out = append(out, label)
	}
	return out
}

func checkTransitionOrder(t *testing.T, r store.RunSummary) {
	t.Helper()
	for i := 1; i < len(r.StageTransitions); i++ {
		if r.StageTransitions[i].Time.Before(r.StageTransitions[i-1].Time) {
			t.Fatalf("transition %d moves back in time: %+v", i, r.StageTransitions)
		}
	}
}

func ciStatusOf(conclusion string, failed *github.FailedRunAttempt) func(context.Context, string, github.PRSnapshot) (github.CIStatus, error) {
	return func(context.Context, string, github.PRSnapshot) (github.CIStatus, error) {
		return github.CIStatus{Conclusion: conclusion, Failed: failed}, nil
	}
}

func TestPostReadyConflictRepairFollowedByFreshApproval(t *testing.T) {
	clock, advance := steppedClock()
	env := startTeleEnv(t, 2, clock)
	tr := env.tele.beginIssue(1, &github.Issue{Number: 7})
	oldHead, newHead := publishedSHA(0), publishedSHA(1)

	code := tr.startStep(stepImplement, "claude", "opus", 0, nil)
	advance(time.Minute)
	tr.finishStep(code, stepOutcome{status: "success"})
	tr.stage(store.StagePublishingPR)
	tr.published(testPRURL, "feat/issue-7-x")
	tr.milestone(store.MilestonePublished, testPRURL, oldHead)
	review := tr.startStep(stepReview, "claude", "opus", 1, nil)
	advance(time.Minute)
	tr.finishStep(review, stepOutcome{status: "approve"})
	tr.milestone(store.MilestoneApproved, testPRURL, oldHead)
	tr.milestone(store.MilestoneReady, testPRURL, oldHead)
	tr.releaseSlot()

	observer := readyObserverFixture()
	current := snap("MERGEABLE", "OPEN", oldHead)
	observer.snapshot = func(context.Context, string, string) (github.PRSnapshot, error) { return current, nil }
	observer.ciStatus = ciStatusOf(github.CIPassed, nil)
	p := &PendingReadyPR{observer: observer, registry: newPRRegistry(), trace: tr}
	advance(time.Minute)
	p.Observe(context.Background())
	p.Observe(context.Background())
	if ci, ok := tr.sum.CIForHead(testPRURL, oldHead); !ok || ci.Conclusion != store.CIPassed || len(tr.sum.CIObservations) != 1 {
		t.Fatalf("CI before repair = %+v", tr.sum.CIObservations)
	}

	p.repair = func(_ context.Context, _ int, pending *PendingReadyPR, request readypr.Repair) readypr.Outcome {
		if !request.Conflict {
			t.Errorf("repair request = %+v", request)
		}
		repair := pending.trace.startStep(stepConflict, "claude", "opus", 0, nil)
		advance(2 * time.Minute)
		pending.trace.finishStep(repair, stepOutcome{status: "success"})
		pending.observer.state.recordPush(oldHead, newHead)
		pending.trace.milestone(store.MilestoneHeadChanged, testPRURL, newHead)
		if _, ok := pending.trace.sum.CurrentApproval(); ok {
			t.Error("approval survived the repaired head")
		}
		if _, ok := pending.trace.sum.CIForHead(testPRURL, newHead); ok {
			t.Error("CI success carried to the repaired head")
		}
		fresh := pending.trace.startStep(stepReview, "claude", "opus", 2, nil)
		advance(time.Minute)
		pending.trace.finishStep(fresh, stepOutcome{status: "approve"})
		pending.trace.milestone(store.MilestoneApproved, testPRURL, newHead)
		pending.trace.milestone(store.MilestoneReady, testPRURL, newHead)
		return ""
	}
	advance(5 * time.Minute)
	if got := p.Repair(context.Background(), 2, readypr.Repair{Head: oldHead, Conflict: true}); got != "" {
		t.Fatalf("repair outcome = %q", got)
	}
	current = snap("MERGEABLE", "OPEN", newHead)
	observer.ciStatus = ciStatusOf(github.CIPending, nil)
	advance(time.Minute)
	p.Observe(context.Background())
	advance(time.Minute)
	p.Finish(readypr.Merged)

	r := runForIssue(t, env.runs(), 7)
	want := []string{
		"preparing_worktree", "coding/implementation", "publishing_pr", "reviewing/review",
		"waiting_merge/" + stageIDMergeWait + "(ready)", "fixing(conflict)", "fixing/" + stageIDConflictRepair + "(conflict)", "reviewing/review",
		"waiting_merge/" + stageIDMergeWait + "(ready)", "completed=succeeded",
	}
	if got := transitionLabels(r); !slices.Equal(got, want) {
		t.Fatalf("transitions = %v\nwant %v", got, want)
	}
	checkTransitionOrder(t, r)
	for _, tr := range r.StageTransitions {
		if tr.StageID == "" {
			continue
		}
		if tr.OccurrenceID == "" || !strings.HasPrefix(tr.OccurrenceID, r.CycleID+"/"+tr.StageID+"/") {
			t.Errorf("transition %s#%d occurrence %q in cycle %q", tr.StageID, tr.Attempt, tr.OccurrenceID, r.CycleID)
		}
	}
	reviews := slices.DeleteFunc(slices.Clone(r.StageTransitions), func(t store.StageTransition) bool { return t.StageID != stageIDReview })
	if len(reviews) != 2 || reviews[0].OccurrenceID == reviews[1].OccurrenceID {
		t.Errorf("review rounds share an occurrence: %+v", reviews)
	}
	if a, ok := r.CurrentApproval(); !ok || a.HeadSHA != newHead {
		t.Errorf("fresh approval = %+v %v", a, ok)
	}
	if ready, ok := r.CurrentReady(); !ok || ready.HeadSHA != newHead {
		t.Errorf("confirmed Ready = %+v %v", ready, ok)
	}
	if ci, ok := r.CIForHead(testPRURL, newHead); !ok || ci.Conclusion != store.CIPending {
		t.Errorf("CI on repaired head = %+v %v", ci, ok)
	}
	if ci, ok := r.CIForHead(testPRURL, oldHead); !ok || ci.Conclusion != store.CIPassed {
		t.Errorf("CI on original head = %+v %v", ci, ok)
	}
	if len(r.CIObservations) != 2 {
		t.Errorf("CI observations = %+v", r.CIObservations)
	}
	log, err := env.store().ReadEvents(r.RunID)
	if err != nil {
		t.Fatal(err)
	}
	var logged []string
	for _, e := range log.Events {
		if e.Type == store.EventCI && e.CI != nil {
			logged = append(logged, e.CI.HeadSHA+"="+e.CI.Conclusion)
		}
	}
	if !slices.Equal(logged, []string{oldHead + "=passed", newHead + "=pending"}) {
		t.Errorf("logged CI = %v", logged)
	}
}

func TestMergeMonitoringWithoutEvidenceInventsNothing(t *testing.T) {
	clock, advance := steppedClock()
	env := startTeleEnv(t, 1, clock)
	tr := env.tele.beginIssue(1, &github.Issue{Number: 7})
	tr.published(testPRURL, "feat/issue-7-x")
	tr.milestone(store.MilestonePublished, testPRURL, publishedSHA(0))
	end := tr.waitMerge()
	advance(time.Minute)
	tr.observeCI(snap("MERGEABLE", "OPEN", publishedSHA(0)), github.CIStatus{})
	tr.observeCI(snap("MERGEABLE", "OPEN", ""), github.CIStatus{Conclusion: github.CIPassed})
	other := snap("MERGEABLE", "OPEN", publishedSHA(0))
	other.URL = "https://github.com/o/r/pull/10"
	tr.observeCI(other, github.CIStatus{Conclusion: github.CIPassed})

	observer := readyObserverFixture()
	observer.snapshot = func(context.Context, string, string) (github.PRSnapshot, error) {
		return snap("MERGEABLE", "OPEN", publishedSHA(0)), nil
	}
	errCI := errors.New("incomplete workflow list")
	observer.ciStatus = func(context.Context, string, github.PRSnapshot) (github.CIStatus, error) {
		return github.CIStatus{}, errCI
	}
	p := &PendingReadyPR{observer: observer, registry: newPRRegistry(), trace: tr}
	if o := p.Observe(context.Background()); !errors.Is(o.Err, errCI) {
		t.Fatalf("observation = %+v", o)
	}
	advance(time.Minute)
	end(string(PRMerged))
	tr.finishIssue(ResultMerged)

	r := runForIssue(t, env.runs(), 7)
	if got, want := transitionLabels(r), []string{"preparing_worktree", "waiting_merge/" + stageIDMergeWait, "completed=succeeded"}; !slices.Equal(got, want) {
		t.Fatalf("transitions = %v, want %v", got, want)
	}
	if got, want := milestoneKinds(r), []string{store.MilestoneClaimed, store.MilestonePublished, store.MilestoneMerged}; !slices.Equal(got, want) {
		t.Fatalf("milestones = %v, want %v", got, want)
	}
	if _, ok := r.CurrentReady(); ok {
		t.Error("Ready recorded without proof")
	}
	if _, ok := r.CurrentApproval(); ok {
		t.Error("approval recorded without review")
	}
	if len(r.CIObservations) != 0 {
		t.Errorf("CI recorded without a conclusion: %+v", r.CIObservations)
	}
	if got := r.ReadyWait(clock()); got != 0 {
		t.Errorf("ready wait = %v without Ready evidence", got)
	}
}

func TestReadyObservationRecordsFailedRunFromGitHub(t *testing.T) {
	requireProcessTier(t)
	dir := t.TempDir()
	testcmd.Install(t, filepath.Join(dir, "gh"), "ready-observation-gh")
	t.Setenv("PATH", dir)
	env := startTeleEnv(t, 1, nil)
	tr := env.tele.beginIssue(1, &github.Issue{Number: 7})
	tr.published(testPRURL, "feat/issue-7-x")
	tr.releaseSlot()
	p := &PendingReadyPR{observer: readyObserverFixture(), trace: tr}
	if got := p.Observe(context.Background()); got.Err != nil || got.Repair.Failed == nil {
		t.Fatalf("observation = %+v", got)
	}
	tr.finish(store.StatusInterrupted, "", "stopped by shutdown")

	r := runForIssue(t, env.runs(), 7)
	ci, ok := r.CIForHead(testPRURL, publishedSHA(0))
	if !ok || ci.Conclusion != store.CIFailed || ci.RunID != 7 || ci.RunAttempt != 2 || ci.PR != 9 || len(r.CIObservations) != 1 {
		t.Fatalf("CI observations = %+v", r.CIObservations)
	}
	if got := transitionLabels(r); got[len(got)-1] != "waiting_merge=interrupted(interruption)" {
		t.Fatalf("transitions = %v", got)
	}
}

func TestObserveFailedCIRecordsEachConclusion(t *testing.T) {
	env := startTeleEnv(t, 1, nil)
	tr := env.tele.beginIssue(1, &github.Issue{Number: 7})
	tr.published(testPRURL, "feat/issue-7-x")
	ctx := withTrace(context.Background(), tr)
	head := publishedSHA(0)
	s := snap("MERGEABLE", "OPEN", head)
	conclusion := `"status":"in_progress","conclusion":""`
	client := github.NewClient(func(_ context.Context, args ...string) (string, error) {
		switch call := strings.Join(args, " "); call {
		case "api repos/o/r/actions/runs?event=pull_request&head_sha=" + head + "&per_page=100":
			return `{"total_count":1,"workflow_runs":[{"id":7,"run_attempt":1,"workflow_id":4,"head_sha":"` + head +
				`","head_branch":"feat/issue-7-x","head_repository":{"full_name":"o/r"},"event":"pull_request","pull_requests":[{"number":9}],` +
				conclusion + `}]}`, nil
		case "api repos/o/r/actions/runs/7/attempts/1/jobs?per_page=100":
			return `{"total_count":1,"jobs":[{"id":42,"name":"test","conclusion":"failure","steps":[{"name":"go test","conclusion":"failure"}]}]}`, nil
		case "run view 7 --repo o/r --job 42 --log-failed":
			return "FAIL", nil
		default:
			t.Fatalf("unexpected gh %s", call)
			return "", nil
		}
	})
	for _, step := range []struct {
		conclusion, want string
		failed           bool
	}{
		{`"status":"in_progress","conclusion":""`, store.CIPending, false},
		{`"status":"completed","conclusion":"failure"`, store.CIFailed, true},
		{`"status":"completed","conclusion":"success"`, store.CIPassed, false},
	} {
		conclusion = step.conclusion
		f, err := observeFailedCI(ctx, client, "o/r", s)
		if err != nil || (f != nil) != step.failed || step.failed && f.RunID != 7 {
			t.Fatalf("%s: failure %+v %v", step.want, f, err)
		}
		if ci, ok := tr.sum.CIForHead(testPRURL, head); !ok || ci.Conclusion != step.want {
			t.Fatalf("%s: observation %+v", step.want, ci)
		}
	}
	if len(tr.sum.CIObservations) != 3 {
		t.Fatalf("observations = %+v", tr.sum.CIObservations)
	}
	tr.finish(store.StatusInterrupted, "", "stopped by shutdown")
	tr.observeCI(s, github.CIStatus{Conclusion: github.CIFailed})
	if len(tr.sum.CIObservations) != 3 {
		t.Fatal("finished run accepted a CI observation")
	}
}
