package delivery

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"dumb-factory/internal/github"
	"dumb-factory/internal/launch"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/runner/codex"
	"dumb-factory/internal/store"
)

const codexSentinel = "CODEX-PRIVATE-SENTINEL"

type fakeCodexAttempt struct {
	label   string
	interim []codex.Report
	report  codex.Report
	turn    codex.Turn
	err     error
}

func codexCount(n int64) *int64 { return &n }

func fakeCodexRun(ready chan<- struct{}, start <-chan struct{}, script []fakeCodexAttempt) codexRun {
	next := 0
	return func(_ context.Context, a codex.Attempt, _ string) (codex.Turn, codex.Report, error) {
		attempt := script[next]
		next++
		ready <- struct{}{}
		<-start
		for _, r := range attempt.interim {
			a.OnReport(r)
		}
		a.OnProgress(runner.Progress{Provider: runner.ProviderCodex, Label: attempt.label + " started", Turn: 1})
		a.OnProgress(runner.Progress{Provider: runner.ProviderCodex, Label: attempt.label + " completed", Turn: 1})
		return attempt.turn, attempt.report, attempt.err
	}
}

func codexReport(id string, tool store.CodexTool, input, cached *int64, phase string) codex.Report {
	return codex.Report{
		Model:   "gpt-fixture",
		Metrics: runner.Metrics{InputTokens: input, CacheReadTokens: cached},
		Attempt: store.CodexAttempt{AttemptID: id, Version: "0.177.3", Effort: "high", FailurePhase: phase, Tools: []store.CodexTool{tool}},
	}
}

func TestCodexAttemptsReachTheWriterOncePerAttempt(t *testing.T) {
	env := startTeleEnv(t, 2, nil)
	review := codex.Turn{ID: "turn", Submission: runner.Submission{Review: &runner.ReviewResult{Verdict: "approve", Summary: codexSentinel}}}
	command := store.CodexTool{Kind: "commandExecution", Started: 1, Completed: 1}
	edit := store.CodexTool{Kind: "fileChange", Started: 1}
	slots := []struct {
		kind   stepKind
		script []fakeCodexAttempt
	}{
		{stepReview, []fakeCodexAttempt{
			{label: "commandExecution", report: codexReport("attempt-1", command, codexCount(40), nil, "turn"), err: errors.New("failed Codex App Server turn")},
			{label: "commandExecution", interim: []codex.Report{codexReport("attempt-2", command, codexCount(40), nil, "turn")},
				report: codexReport("attempt-2", command, codexCount(100), codexCount(60), ""), turn: review},
		}},
		{stepImplement, []fakeCodexAttempt{
			{label: "fileChange", report: codexReport("attempt-3", edit, nil, nil, "turn"), err: fmt.Errorf("stop Codex App Server turn: %w", context.Canceled)},
		}},
	}
	ready := make(chan struct{}, 2)
	start := make(chan struct{})
	var wg sync.WaitGroup
	traces := make([]*runTrace, len(slots))
	errs := make([][]error, len(slots))
	for i, slot := range slots {
		issue := github.Issue{Number: i + 1}
		traces[i] = env.tele.beginIssue(i+1, &issue)
		run := fakeCodexRun(ready, start, slot.script)
		wg.Add(1)
		go func(i int, kind stepKind, attempts int) {
			defer wg.Done()
			ctx := withRound(withTrace(context.Background(), traces[i]), 1)
			a := codex.Attempt{Scope: store.AttemptScope{Role: kind.worker}, Settings: codex.Settings{Effort: "high"}}
			for j := 0; j < attempts; j++ {
				_, err := tracedCodexAttempt(ctx, kind, a, codexSentinel, run)
				errs[i] = append(errs[i], err)
			}
		}(i, slot.kind, len(slot.script))
	}
	for range slots {
		<-ready
	}
	close(start)
	<-ready
	wg.Wait()
	if errs[0][0] == nil || errs[0][1] != nil || !errors.Is(errs[1][0], context.Canceled) {
		t.Fatalf("attempt errors = %v", errs)
	}
	traces[0].finishIssue(ResultFailed)
	traces[1].finishIssue(ResultCanceled)
	runs := env.runs()

	first, second := runForIssue(t, runs, 1), runForIssue(t, runs, 2)
	if len(first.Steps) != 2 || len(second.Steps) != 1 {
		t.Fatalf("steps = %+v and %+v", first.Steps, second.Steps)
	}
	for i, want := range []struct {
		step    store.Step
		status  string
		attempt string
		tool    store.CodexTool
		input   *int64
		cached  *int64
		phase   string
	}{
		{first.Steps[0], stepStatusError, "attempt-1", command, codexCount(40), nil, "turn"},
		{first.Steps[1], "approve", "attempt-2", command, codexCount(100), codexCount(60), ""},
		{second.Steps[0], stepStatusCanceled, "attempt-3", edit, nil, nil, "turn"},
	} {
		s := want.step
		if s.Status != want.status || s.Transport != transportAppServer || s.Provider != runner.ProviderCodex || s.Model != "gpt-fixture" || s.Round != 1 || s.Summary != "" {
			t.Errorf("step %d = %+v", i, s)
		}
		if s.Codex == nil || s.Codex.AttemptID != want.attempt || s.Codex.FailurePhase != want.phase || !reflect.DeepEqual(s.Codex.Tools, []store.CodexTool{want.tool}) {
			t.Errorf("step %d Codex attempt = %+v", i, s.Codex)
		}
		if !reflect.DeepEqual(s.InputTokens, want.input) || !reflect.DeepEqual(s.CacheReadTokens, want.cached) || s.OutputTokens != nil || s.CostUSD != nil {
			t.Errorf("step %d usage = input %v cached %v output %v cost %v", i, s.InputTokens, s.CacheReadTokens, s.OutputTokens, s.CostUSD)
		}
		if s.Settings == nil || s.Settings.Effort != "high" || s.ACP != nil {
			t.Errorf("step %d settings = %+v, ACP %+v", i, s.Settings, s.ACP)
		}
	}
	if first.Steps[0].Attempt != 1 || first.Steps[1].Attempt != 2 || second.Steps[0].Attempt != 1 {
		t.Errorf("attempt numbers = %d, %d, %d", first.Steps[0].Attempt, first.Steps[1].Attempt, second.Steps[0].Attempt)
	}
	if first.Steps[0].StageID != stageIDReview || second.Steps[0].StageID != stageIDImplementation {
		t.Errorf("stages = %s and %s", first.Steps[0].StageID, second.Steps[0].StageID)
	}

	u := store.Aggregate(runs, time.Now()).Usage
	if u.Steps != 3 || u.InputTokens.Total == nil || *u.InputTokens.Total != 140 || u.InputTokens.Measured != 2 || u.InputTokens.Eligible != 3 || u.CostUSD.Known() {
		t.Errorf("aggregate = %+v", u)
	}
	assertNoCodexSentinel(t, env)
}

func assertNoCodexSentinel(t *testing.T, env *teleEnv) {
	t.Helper()
	err := filepath.WalkDir(env.root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		if strings.Contains(string(data), codexSentinel) {
			t.Errorf("%s repeats the prompt or the model summary", path)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.Join(env.logs.lines(), "\n"), codexSentinel) {
		t.Error("logs repeat the prompt or the model summary")
	}
}

func launchCodex(ctx context.Context, t *testing.T) {
	t.Helper()
	if err := launch.Admit(ctx, func() error { return nil }); err != nil {
		t.Error(err)
	}
}

func TestCodexRetryStartsWithoutThePreviousProgress(t *testing.T) {
	env := startTeleEnv(t, 1, nil)
	issue := github.Issue{Number: 41}
	tr := env.tele.beginIssue(1, &issue)
	ctx := withRound(withTrace(context.Background(), tr), 1)
	noted, paused, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	attempts := 0
	run := func(ctx context.Context, a codex.Attempt, _ string) (codex.Turn, codex.Report, error) {
		attempts++
		launchCodex(ctx, t)
		if attempts == 1 {
			a.OnProgress(runner.Progress{Provider: runner.ProviderCodex, Label: "commandExecution started", Turn: 1})
			noted <- struct{}{}
			<-release
			return codex.Turn{}, codexReport("attempt-1", store.CodexTool{Kind: "commandExecution", Started: 1}, nil, nil, "turn"), errors.New("failed Codex App Server turn")
		}
		retry := codex.Report{Model: "gpt-fixture", Attempt: store.CodexAttempt{AttemptID: "attempt-2", FailurePhase: "turn"}}
		a.OnReport(retry)
		paused <- struct{}{}
		<-release
		return codex.Turn{}, retry, context.Canceled
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 2; i++ {
			_, _ = tracedCodexAttempt(ctx, stepReview, codex.Attempt{}, "prompt", run)
		}
	}()
	<-noted
	activeRun(t, env.w, "first attempt progress", func(r store.RunSummary) bool {
		return r.ProgressNote == "commandExecution started" && r.CurrentTurn == 1
	})
	release <- struct{}{}
	<-paused
	retry := activeRun(t, env.w, "paused retry", func(r store.RunSummary) bool {
		return r.ActiveStep != nil && r.ActiveStep.Attempt == 2 && r.ActiveStep.Codex != nil
	})
	if retry.ProgressNote != "" || retry.CurrentTurn != 0 {
		t.Errorf("retry progress = %q turn %d, want none", retry.ProgressNote, retry.CurrentTurn)
	}
	close(release)
	<-done
	tr.finishIssue(ResultCanceled)
	got := runForIssue(t, env.runs(), 41)
	if len(got.Steps) != 2 || got.Steps[0].Codex.AttemptID != "attempt-1" || got.Steps[1].Codex.AttemptID != "attempt-2" {
		t.Fatalf("steps = %+v", got.Steps)
	}
}

func recoverCodexStep(t *testing.T, reports []codex.Report) store.Step {
	t.Helper()
	root := t.TempDir()
	env := startTeleEnvAt(t, root, 1, nil)
	issue := github.Issue{Number: 42}
	tr := env.tele.beginIssue(1, &issue)
	ctx := withRound(withTrace(context.Background(), tr), 1)
	observed, release := make(chan struct{}), make(chan struct{})
	run := func(ctx context.Context, a codex.Attempt, _ string) (codex.Turn, codex.Report, error) {
		launchCodex(ctx, t)
		for _, report := range reports {
			a.OnReport(report)
		}
		close(observed)
		<-release
		return codex.Turn{}, codex.Report{}, context.Canceled
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = tracedCodexAttempt(ctx, stepReview, codex.Attempt{}, codexSentinel, run)
	}()
	<-observed
	last := reports[len(reports)-1]
	activeRun(t, env.w, "last Codex report", func(r store.RunSummary) bool {
		return r.ActiveStep != nil && reflect.DeepEqual(r.ActiveStep.Codex, &last.Attempt) && reflect.DeepEqual(r.ActiveStep.CommandTime, last.Metrics.CommandTime)
	})
	env.close(5 * time.Second)
	close(release)
	<-done

	restarted := startTeleEnvAt(t, root, 1, nil)
	got := runForIssue(t, restarted.runs(), 42)
	if got.Status != store.StatusInterrupted || got.ActiveStep != nil || len(got.Steps) != 1 {
		t.Fatalf("recovered run = %+v", got)
	}
	st := got.Steps[0]
	if st.Status != store.StepStatusInterrupted || st.Transport != transportAppServer || st.Model != last.Model {
		t.Errorf("recovered step = %+v", st)
	}
	assertNoCodexSentinel(t, env)
	return st
}

func TestCodexSetupObservationsSurviveRecovery(t *testing.T) {
	for _, phase := range []string{"thread", "inventory", "turn"} {
		t.Run(phase, func(t *testing.T) {
			report := codex.Report{Attempt: store.CodexAttempt{AttemptID: "attempt-1", Version: "0.177.3", FailurePhase: phase}}
			if phase != "thread" {
				report.Model = "gpt-fixture"
				report.Attempt.ThreadID = "thread-hash"
			}
			st := recoverCodexStep(t, []codex.Report{report})
			if !reflect.DeepEqual(st.Codex, &report.Attempt) || st.CommandTime != nil {
				t.Errorf("recovered step = %+v, attempt = %+v", st, st.Codex)
			}
		})
	}
}

func TestCodexInterimObservationsSurviveRecovery(t *testing.T) {
	command := store.CodexTool{Kind: "commandExecution", Started: 2, Completed: 1}
	finished := store.CodexTool{Kind: "commandExecution", Started: 2, Completed: 1, UnknownOutcome: 1}
	commands := runner.CommandTime{TestsMS: 4_000, ChecksMS: 1_000, TestCommands: 1}
	first := codexReport("attempt-1", command, codexCount(100), codexCount(60), "turn")
	first.Metrics.OutputTokens = codexCount(5)
	regressed := codexReport("attempt-1", command, nil, nil, "turn")
	regressed.Metrics.OutputTokens = codexCount(9)
	regressed.Attempt.TotalTokens = codexCount(109)
	completed := regressed
	completed.Attempt = *regressed.Attempt.Clone()
	completed.Attempt.Tools = []store.CodexTool{finished}
	completed.Metrics.CommandTime = &commands
	st := recoverCodexStep(t, []codex.Report{first, regressed, completed})
	if st.InputTokens != nil || st.CacheReadTokens != nil || st.OutputTokens == nil || *st.OutputTokens != 9 {
		t.Errorf("recovered usage = input %v cached %v output %v", st.InputTokens, st.CacheReadTokens, st.OutputTokens)
	}
	if st.Codex == nil || st.Codex.AttemptID != "attempt-1" || !reflect.DeepEqual(st.Codex.Tools, []store.CodexTool{finished}) || *st.Codex.TotalTokens != 109 {
		t.Errorf("recovered Codex attempt = %+v", st.Codex)
	}
	if st.CommandTime == nil || *st.CommandTime != commands {
		t.Errorf("recovered command time = %+v, want %+v", st.CommandTime, commands)
	}
}

func TestCodexRunEndingDuringTurnKeepsObservations(t *testing.T) {
	env := startTeleEnv(t, 1, nil)
	issue := github.Issue{Number: 43}
	tr := env.tele.beginIssue(1, &issue)
	ctx := withRound(withTrace(context.Background(), tr), 1)
	observed, release := make(chan struct{}), make(chan struct{})
	run := func(ctx context.Context, a codex.Attempt, _ string) (codex.Turn, codex.Report, error) {
		launchCodex(ctx, t)
		a.OnReport(codexReport("attempt-1", store.CodexTool{Kind: "fileChange", Started: 1}, codexCount(30), nil, "turn"))
		close(observed)
		<-release
		return codex.Turn{}, codexReport("attempt-1", store.CodexTool{Kind: "fileChange", Started: 1}, codexCount(70), nil, "turn"), context.Canceled
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = tracedCodexAttempt(ctx, stepImplement, codex.Attempt{}, "prompt", run)
	}()
	<-observed
	tr.finishIssue(ResultCanceled)
	close(release)
	<-done
	got := runForIssue(t, env.runs(), 43)
	if len(got.Steps) != 1 {
		t.Fatalf("steps = %+v", got.Steps)
	}
	st := got.Steps[0]
	if st.Status != store.StepStatusInterrupted || st.InputTokens == nil || *st.InputTokens != 30 || st.Codex == nil || st.Codex.AttemptID != "attempt-1" || st.Model != "gpt-fixture" {
		t.Errorf("interrupted step = %+v", st)
	}
}
