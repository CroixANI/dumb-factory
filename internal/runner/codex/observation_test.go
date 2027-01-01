package codex

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
	"dumb-factory/internal/testcmd"
)

func toolFrame(method, id, kind, status string) map[string]any {
	item := map[string]any{
		"type": kind, "id": id, "status": status, "command": agentMarker, "aggregatedOutput": agentMarker,
		"arguments": map[string]any{"token": agentMarker}, "changes": []any{map[string]any{"path": agentMarker}},
	}
	return notice(method, map[string]any{"threadId": fixtureThread, "turnId": fixtureTurn, "item": item})
}

func toolStart(id, kind string) map[string]any {
	return toolFrame(itemStartedMethod, id, kind, inProgressStatus)
}

func toolDone(id, kind, status string) map[string]any {
	return toolFrame(itemCompletedMethod, id, kind, status)
}

type observedRun struct {
	turn   Turn
	report Report
	labels []string
	err    error
}

func observe(ctx context.Context, t *testing.T, a Attempt) observedRun {
	t.Helper()
	var got observedRun
	a.OnProgress = func(p runner.Progress) {
		if p.Provider != runner.ProviderCodex || p.Role != a.Scope.Role || p.Turn != progressTurn {
			t.Errorf("progress = %+v", p)
		}
		got.labels = append(got.labels, p.Label)
	}
	got.turn, got.report, got.err = Run(ctx, a, fixturePrompt(t))
	return got
}

func assertPrivate(t *testing.T, got observedRun) {
	t.Helper()
	data, err := json.Marshal(got.report)
	if err != nil {
		t.Fatal(err)
	}
	texts := append([]string{string(data)}, got.labels...)
	if got.err != nil {
		texts = append(texts, got.err.Error())
	}
	for _, text := range texts {
		if strings.Contains(text, agentMarker) {
			t.Errorf("observation %s repeats server content", text)
		}
	}
}

func TestRunReportsSanitizedToolActivity(t *testing.T) {
	a, root := turnAttempt(t, func(_ *threadReply, f *turnFrames) {
		message := toolStart("item-message", "agentMessage")
		f.frames = []any{
			f.response, f.started,
			toolStart("item-file", "fileChange"), toolStart("item-command", "commandExecution"), message,
			toolDone("item-file", "fileChange", failedStatus), toolDone("item-command", "commandExecution", completedStatus),
			toolStart("item-future", agentMarker), toolDone("item-future", agentMarker, agentMarker),
			toolStart("item-declined", "commandExecution"), toolDone("item-declined", "commandExecution", declinedStatus),
			toolDone("item-message", "agentMessage", completedStatus),
			f.itemStarted, f.itemCompleted, f.usage, f.completed,
		}
	})
	got := observe(context.Background(), t, a)
	if got.err != nil || got.turn.Submission.Review == nil {
		t.Fatalf("Run = %+v, %v; want the fixture review", got.turn, got.err)
	}
	wantLabels := []string{
		"fileChange started", "commandExecution started", "fileChange failed", "commandExecution completed",
		"other started", "other finished", "commandExecution started", "commandExecution declined",
		"mcpToolCall started", "mcpToolCall completed",
	}
	if !reflect.DeepEqual(got.labels, wantLabels) {
		t.Errorf("labels = %q, want %q", got.labels, wantLabels)
	}
	attempt := got.report.Attempt
	wantTools := []store.CodexTool{
		{Kind: "fileChange", Started: 1, Failed: 1},
		{Kind: "commandExecution", Started: 2, Completed: 1, Declined: 1},
		{Kind: otherTool, Started: 1},
		{Kind: mcpToolCallItem, Started: 1, Completed: 1},
	}
	if !reflect.DeepEqual(attempt.Tools, wantTools) {
		t.Errorf("tools = %+v, want %+v", attempt.Tools, wantTools)
	}
	if attempt.FailurePhase != "" || attempt.AttemptID == "" || attempt.Version != "0.177.3" || attempt.Effort != "high" || got.report.Model != "gpt-fixture" {
		t.Errorf("attempt = %+v, model %q", attempt, got.report.Model)
	}
	if attempt.ThreadID != correlationID(fixtureThread) || attempt.TurnID != correlationID(fixtureTurn) || attempt.PromptBytes != len(fixturePrompt(t)) {
		t.Errorf("identity = %+v", attempt)
	}
	m := got.report.Metrics
	if *m.InputTokens != 100 || *m.CacheReadTokens != 60 || *m.OutputTokens != 20 || *m.ReasoningTokens != 5 || *attempt.TotalTokens != 120 {
		t.Errorf("metrics = %+v, total %v", m, attempt.TotalTokens)
	}
	if m.CostUSD != nil || m.CacheWriteTokens != nil || m.NumTurns != nil {
		t.Errorf("unreported metrics = %+v, want unknown", m)
	}
	assertPrivate(t, got)
	assertEmpty(t, root)
}

func TestRunCountsEachToolItemOnce(t *testing.T) {
	for name, tc := range map[string]struct {
		frames func(*turnFrames) []any
		want   store.CodexTool
		labels int
		failed bool
	}{
		"repeated start": {
			frames: func(f *turnFrames) []any {
				return []any{f.response, f.started, toolStart("item-1", "commandExecution"), toolStart("item-1", "commandExecution")}
			},
			want: store.CodexTool{Kind: "commandExecution", Started: 1}, labels: 1, failed: true,
		},
		"repeated completion": {
			frames: func(f *turnFrames) []any {
				return []any{f.response, f.started, toolStart("item-1", "commandExecution"), toolDone("item-1", "commandExecution", completedStatus), toolDone("item-1", "commandExecution", failedStatus)}
			},
			want: store.CodexTool{Kind: "commandExecution", Started: 1, Completed: 1}, labels: 2, failed: true,
		},
		"completion without a start": {
			frames: func(f *turnFrames) []any {
				return []any{f.response, f.started, toolDone("item-1", "commandExecution", completedStatus)}
			},
			failed: true,
		},
		"completed item listed again by the terminal turn": {
			frames: func(f *turnFrames) []any {
				turnOf(f.completed)["items"] = []any{toolItem(toolDone("item-1", "commandExecution", completedStatus)), toolItem(f.itemCompleted)}
				return []any{f.response, f.started, toolStart("item-1", "commandExecution"), toolDone("item-1", "commandExecution", completedStatus), f.itemStarted, f.itemCompleted, f.completed}
			},
			want: store.CodexTool{Kind: "commandExecution", Started: 1, Completed: 1}, labels: 4,
		},
	} {
		t.Run(name, func(t *testing.T) {
			a, root := turnAttempt(t, func(_ *threadReply, f *turnFrames) { f.frames = tc.frames(f) })
			got := observe(context.Background(), t, a)
			if (got.err != nil) != tc.failed {
				t.Fatalf("Run error = %v, want failure %t", got.err, tc.failed)
			}
			tools := got.report.Attempt.Tools
			if tc.want.Kind == "" && len(tools) != 0 || tc.want.Kind != "" && (len(tools) == 0 || tools[0] != tc.want) {
				t.Errorf("tools = %+v, want %+v first", tools, tc.want)
			}
			if len(got.labels) != tc.labels {
				t.Errorf("labels = %q, want %d", got.labels, tc.labels)
			}
			wantPhase := ""
			if tc.failed {
				wantPhase = phaseTurn
			}
			if got.report.Attempt.FailurePhase != wantPhase {
				t.Errorf("failure phase = %q, want %q", got.report.Attempt.FailurePhase, wantPhase)
			}
			assertPrivate(t, got)
			assertEmpty(t, root)
		})
	}
}

func TestRunReportsFailedAttemptsWithUnknownMetrics(t *testing.T) {
	failedTurn := func(_ *threadReply, f *turnFrames) {
		turnOf(f.completed)["status"] = failedStatus
		turnOf(f.completed)["error"] = map[string]any{"message": agentMarker}
		f.frames = []any{
			usageFrame(t, f, `{"inputTokens":40,"cachedInputTokens":0}`),
			f.response, f.started, toolStart("item-1", "commandExecution"),
			usageFrame(t, f, `{"inputTokens":100,"cachedInputTokens":0}`),
			usageFrame(t, f, `{"inputTokens":100,"cachedInputTokens":60,"outputTokens":-1}`),
			f.completed,
		}
	}
	for name, tc := range map[string]struct {
		attempt func(*testing.T) (Attempt, string)
		phase   string
		thread  bool
		input   *int64
		cached  *int64
		want    error
	}{
		"failed turn": {
			attempt: func(t *testing.T) (Attempt, string) { return turnAttempt(t, failedTurn) },
			phase:   phaseTurn, thread: true, input: tokens(100), cached: tokens(60), want: errTurnFailed,
		},
		"unverified thread": {
			attempt: func(t *testing.T) (Attempt, string) {
				return threadAttempt(t, Settings{}, func(r *threadReply) { r.result["approvalPolicy"] = agentMarker })
			},
			phase: phaseThread, want: errThread,
		},
		"incomplete inventory": {
			attempt: func(t *testing.T) (Attempt, string) {
				return threadAttempt(t, Settings{}, func(r *threadReply) {
					reply := fixtureFrame(t, inventoryReplyStep)
					reply["result"].(map[string]any)["data"] = []any{}
					r.inventory = [][]any{{reply}}
				})
			},
			phase: phaseInventory, thread: true,
		},
		"isolation before launch": {
			attempt: func(t *testing.T) (Attempt, string) {
				a, root := turnAttempt(t, nil)
				a.Dir = "relative"
				return a, root
			},
			phase: phaseLaunch, want: errIsolation,
		},
	} {
		t.Run(name, func(t *testing.T) {
			a, root := tc.attempt(t)
			got := observe(context.Background(), t, a)
			if got.err == nil || tc.want != nil && !errors.Is(got.err, tc.want) {
				t.Fatalf("Run error = %v, want %v", got.err, tc.want)
			}
			attempt := got.report.Attempt
			if attempt.FailurePhase != tc.phase || (attempt.ThreadID != "") != tc.thread || (attempt.AttemptID != "") != (tc.phase != phaseLaunch) {
				t.Errorf("attempt = %+v, want phase %q", attempt, tc.phase)
			}
			m := got.report.Metrics
			if !reflect.DeepEqual(m.InputTokens, tc.input) || !reflect.DeepEqual(m.CacheReadTokens, tc.cached) || m.OutputTokens != nil || m.ReasoningTokens != nil || m.CostUSD != nil || attempt.TotalTokens != nil {
				t.Errorf("metrics = %+v, total %v", m, attempt.TotalTokens)
			}
			if tc.thread && got.report.Model != "gpt-fixture" || !tc.thread && got.report.Model != "" {
				t.Errorf("model = %q", got.report.Model)
			}
			assertPrivate(t, got)
			assertEmpty(t, root)
		})
	}
}

func TestRunReportsACanceledAttempt(t *testing.T) {
	a, root := turnAttempt(t, func(_ *threadReply, f *turnFrames) {
		f.frames = []any{f.response, f.started, toolStart("item-1", "commandExecution"), f.usage, directive(heartbeatDirective), padding(), directive(markerDirective)}
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan observedRun, 1)
	go func() { done <- observe(ctx, t, a) }()
	testcmd.AwaitFile(t, peerFile(a, markerFile))
	testcmd.AwaitHeartbeat(t, peerFile(a, heartbeatFile))
	cancel()
	var got observedRun
	select {
	case got = <-done:
	case <-time.After(cleanupBudget):
		t.Fatal("the attempt outlived its cancellation")
	}
	if !errors.Is(got.err, context.Canceled) || got.turn != (Turn{}) {
		t.Fatalf("Run = %+v, %v; want a canceled attempt", got.turn, got.err)
	}
	attempt := got.report.Attempt
	want := []store.CodexTool{{Kind: "commandExecution", Started: 1}}
	if attempt.FailurePhase != phaseTurn || attempt.TurnID == "" || !reflect.DeepEqual(attempt.Tools, want) {
		t.Errorf("attempt = %+v", attempt)
	}
	if m := got.report.Metrics; m.InputTokens == nil || *m.InputTokens != 100 || attempt.TotalTokens == nil || *attempt.TotalTokens != 120 {
		t.Errorf("metrics = %+v, total %v", m, attempt.TotalTokens)
	}
	assertPrivate(t, got)
	assertEmpty(t, root)
}

func TestConcurrentRunsKeepTheirOwnObservations(t *testing.T) {
	kinds := []string{"commandExecution", "fileChange", "webSearch", "imageView"}
	attempts := make([]Attempt, len(kinds))
	for i, kind := range kinds {
		attempts[i], _ = turnAttempt(t, func(_ *threadReply, f *turnFrames) {
			f.frames = []any{f.response, f.started, toolStart("item-shared", kind), f.itemStarted, toolDone("item-shared", kind, completedStatus), f.itemCompleted, f.usage, f.completed}
		})
		attempts[i].Scope.Run = "run-" + kind
	}
	results := make([]observedRun, len(kinds))
	var wg sync.WaitGroup
	for i := range attempts {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i] = observe(context.Background(), t, attempts[i])
		}(i)
	}
	wg.Wait()
	ids := map[string]bool{}
	for i, got := range results {
		kind := kinds[i]
		if got.err != nil {
			t.Fatalf("%s: Run = %v", kind, got.err)
		}
		want := []store.CodexTool{{Kind: kind, Started: 1, Completed: 1}, {Kind: mcpToolCallItem, Started: 1, Completed: 1}}
		if !reflect.DeepEqual(got.report.Attempt.Tools, want) {
			t.Errorf("%s: tools = %+v", kind, got.report.Attempt.Tools)
		}
		wantLabels := []string{kind + " started", "mcpToolCall started", kind + " completed", "mcpToolCall completed"}
		if !reflect.DeepEqual(got.labels, wantLabels) {
			t.Errorf("%s: labels = %q", kind, got.labels)
		}
		ids[got.report.Attempt.AttemptID] = true
	}
	if len(ids) != len(kinds) {
		t.Errorf("attempt IDs = %v, want %d distinct", ids, len(kinds))
	}
}
