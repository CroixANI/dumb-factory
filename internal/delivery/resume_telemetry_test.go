package delivery

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/git"
	"dumb-factory/internal/github"
	"dumb-factory/internal/readypr"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
)

type advancingResumeClock struct{ *firingClock }

func (c advancingResumeClock) NewTimer(d time.Duration) runner.Timer {
	timer := c.firingClock.NewTimer(d)
	c.advance(c.Now().Add(d))
	return timer
}

func TestForegroundResumeCompletesExistingReadyJournal(t *testing.T) {
	f := newResumeExecutionFixture(t, func(t *testing.T, head string) ResumeInput {
		in := retarget(decisionInputAt(t, store.ReviewPhaseVerdict, store.ReviewVerdictApprove, 1, head))
		in.History.Comments = nil
		in.Record.Effects[0].State, in.Record.Effects[0].CommentID = store.ReviewEffectAbsent, ""
		return in
	}, "")
	f.interrupt(t, "ready", f.work.head)
	if f.record().UnheldReadyAt == nil || f.gh.draft {
		t.Fatal("expected a pending journal for the Ready PR")
	}
	env := startTeleEnv(t, 1, nil)
	d := New(Options{Config: f.cfg, Owner: "o", Repo: "r", Slots: 1, Once: true, ReviewRecords: f.recs, Telemetry: env.tele, Logger: discardLogger()})
	target := ResumeTarget{Repo: "o/r", PR: handoffPR, Head: f.work.head}
	a, err := NewResumeEvidenceAuthorizer(f.cfg, github.NewClient(f.runGH), f.recs, target)
	if err != nil {
		t.Fatal(err)
	}
	d.worker.repairReady = unexpectedReadyRepair(t)
	handoff := &readypr.Handoff{Accept: func(readypr.Identity) bool {
		t.Fatal("foreground resume attempted a Ready transfer")
		return false
	}}
	ctx := readypr.WithHandoff(context.Background(), handoff)
	result, err := d.runForegroundResume(ctx, 1, a, f.work.step)
	if err != nil || result.Action != ResumeActionPromote || result.Issue != 97 ||
		!reflect.DeepEqual(f.effects, []string{"comment", "ready"}) {
		t.Fatalf("foreground journal readback = %+v, %v, effects = %v", result, err, f.effects)
	}
	if _, err := f.recs.Load(target.PR); !errors.Is(err, store.ErrReviewRecordMissing) {
		t.Fatalf("record after foreground readback = %v", err)
	}
	runs := env.runs()
	if len(runs) != 1 || runs[0].Kind != store.KindResume || runs[0].IssueNumber != 97 ||
		runs[0].Stage != store.StageCompleted || runs[0].Status != store.StatusSucceeded || len(runs[0].Steps) != 0 {
		t.Fatalf("foreground runs = %+v", runs)
	}
	wantResumeEvents(t, env.store(), runs[0].RunID, []store.ResumeEvent{
		{PR: target.PR, HeadSHA: target.Head, Step: "promote", Round: 1, Reason: "ready"},
	})
}

func TestContinuousResumeSharesTraceThroughReviewAndMergeConflict(t *testing.T) {
	f := newResumeExecutionFixture(t, legacy116Row, needsHumanReviewLabel)
	env := startTeleEnv(t, 2, nil)
	d := New(Options{Config: f.cfg, Owner: "o", Repo: "r", Slots: 2, ReviewRecords: f.recs, Telemetry: env.tele, Logger: discardLogger()})
	client := github.NewClient(func(ctx context.Context, args ...string) (string, error) {
		for _, a := range args {
			if strings.Contains(a, "timelineItems(last: 1, itemTypes: [REOPENED_EVENT])") {
				return f.admissionClient(ctx, args...)
			}
		}
		return f.runGH(ctx, args...)
	})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	target := ResumeTarget{Repo: "o/r", PR: handoffPR, Head: f.work.head}
	p, err := d.prepareResume(ctx, client, target)
	if err != nil || !p.Reserve() {
		t.Fatalf("prepare and reserve = %v", err)
	}
	defer p.Release()

	clock := advancingResumeClock{&firingClock{now: time.Now().Truncate(time.Second)}}
	reset := clock.Now().Add(time.Hour)
	pauses := runner.NewPauseCoordinator(runner.PauseOptions{Clock: clock, Logger: discardLogger(), Observer: env.tele.observePause})
	gate := newProviderGate(pauses, clock, false, "claude", discardLogger())
	step := f.work.step
	step.WaitProvider = gate.waitAvailable
	inputTokens, cost := int64(9), 1.25
	f.work.coderDoes(func(attempt int, _, dir string) (*runner.CoderResult, error) {
		if attempt == 1 {
			return nil, quotaErr(reset)
		}
		commitFix(t, dir, "resume-fix.txt")
		out, err := fixSuccess()
		out.Metrics = runner.Metrics{InputTokens: &inputTokens, CostUSD: &cost}
		return out, err
	})
	coder, reviewer := step.NewCoder, step.NewReviewer
	step.NewCoder = func(round int) runner.Coder {
		return gatedCoder{gate: gate, inner: coder(round), role: roleFix, provider: "claude"}
	}
	step.NewReviewer = func(agent config.AgentConfig, round int) runner.Reviewer {
		return gatedReviewer{gate: gate, inner: reviewer(agent, round), provider: f.cfg.Reviewer.ResolvedReviewer().Provider}
	}

	merged, repairs := false, 0
	d.repair.snapshot = func(context.Context, string, string) (github.PRSnapshot, error) {
		snap := readyResumeSnapshot(p, f.gh.head)
		if merged {
			snap.State = "MERGED"
		}
		return snap, nil
	}
	d.repair.issue = func(context.Context, int) (*github.Issue, error) {
		return &github.Issue{Number: 97}, nil
	}
	d.repair.buildTask = func(*github.Issue) (taskPrompts, error) { return testTask("WORKFLOW PROMPT"), nil }
	d.repair.prepare = func(ctx context.Context, _ int, branch string) (string, string, func(), error) {
		repairs++
		tr := traceFrom(ctx)
		if tr == nil || tr.sum.Kind != store.KindResume || tr.sum.Slot != 2 || branch != rsBranch {
			t.Fatal("resumed conflict did not use the continuing worker trace")
		}
		merged = true
		return "", "", nil, git.ErrBranchDiverged
	}

	req := store.ResumeRequest{ID: "test-request", PR: target.PR, ObservedSHA: target.Head}
	if got := p.runContinuous(ctx, 2, req, true, step, discardLogger()); got != ResultMerged || repairs != 1 {
		t.Fatalf("run = %s, conflict worktree attempts = %d", got, repairs)
	}
	f.verifyReady(t, ResumeResult{Target: ResumeTarget{Repo: "o/r", PR: handoffPR, Head: f.gh.head}, PRURL: p.PRURL, Branch: rsBranch, Issue: 97}, 2, 2,
		"push", "comment", "remove", "ready")
	runs := env.runs()
	if len(runs) != 1 {
		t.Fatalf("recorded %d runs for one resume slot", len(runs))
	}
	run := runs[0]
	if run.Kind != store.KindResume || run.Slot != 2 || run.IssueNumber != 97 || run.Branch != rsBranch || run.Status != store.StatusSucceeded {
		t.Fatalf("resume run = %+v", run)
	}
	if len(run.Steps) != 4 {
		t.Fatalf("steps = %+v", run.Steps)
	}
	checkStep(t, run.Steps[0], store.BlueprintIssue, stageIDFix, workerCoder, string(store.StageFixing), 1, 1, stepStatusQuota)
	checkStep(t, run.Steps[1], store.BlueprintIssue, stageIDFix, workerCoder, string(store.StageFixing), 2, 1, "success")
	checkStep(t, run.Steps[2], store.BlueprintIssue, stageIDReview, workerReviewer, string(store.StageReviewing), 1, 2, runner.VerdictApprove)
	checkStep(t, run.Steps[3], store.BlueprintIssue, stageIDMergeWait, workerHost, "waiting_merge", 1, 0, "merged")
	if len(run.ReviewRounds) != 2 {
		t.Fatalf("review rounds = %+v", run.ReviewRounds)
	}
	first, second := run.ReviewRounds[0], run.ReviewRounds[1]
	if first.Outcome != store.ReviewRoundChangesRequested || first.FixSHA != f.gh.head || first.Fix.Executions != 2 || first.VerdictAt != nil ||
		second.Round != 2 || second.HeadSHA != f.gh.head || second.Outcome != store.ReviewRoundApproved || second.VerdictAt == nil ||
		second.ReviewURL != rsPR+"#issuecomment-3" || second.Review.Executions != 1 {
		t.Fatalf("review rounds = %+v", run.ReviewRounds)
	}
	fix := run.Steps[1]
	if fix.WaitMS != time.Hour.Milliseconds() || fix.InputTokens == nil || *fix.InputTokens != inputTokens || fix.CostUSD == nil || *fix.CostUSD != cost {
		t.Fatalf("fix telemetry = %+v", fix)
	}
	events, _, err := env.store().ReadProviderEvents(10)
	if err != nil || len(events) == 0 || !reflect.DeepEqual(events[0].Slots, []int{2}) {
		t.Fatalf("pause events = %+v, %v", events, err)
	}
	wantResumeEvents(t, env.store(), run.RunID, []store.ResumeEvent{
		{RequestID: req.ID, PR: target.PR, HeadSHA: target.Head, Step: "fix", Round: 1, Reason: "reply-write-failed"},
		{RequestID: req.ID, PR: target.PR, HeadSHA: f.gh.head, Step: "promote", Round: 2, Reason: "ready"},
	})
}

func TestResumeOutcomeDoesNotPersistRawRefusal(t *testing.T) {
	env := startTeleEnv(t, 1, nil)
	e := newAuthEnv(t, atReview(t))
	p := reserveResumeFixture(t, e)
	req := store.ResumeRequest{ID: "test-refusal", PR: p.auth.target.PR, ObservedSHA: p.auth.target.Head}
	tr, event := env.tele.beginResume(req, p, 1, false)
	raw := "RAW-HARNESS-ERROR /private/checkout"
	refusal := &ResumeRefusal{Code: ResumeRefusedHeadChanged, Detail: raw, Err: errors.New(raw)}
	tr.resumeOutcome(event, ResumeResult{Target: p.auth.target}, ResumeFailureReason(refusal), true)

	run := env.runs()[0]
	if run.Status != store.StatusFailed {
		t.Fatalf("refused run = %s", run.Status)
	}
	final := event
	final.Reason = string(ResumeRefusedHeadChanged)
	st := env.store()
	wantResumeEvents(t, st, run.RunID, []store.ResumeEvent{event, final})
	dir, err := st.RunDir(run.RunID)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, store.EventsFileName))
	if err != nil || strings.Contains(string(data), "RAW-HARNESS-ERROR") || strings.Contains(string(data), "/private/checkout") {
		t.Fatalf("unsafe events or unreadable log: %s, %v", data, err)
	}
}

func wantResumeEvents(t *testing.T, st *store.Store, id string, want []store.ResumeEvent) {
	t.Helper()
	log, err := st.ReadEvents(id)
	if err != nil {
		t.Fatal(err)
	}
	var events []store.ResumeEvent
	var types []string
	for _, event := range log.Events {
		if event.Resume != nil {
			events = append(events, *event.Resume)
			types = append(types, event.Type)
		}
	}
	wantTypes := []string{store.EventResumeOutcome}
	if len(want) == 2 {
		wantTypes = []string{store.EventResumeAccepted, store.EventResumeOutcome}
	}
	if !reflect.DeepEqual(events, want) || !reflect.DeepEqual(types, wantTypes) {
		t.Fatalf("resume events = %+v (%v), want %+v (%v)", events, types, want, wantTypes)
	}
}
