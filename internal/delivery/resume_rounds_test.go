package delivery

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/github"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
)

type resumeRoundsFixture struct {
	*resumeExecutionFixture
	root  string
	clock func() time.Time
}

func unstartedReview(t *testing.T, head string) ResumeInput {
	in := reviewRow(t, head)
	in.Record.UnstartedReview = true
	return in
}

func newResumeRoundsFixture(t *testing.T, row func(*testing.T, string) ResumeInput, label string, results ...*runner.ReviewResult) *resumeRoundsFixture {
	t.Helper()
	f := newResumeExecutionFixture(t, row, label)
	f.cfg.Reviewer.MaxRounds = 3
	f.work.reviewer.onCall = nil
	f.work.reviewer.results = results
	coder, reviewer := f.work.step.NewCoder, f.work.step.NewReviewer
	f.work.step.NewCoder = func(round int) runner.Coder { return tracedTestCoder{coder(round)} }
	f.work.step.NewReviewer = func(agent config.AgentConfig, round int) runner.Reviewer {
		return tracedTestReviewer{reviewer(agent, round)}
	}
	var seconds atomic.Int64
	clock := func() time.Time { return handoffAt.Add(time.Duration(seconds.Add(1)) * time.Second) }
	return &resumeRoundsFixture{resumeExecutionFixture: f, root: t.TempDir(), clock: clock}
}

func (f *resumeRoundsFixture) firstRun(rounds ...store.ReviewRound) {
	f.t.Helper()
	env := startTeleEnvAt(f.t, f.root, 1, f.clock)
	defer env.close(5 * time.Second)
	tr := env.tele.beginIssue(1, &github.Issue{Number: 97})
	tr.published(rsPR, rsBranch)
	for _, r := range rounds {
		verdict := r.Verdict
		r.PRURL, r.Verdict = rsPR, ""
		tr.reviewRound(r)
		if r.Verdict = verdict; verdict != "" {
			tr.reviewRound(r)
		}
	}
	tr.finishIssue(ResultCanceled)
}

func (f *resumeRoundsFixture) resume(ctx context.Context) error {
	f.t.Helper()
	target := ResumeTarget{Repo: "o/r", PR: handoffPR, Head: f.work.remoteHead()}
	a, err := NewResumeEvidenceAuthorizer(f.cfg, github.NewClient(f.runGH), f.recs, target)
	if err != nil {
		f.t.Fatal(err)
	}
	env := startTeleEnvAt(f.t, f.root, 1, f.clock)
	defer env.close(5 * time.Second)
	d := New(Options{Config: f.cfg, Owner: "o", Repo: "r", Slots: 1, Once: true, ReviewRecords: f.recs, Telemetry: env.tele, Logger: discardLogger()})
	_, err = d.runForegroundResume(ctx, 1, a, f.work.step)
	return err
}

func (f *resumeRoundsFixture) interruptedResume(effect string) {
	f.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.onEffect = func(kind string) {
		if kind == effect {
			cancel()
		}
	}
	if err := f.resume(ctx); !errors.Is(err, context.Canceled) {
		f.t.Fatalf("resume interrupted at %s = %v", effect, err)
	}
	f.onEffect = func(string) {}
}

func (f *resumeRoundsFixture) task(rounds int) (store.CycleOutcome, []store.RunSummary) {
	f.t.Helper()
	runs := startTeleEnvAt(f.t, f.root, 1, f.clock).runs()
	tasks := store.ReduceCycles(runs, nil, f.clock())
	if len(tasks) != 1 {
		f.t.Fatalf("tasks = %+v", tasks)
	}
	groups := store.GroupReviewRounds(tasks[0])
	if len(tasks[0].ReviewRounds) != rounds || groups.Total != rounds {
		f.t.Fatalf("rounds = %+v, total %d, want %d", tasks[0].ReviewRounds, groups.Total, rounds)
	}
	return tasks[0], runs
}

func wantResumedRound(t *testing.T, got store.CycleReviewRound, round int, head, outcome string) {
	t.Helper()
	if got.Round != round || got.HeadSHA != head || got.Outcome != outcome {
		t.Fatalf("round = %+v, want round %d at %s with %s", got, round, head, outcome)
	}
	if reached := outcome == store.ReviewRoundApproved || outcome == store.ReviewRoundChangesRequested; reached != (got.VerdictAt != nil) {
		t.Fatalf("round = %+v has the wrong verdict time", got)
	}
}

func TestResumeRecordsTheApprovalOfAnInterruptedReview(t *testing.T) {
	approval := approve()
	approval.Comments = []runner.ReviewComment{{File: "feature.txt", Line: 1, Severity: "suggestion", Comment: "rename it"}}
	for name, row := range map[string]func(*testing.T, string) ResumeInput{
		"unfinished review": unstartedReview,
		"reviewer failure":  reviewerStopAt(1),
	} {
		t.Run(name, func(t *testing.T) {
			label := ""
			if name == "reviewer failure" {
				label = automationStoppedLabel
			}
			f := newResumeRoundsFixture(t, row, label, approval)
			f.firstRun(store.ReviewRound{Round: 1, HeadSHA: f.work.head})
			if err := f.resume(context.Background()); err != nil {
				t.Fatal(err)
			}
			task, runs := f.task(1)
			got := task.ReviewRounds[0]
			wantResumedRound(t, got, 1, f.work.head, store.ReviewRoundApproved)
			if got.RunID != runs[0].RunID || got.VerdictAt.Before(runs[1].StartedAt) || got.Findings != 1 || got.Severities.Suggestion != 1 ||
				got.Provider != "codex" || got.Model != "m1" || got.ReviewURL == "" || got.ReviewURL != f.gh.comments[len(f.gh.comments)-1].URL {
				t.Fatalf("round = %+v", got)
			}
		})
	}
}

func TestResumeRecordsRequestedChangesAndTheirFix(t *testing.T) {
	f := newResumeRoundsFixture(t, unstartedReview, "", requestChanges(), approve())
	f.firstRun(store.ReviewRound{Round: 1, HeadSHA: f.work.head})
	if err := f.resume(context.Background()); err != nil {
		t.Fatal(err)
	}
	task, _ := f.task(2)
	first, second, fix := task.ReviewRounds[0], task.ReviewRounds[1], f.work.remoteHead()
	wantResumedRound(t, first, 1, f.work.head, store.ReviewRoundChangesRequested)
	wantResumedRound(t, second, 2, fix, store.ReviewRoundApproved)
	if task.Steps.ChangeRequests != 1 || first.FixSHA != fix || first.FixURL != rsPR+"/commits/"+fix || first.Fix.Executions != 1 ||
		second.FixSHA != "" || first.ReviewURL == "" || second.ReviewURL == "" || first.ReviewURL == second.ReviewURL {
		t.Fatalf("change requests = %d, rounds = %+v", task.Steps.ChangeRequests, task.ReviewRounds)
	}
}

func TestResumeKeepsADiscardedVerdictOutOfTheRound(t *testing.T) {
	for _, result := range []*runner.ReviewResult{approve(), requestChanges()} {
		t.Run(result.Verdict, func(t *testing.T) {
			f := newResumeRoundsFixture(t, unstartedReview, "", result)
			f.work.reviewer.onCall = func() { writeFixture(t, f.work.wtPath(), "feature.txt", "changed by the reviewer\n") }
			f.firstRun(store.ReviewRound{Round: 1, HeadSHA: f.work.head})
			if err := f.resume(context.Background()); err == nil {
				t.Fatal("the resume accepted a review that changed the checkout")
			}
			task, runs := f.task(1)
			wantResumedRound(t, task.ReviewRounds[0], 1, f.work.head, store.ReviewRoundPending)
			if len(runs[1].Steps) != 1 || runs[1].Status != store.StatusFailed || task.ReviewRounds[0].Verdict != "" || task.Steps.ChangeRequests != 0 {
				t.Fatalf("task = %+v, run = %+v", task, runs[1])
			}
		})
	}
}

func TestResumeKeepsRejectedAnswersOutOfTheRound(t *testing.T) {
	for name, tc := range map[string]struct {
		row     func(*testing.T, string) ResumeInput
		label   string
		outcome string
	}{
		"unfinished review": {unstartedReview, "", store.ReviewRoundPending},
		"rejected twice":    {reviewerStopFor(reviewerRejected, 1), automationStoppedLabel, store.ReviewRoundFailed},
	} {
		t.Run(name, func(t *testing.T) {
			f := newResumeRoundsFixture(t, tc.row, tc.label, nil, nil, nil, requestChanges(), approve())
			f.work.reviewer.errs = []error{unreadableAnswer(), unreadableAnswer(), unreadableAnswer()}
			f.firstRun(store.ReviewRound{Round: 1, HeadSHA: f.work.head})

			if err := f.resume(context.Background()); !runner.IsRejectedAnswer(err) {
				t.Fatalf("resume with two rejected answers = %v", err)
			}
			task, runs := f.task(1)
			got := task.ReviewRounds[0]
			wantResumedRound(t, got, 1, f.work.head, tc.outcome)
			if got.Verdict != "" || got.Findings != 0 || task.Steps.ChangeRequests != 0 || got.Review.Executions != 2 || len(runs[1].Steps) != 2 {
				t.Fatalf("task = %+v, run = %+v", task, runs[1])
			}

			if err := f.resume(context.Background()); err != nil {
				t.Fatal(err)
			}
			task, _ = f.task(2)
			first, second := task.ReviewRounds[0], task.ReviewRounds[1]
			wantResumedRound(t, first, 1, f.work.head, store.ReviewRoundChangesRequested)
			wantResumedRound(t, second, 2, f.work.remoteHead(), store.ReviewRoundApproved)
			if first.Review.Executions != 4 || second.Review.Executions != 1 || task.Steps.ChangeRequests != 1 || f.work.reviewer.calls != 5 {
				t.Fatalf("reviews = %d, task = %+v", f.work.reviewer.calls, task)
			}
		})
	}
}

func TestResumeRecordsTheVerdictOfTheLastAllowedRound(t *testing.T) {
	f := newResumeRoundsFixture(t, unstartedReview, "", requestChanges())
	f.cfg.Reviewer.MaxRounds = 1
	wantAuthRefusal(t, f.resume(context.Background()), ResumeRefusedRounds)
	task, _ := f.task(1)
	wantResumedRound(t, task.ReviewRounds[0], 1, f.work.head, store.ReviewRoundChangesRequested)
	if task.Steps.ChangeRequests != 1 || task.ReviewRounds[0].ReviewURL != "" {
		t.Fatalf("task = %+v", task)
	}
}

func TestRepeatedResumesKeepTheRoundCount(t *testing.T) {
	f := newResumeRoundsFixture(t, unstartedReview, "", requestChanges(), requestChanges(), approve())
	f.firstRun(store.ReviewRound{Round: 1, HeadSHA: f.work.head})

	ctx, cancel := context.WithCancel(context.Background())
	f.work.reviewer.onCall = cancel
	if err := f.resume(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("interrupted review = %v", err)
	}
	f.work.reviewer.onCall = nil
	task, _ := f.task(1)
	wantResumedRound(t, task.ReviewRounds[0], 1, f.work.head, store.ReviewRoundPending)

	f.interruptedResume("push")
	task, _ = f.task(1)
	wantResumedRound(t, task.ReviewRounds[0], 1, f.work.head, store.ReviewRoundChangesRequested)
	if task.ReviewRounds[0].FixSHA != "" {
		t.Fatalf("an unconfirmed push was recorded as a fix: %+v", task.ReviewRounds[0])
	}

	if err := f.resume(context.Background()); err != nil {
		t.Fatal(err)
	}
	fix := f.work.remoteHead()
	task, runs := f.task(2)
	wantResumedRound(t, task.ReviewRounds[0], 1, f.work.head, store.ReviewRoundChangesRequested)
	wantResumedRound(t, task.ReviewRounds[1], 2, fix, store.ReviewRoundApproved)
	if len(runs) != 4 || task.ReviewRounds[0].FixSHA != fix || task.Steps.ChangeRequests != 1 || !task.ReviewRounds[0].VerdictAt.Before(runs[3].StartedAt) {
		t.Fatalf("task = %+v", task)
	}
}

func TestResumeRecordsAFixThatLandedInAnEarlierRun(t *testing.T) {
	f := newResumeRoundsFixture(t, fixRow, "", approve())
	f.firstRun(store.ReviewRound{Round: 1, HeadSHA: f.work.head, Verdict: store.ReviewVerdictRequestChanges})
	fix := f.work.pushOther("old-fix.txt", "a fix of the interrupted run")
	rec := f.record()
	rec.Phase, rec.FixSHA = store.ReviewPhasePush, fix
	rec.Effects = append(rec.Effects, pushEffect(rec.Round, rec.HeadSHA, fix, store.ReviewEffectPending))
	if _, err := f.recs.Save(rec); err != nil {
		t.Fatal(err)
	}
	f.gh.set(func(g *authGH) { g.head = fix })
	err := f.resume(context.Background())
	task, _ := f.task(2)
	first := task.ReviewRounds[0]
	wantResumedRound(t, first, 1, f.work.head, store.ReviewRoundChangesRequested)
	wantResumedRound(t, task.ReviewRounds[1], 2, fix, store.ReviewRoundApproved)
	if first.FixSHA != fix || first.Findings != 1 || task.Steps.ChangeRequests != 1 {
		t.Fatalf("resume = %v, round = %+v", err, first)
	}
}

func TestResumeRecordsTheSuggestionHandoffAsAnEscalation(t *testing.T) {
	f := newResumeRoundsFixture(t, unstartedReview, "", &runner.ReviewResult{Verdict: runner.VerdictRequestChanges, Summary: "optional",
		Comments: []runner.ReviewComment{{File: "feature.txt", Line: 1, Severity: "suggestion", Comment: "optional"}}})
	requireSuggestionHandoff(t, f.resume(context.Background()))
	task, _ := f.task(1)
	got := task.ReviewRounds[0]
	wantResumedRound(t, got, 1, f.work.head, store.ReviewRoundChangesRequested)
	if got.Escalation != store.ReviewEscalationHandoff || got.Severities.Suggestion != 1 || got.ReviewURL == "" {
		t.Fatalf("round = %+v", got)
	}
}
