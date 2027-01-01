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
	"dumb-factory/internal/runner"
	"dumb-factory/internal/runner/codex"
	"dumb-factory/internal/store"
)

const codexSentinel = "CODEX-PRIVATE-SENTINEL"

type fakeCodexAttempt struct {
	label  string
	report codex.Report
	turn   codex.Turn
	err    error
}

func codexCount(n int64) *int64 { return &n }

func fakeCodexRun(ready chan<- struct{}, start <-chan struct{}, script []fakeCodexAttempt) codexRun {
	next := 0
	return func(ctx context.Context, a codex.Attempt, prompt string) (codex.Turn, codex.Report, error) {
		attempt := script[next]
		next++
		ready <- struct{}{}
		<-start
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
			{label: "commandExecution", report: codexReport("attempt-2", command, codexCount(100), codexCount(60), ""), turn: review},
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
