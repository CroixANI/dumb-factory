package codex

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
)

const (
	fixtureThread = "thread-fixture-1"
	fixtureTurn   = "turn-fixture-1"
	lastCounters  = `{"inputTokens":500,"cachedInputTokens":400,"outputTokens":300,"reasoningOutputTokens":200,"totalTokens":800}`
)

type usageReading struct {
	thread, turn, total string
}

type usageWant struct {
	input, cached, output, reasoning, total *int64
}

func tokens(n int64) *int64 {
	return &n
}

func reading(total string) usageReading {
	return usageReading{thread: fixtureThread, turn: fixtureTurn, total: total}
}

func usageParams(t *testing.T, r usageReading) json.RawMessage {
	t.Helper()
	usage := map[string]any{"last": json.RawMessage(lastCounters), "modelContextWindow": 258400}
	if r.total != "" {
		usage["total"] = json.RawMessage(r.total)
	}
	data, err := json.Marshal(map[string]any{"threadId": r.thread, "turnId": r.turn, "tokenUsage": usage})
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func sameCount(got, want *int64) bool {
	return (got == nil) == (want == nil) && (got == nil || *got == *want)
}

func assertUsage(t *testing.T, u *usageMeter, want usageWant) {
	t.Helper()
	m := u.metrics()
	for _, c := range []struct {
		name      string
		got, want *int64
	}{
		{"input", m.InputTokens, want.input},
		{"cache read", m.CacheReadTokens, want.cached},
		{"output", m.OutputTokens, want.output},
		{"reasoning", m.ReasoningTokens, want.reasoning},
		{"total", u.totalTokens(), want.total},
		{"cache write", m.CacheWriteTokens, nil},
	} {
		if !sameCount(c.got, c.want) {
			t.Errorf("%s tokens = %v, want %v", c.name, c.got, c.want)
		}
	}
	if m.CostUSD != nil || m.NumTurns != nil {
		t.Errorf("cost = %v, turns = %v; want unknown", m.CostUSD, m.NumTurns)
	}
}

func TestUsageMeterNormalizesCumulativeTotals(t *testing.T) {
	complete := `{"inputTokens":100,"cachedInputTokens":60,"outputTokens":40,"reasoningOutputTokens":15,"totalTokens":140}`
	for name, tc := range map[string]struct {
		baseline bool
		readings []usageReading
		want     usageWant
	}{
		"repeated total contributes once": {
			baseline: true,
			readings: []usageReading{
				reading(`{"inputTokens":40,"cachedInputTokens":0}`),
				reading(`{"inputTokens":100,"cachedInputTokens":0}`),
				reading(`{"inputTokens":100,"cachedInputTokens":60}`),
			},
			want: usageWant{input: tokens(100), cached: tokens(60)},
		},
		"included cache and reasoning subsets": {
			baseline: true,
			readings: []usageReading{reading(complete)},
			want:     usageWant{input: tokens(100), cached: tokens(60), output: tokens(40), reasoning: tokens(15), total: tokens(140)},
		},
		"cache reads above input": {
			baseline: true,
			readings: []usageReading{
				reading(`{"inputTokens":50,"cachedInputTokens":70,"outputTokens":10,"reasoningOutputTokens":5}`),
				reading(`{"inputTokens":90,"cachedInputTokens":70,"outputTokens":10,"reasoningOutputTokens":5}`),
			},
			want: usageWant{input: tokens(90), output: tokens(10), reasoning: tokens(5)},
		},
		"reasoning above output": {
			baseline: true,
			readings: []usageReading{reading(`{"inputTokens":100,"cachedInputTokens":60,"outputTokens":10,"reasoningOutputTokens":15}`)},
			want:     usageWant{input: tokens(100), cached: tokens(60), output: tokens(10)},
		},
		"partial cache update before a consistent total": {
			baseline: true,
			readings: []usageReading{
				reading(`{"inputTokens":40}`),
				reading(`{"cachedInputTokens":60}`),
				reading(`{"inputTokens":100,"cachedInputTokens":60}`),
			},
			want: usageWant{input: tokens(100), cached: tokens(60)},
		},
		"partial reasoning update before a consistent total": {
			baseline: true,
			readings: []usageReading{
				reading(`{"outputTokens":10}`),
				reading(`{"reasoningOutputTokens":15}`),
				reading(`{"outputTokens":40}`),
			},
			want: usageWant{output: tokens(40), reasoning: tokens(15)},
		},
		"attempt ends after a partial cache update": {
			baseline: true,
			readings: []usageReading{
				reading(`{"inputTokens":40,"outputTokens":10}`),
				reading(`{"cachedInputTokens":60}`),
			},
			want: usageWant{input: tokens(40), output: tokens(10)},
		},
		"attempt ends after a partial reasoning update": {
			baseline: true,
			readings: []usageReading{
				reading(`{"inputTokens":40,"outputTokens":10}`),
				reading(`{"reasoningOutputTokens":15}`),
			},
			want: usageWant{input: tokens(40), output: tokens(10)},
		},
		"later totals below earlier subsets": {
			baseline: true,
			readings: []usageReading{
				reading(`{"cachedInputTokens":60,"reasoningOutputTokens":50}`),
				reading(`{"inputTokens":50,"outputTokens":45}`),
			},
			want: usageWant{input: tokens(50), output: tokens(45)},
		},
		"missing baseline": {
			readings: []usageReading{reading(complete)},
		},
		"no readings": {baseline: true},
		"missing and null counters": {
			baseline: true,
			readings: []usageReading{
				reading(`{"inputTokens":40,"outputTokens":null}`),
				reading(`{"inputTokens":null,"outputTokens":20}`),
				reading(`null`),
				reading(``),
			},
			want: usageWant{input: tokens(40), output: tokens(20)},
		},
		"regression invalidates the metric for the attempt": {
			baseline: true,
			readings: []usageReading{
				reading(`{"inputTokens":100,"outputTokens":10}`),
				reading(`{"inputTokens":90,"outputTokens":20}`),
				reading(`{"inputTokens":150,"outputTokens":30}`),
			},
			want: usageWant{output: tokens(30)},
		},
		"negative counter": {
			baseline: true,
			readings: []usageReading{reading(`{"inputTokens":-1,"outputTokens":10}`), reading(`{"inputTokens":5,"outputTokens":10}`)},
			want:     usageWant{output: tokens(10)},
		},
		"overflowing counter": {
			baseline: true,
			readings: []usageReading{
				reading(`{"inputTokens":9223372036854775807,"outputTokens":10}`),
				reading(`{"inputTokens":9223372036854775808,"outputTokens":12}`),
			},
			want: usageWant{output: tokens(12)},
		},
		"non-integer counters": {
			baseline: true,
			readings: []usageReading{reading(`{"inputTokens":1.5,"cachedInputTokens":"1","outputTokens":10,"totalTokens":true}`)},
			want:     usageWant{output: tokens(10)},
		},
		"separate child usage": {
			baseline: true,
			readings: []usageReading{
				reading(`{"inputTokens":40,"outputTokens":10}`),
				{thread: "thread-child-1", turn: fixtureTurn, total: `{"inputTokens":900,"outputTokens":900}`},
				{thread: fixtureThread, turn: "turn-child-1", total: `{"inputTokens":800,"outputTokens":800}`},
				{total: `{"inputTokens":700,"outputTokens":700}`},
				reading(`{"inputTokens":50,"outputTokens":10}`),
			},
			want: usageWant{input: tokens(50), output: tokens(10)},
		},
	} {
		t.Run(name, func(t *testing.T) {
			u := newUsageMeter(tc.baseline)
			for _, r := range tc.readings {
				u.observe(usageParams(t, r), fixtureThread, fixtureTurn)
			}
			assertUsage(t, u, tc.want)
		})
	}
}

func TestUsageMeterIgnoresMalformedEvents(t *testing.T) {
	u := newUsageMeter(true)
	for _, params := range []string{
		``,
		`[]`,
		`{"threadId":"thread-fixture-1","turnId":"turn-fixture-1"}`,
		`{"threadId":"thread-fixture-1","turnId":"turn-fixture-1","tokenUsage":null}`,
		`{"threadId":"thread-fixture-1","turnId":"turn-fixture-1","tokenUsage":{"total":[100]}}`,
		`{"threadId":1,"turnId":"turn-fixture-1","tokenUsage":{"total":{"inputTokens":100}}}`,
	} {
		u.observe(json.RawMessage(params), fixtureThread, fixtureTurn)
	}
	u.observe(usageParams(t, reading(`{"inputTokens":30}`)), fixtureThread, fixtureTurn)
	assertUsage(t, u, usageWant{input: tokens(30)})
}

func usageFrame(t *testing.T, f *turnFrames, total string) map[string]any {
	t.Helper()
	frame := copyFrame(t, f.usage)
	var counters map[string]any
	if err := json.Unmarshal([]byte(total), &counters); err != nil {
		t.Fatal(err)
	}
	params(frame)["tokenUsage"].(map[string]any)["total"] = counters
	return frame
}

func meteredFixtureTurn(t *testing.T, edit func(*testing.T, *turnFrames)) (*usageMeter, error) {
	t.Helper()
	a, _ := turnAttempt(t, func(_ *threadReply, f *turnFrames) { edit(t, f) })
	s, err := openSession(context.Background(), a)
	if err != nil {
		t.Fatalf("openSession: %v", err)
	}
	_, err = s.runTurn(context.Background(), fixturePrompt(t))
	if cleanup := s.attempt.Cleanup(); cleanup != nil {
		t.Error(cleanup)
	}
	return s.usage, err
}

func TestRunTurnMeasuresUsageIndependentlyOfTheOutcome(t *testing.T) {
	for name, tc := range map[string]struct {
		edit    func(*testing.T, *turnFrames)
		outcome error
		want    usageWant
	}{
		"fixture exchange": {
			edit: func(*testing.T, *turnFrames) {},
			want: usageWant{input: tokens(100), cached: tokens(60), output: tokens(20), reasoning: tokens(5), total: tokens(120)},
		},
		"cumulative totals of a failed turn": {
			edit: func(t *testing.T, f *turnFrames) {
				turnOf(f.completed)["status"] = failedStatus
				f.frames = []any{
					usageFrame(t, f, `{"inputTokens":40,"cachedInputTokens":0}`),
					f.response, f.started, f.itemStarted,
					usageFrame(t, f, `{"inputTokens":100,"cachedInputTokens":0}`),
					f.itemCompleted,
					usageFrame(t, f, `{"inputTokens":100,"cachedInputTokens":60}`),
					f.completed,
				}
			},
			outcome: errTurnFailed,
			want:    usageWant{input: tokens(100), cached: tokens(60)},
		},
		"regression during a successful turn": {
			edit: func(t *testing.T, f *turnFrames) {
				f.frames = []any{
					f.response, f.started, f.itemStarted,
					usageFrame(t, f, `{"inputTokens":100,"outputTokens":10}`),
					usageFrame(t, f, `{"inputTokens":80,"outputTokens":20}`),
					f.itemCompleted, f.completed,
				}
			},
			want: usageWant{output: tokens(20)},
		},
		"usage after completion": {
			edit: func(_ *testing.T, f *turnFrames) {
				f.frames = []any{f.response, f.started, f.itemStarted, f.itemCompleted, f.completed, f.usage, f.usage}
			},
			want: usageWant{input: tokens(100), cached: tokens(60), output: tokens(20), reasoning: tokens(5), total: tokens(120)},
		},
	} {
		t.Run(name, func(t *testing.T) {
			u, err := meteredFixtureTurn(t, tc.edit)
			if (tc.outcome == nil) != (err == nil) || !errors.Is(err, tc.outcome) {
				t.Fatalf("runTurn error = %v, want %v", err, tc.outcome)
			}
			assertUsage(t, u, tc.want)
		})
	}
}

func TestRunTurnDrainsUsageAfterUnsuccessfulCompletion(t *testing.T) {
	for status, want := range map[string]error{failedStatus: errTurnFailed, interruptedStatus: errTurnInterrupted, completedStatus: errTurnFailed} {
		t.Run(status, func(t *testing.T) {
			u, err := meteredFixtureTurn(t, func(t *testing.T, f *turnFrames) {
				turnOf(f.completed)["status"] = status
				if status == completedStatus {
					turnOf(f.completed)["error"] = map[string]any{"message": agentMarker}
				}
				f.frames = []any{f.response, f.started, usageFrame(t, f, `{"inputTokens":40}`), f.completed, f.usage}
			})
			if !errors.Is(err, want) {
				t.Fatalf("runTurn = %v, want %v", err, want)
			}
			assertUsage(t, u, usageWant{input: tokens(100), cached: tokens(60), output: tokens(20), reasoning: tokens(5), total: tokens(120)})
		})
	}
}

func TestRunTurnPreservesFailureOnInvalidTrailingEvent(t *testing.T) {
	u, err := meteredFixtureTurn(t, func(_ *testing.T, f *turnFrames) {
		turnOf(f.completed)["status"] = failedStatus
		params(f.usage)["turnId"] = otherID
		f.frames = []any{f.response, f.started, f.completed, f.usage}
	})
	if !errors.Is(err, errTurnFailed) || !errors.Is(err, errTurnIdentity) {
		t.Fatalf("runTurn = %v, want failure and mismatched identity", err)
	}
	assertUsage(t, u, usageWant{})
}
