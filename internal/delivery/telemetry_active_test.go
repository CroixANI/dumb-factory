package delivery

import (
	"context"
	"testing"
	"time"

	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
)

type blockingReviewer struct {
	started chan struct{}
	release chan struct{}
	res     *runner.ReviewResult
}

func (b blockingReviewer) Review(ctx context.Context, _, _ string) (*runner.ReviewResult, error) {
	close(b.started)
	select {
	case <-b.release:
		return b.res, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func activeRun(t *testing.T, w *store.Writer, what string, cond func(store.RunSummary) bool) store.RunSummary {
	t.Helper()
	var got store.RunSummary
	waitFor(t, what, func() bool {
		for _, r := range w.Snapshot().Active {
			if cond(r) {
				got = r
				return true
			}
		}
		return false
	})
	return got
}

func TestTelemetryPublishesActiveRoundUntilCompletion(t *testing.T) {
	env := startTeleEnv(t, 2, nil)
	issue := github.Issue{Number: 31, Title: "Publish active execution"}
	tr := env.tele.beginIssue(2, &issue)
	ctx := withTrace(context.Background(), tr)
	in := int64(80)
	rev := blockingReviewer{started: make(chan struct{}), release: make(chan struct{}),
		res: &runner.ReviewResult{Verdict: runner.VerdictApprove, Metrics: runner.Metrics{InputTokens: &in}}}
	done := make(chan error, 1)
	go func() {
		_, err := tracedReviewerRun(withRound(ctx, 2), rev, "codex", "p", "d")
		done <- err
	}()
	<-rev.started

	run := activeRun(t, env.w, "active review round", func(r store.RunSummary) bool { return r.ActiveStep != nil })
	a := run.ActiveStep
	if run.IssueNumber != 31 || run.IssueTitle != "Publish active execution" || run.CycleID == "" || run.Stage != store.StageReviewing {
		t.Fatalf("active run = %+v", run)
	}
	if a.StageID != stageIDReview || a.Round != 2 || a.Attempt != 1 || a.Slot != 2 || a.Provider != "codex" || a.BlueprintID != store.BlueprintIssue ||
		a.StartedAt == nil || !a.Running() || !a.UsagePending() || a.ExecutionID != run.RunID+"/review/1" {
		t.Fatalf("active step = %+v", a)
	}
	if c := env.w.Snapshot().Tasks.Active; len(c) != 1 || c[0].Executions != 1 || c[0].Usage.Steps != 0 {
		t.Fatalf("active cycle = %+v", c)
	}

	close(rev.release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	run = activeRun(t, env.w, "completed review", func(r store.RunSummary) bool { return len(r.Steps) == 1 })
	if run.ActiveStep != nil || run.Steps[0].ExecutionID != a.ExecutionID || *run.Steps[0].InputTokens != 80 || run.Steps[0].Running() {
		t.Fatalf("completed run = active %+v steps %+v", run.ActiveStep, run.Steps)
	}
	if c := env.w.Snapshot().Tasks.Active; len(c) != 1 || c[0].Executions != 1 || *c[0].Usage.InputTokens.Total != 80 {
		t.Fatalf("completed cycle = %+v", c)
	}
	tr.finishIssue(ResultMerged)
}

func TestTelemetryActiveModelChangeReplacedAtCompletion(t *testing.T) {
	env := startTeleEnv(t, 1, nil)
	issue := github.Issue{Number: 32}
	tr := env.tele.beginIssue(1, &issue)
	sr := tr.startStep(stepReview, runner.ProviderAntigravity, "", 1, nil)
	run := activeRun(t, env.w, "started ACP review", func(r store.RunSummary) bool { return r.ActiveStep != nil })
	if run.ActiveStep.Model != "" || !run.ActiveStep.UsagePending() {
		t.Fatalf("active step before negotiation = %+v", run.ActiveStep)
	}

	tr.stepModel(sr, "gemini-effective")
	out := int64(0)
	tr.finishStep(sr, stepOutcome{status: runner.VerdictApprove, metrics: runner.Metrics{OutputTokens: &out}})
	tr.stepModel(sr, "late")
	tr.finishIssue(ResultMerged)

	got := runForIssue(t, env.runs(), 32)
	if got.ActiveStep != nil || len(got.Steps) != 1 {
		t.Fatalf("steps = %+v active %+v", got.Steps, got.ActiveStep)
	}
	st := got.Steps[0]
	if st.Model != "gemini-effective" || st.OutputTokens == nil || *st.OutputTokens != 0 || st.InputTokens != nil {
		t.Fatalf("final step = %+v, want effective model, measured zero output and unknown input", st)
	}
}

func TestTelemetryRunEndingDuringStepInterruptsIt(t *testing.T) {
	env := startTeleEnv(t, 1, nil)
	issue := github.Issue{Number: 33}
	tr := env.tele.beginIssue(1, &issue)
	sr := tr.startStep(stepImplement, "claude", "opus", 0, nil)
	activeRun(t, env.w, "started implementation", func(r store.RunSummary) bool { return r.ActiveStep != nil })
	tr.finishIssue(ResultCanceled)
	in := int64(9)
	tr.finishStep(sr, stepOutcome{status: "success", metrics: runner.Metrics{InputTokens: &in}})

	got := runForIssue(t, env.runs(), 33)
	if got.Status != store.StatusInterrupted || got.ActiveStep != nil || len(got.Steps) != 1 {
		t.Fatalf("run = %+v", got)
	}
	st := got.Steps[0]
	if st.Status != store.StepStatusInterrupted || st.InputTokens != nil || st.Model != "opus" || st.FinishedAt == nil {
		t.Fatalf("interrupted step = %+v", st)
	}
}

func TestTelemetryInterruptedExecutionResumesOnAnotherSlot(t *testing.T) {
	root := t.TempDir()
	first := startTeleEnvAt(t, root, 2, nil)
	issue := github.Issue{Number: 34, Title: "Resume elsewhere"}
	tr := first.tele.beginIssue(1, &issue)
	tr.startStep(stepImplement, "claude", "opus", 0, nil)
	crashed := activeRun(t, first.w, "first execution", func(r store.RunSummary) bool { return r.ActiveStep != nil })
	first.close(5 * time.Second)

	second := startTeleEnvAt(t, root, 2, nil)
	var interrupted store.RunSummary
	for _, r := range second.w.Snapshot().Recent {
		if r.RunID == crashed.RunID {
			interrupted = r
		}
	}
	if interrupted.Status != store.StatusInterrupted || interrupted.ActiveStep != nil || len(interrupted.Steps) != 1 ||
		interrupted.Steps[0].Status != store.StepStatusInterrupted || interrupted.Steps[0].ExecutionID != crashed.ActiveStep.ExecutionID {
		t.Fatalf("interrupted run = %+v", interrupted)
	}

	resumed := second.tele.begin(store.BlueprintIssue, store.RunSummary{Kind: store.KindResume, Slot: 2, IssueNumber: 34, Stage: store.StageFixing})
	resumed.startStep(stepFix, "codex", "", 1, nil)
	run := activeRun(t, second.w, "resumed execution", func(r store.RunSummary) bool { return r.Kind == store.KindResume && r.ActiveStep != nil })
	if run.CycleID != crashed.CycleID || run.ActiveStep.Slot != 2 || run.ActiveStep.StageID != stageIDFix || run.RetryCause != store.RetryCauseManual {
		t.Fatalf("resumed run = cycle %q slot %d stage %q cause %q, want cycle %q", run.CycleID, run.ActiveStep.Slot, run.ActiveStep.StageID, run.RetryCause, crashed.CycleID)
	}
	if c := second.w.Snapshot().Tasks.Active; len(c) != 1 || c[0].CycleID != crashed.CycleID || c[0].Executions != 2 || c[0].Runs.Interrupted != 1 {
		t.Fatalf("resumed cycle = %+v", c)
	}
	resumed.finish(store.StatusSucceeded, store.StageCompleted, store.SummaryReady)
}
