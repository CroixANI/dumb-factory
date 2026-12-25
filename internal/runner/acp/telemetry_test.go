package acp

import (
	"context"
	"encoding/json"
	"strconv"
	"testing"
	"time"
)

var cumulativeUpdates = [][]object{
	{
		{"used": 999, "size": 2000, "usage": object{"inputTokens": 60}},
		{"usage": object{"inputTokens": 100, "outputTokens": 20, "cachedReadTokens": 40, "thoughtTokens": 5, "totalTokens": 120}, "cost": object{"amount": 0.5, "currency": "USD"}},
	},
	{
		{"usage": object{"inputTokens": 130, "outputTokens": 30, "thoughtTokens": 3, "totalTokens": 160}},
		{"usage": object{"inputTokens": 150, "outputTokens": 30, "thoughtTokens": 3, "totalTokens": 180}, "cost": object{"amount": 0.75, "currency": "USD"}},
		{"usage": object{"inputTokens": 150, "outputTokens": 30, "thoughtTokens": 3, "totalTokens": 180}, "cost": object{"amount": 0.75, "currency": "USD"}},
	},
	{
		{"used": 10, "size": 2000, "usage": object{"inputTokens": 170, "outputTokens": 35, "cachedReadTokens": 60, "thoughtTokens": 4, "totalTokens": 205}, "cost": object{"amount": 0.7, "currency": "USD"}},
	},
}

type wantCounts struct {
	input, output, cacheRead, cacheWrite, reasoning, total *int64
	cost                                                   *float64
}

func known(v int64) *int64 { return &v }

func usd(v float64) *float64 { return &v }

func sameValue[T int64 | float64](got, want *T) bool {
	return (got == nil) == (want == nil) && (got == nil || *got == *want)
}

func checkReport(t *testing.T, name string, r Report, want wantCounts) {
	t.Helper()
	m := r.Metrics
	for _, c := range []struct {
		metric    string
		got, want *int64
	}{
		{"input", m.InputTokens, want.input},
		{"output", m.OutputTokens, want.output},
		{"cache read", m.CacheReadTokens, want.cacheRead},
		{"cache write", m.CacheWriteTokens, want.cacheWrite},
		{"reasoning", m.ReasoningTokens, want.reasoning},
		{"total", r.Attempt.TotalTokens, want.total},
	} {
		if !sameValue(c.got, c.want) {
			t.Errorf("%s %s = %s, want %s", name, c.metric, show(c.got), show(c.want))
		}
	}
	if !sameValue(m.CostUSD, want.cost) {
		t.Errorf("%s cost = %s, want %s", name, show(m.CostUSD), show(want.cost))
	}
	if r.Attempt.CachedReadTokens != nil || r.Attempt.CachedWriteTokens != nil || r.Attempt.ThoughtTokens != nil {
		t.Errorf("%s duplicated normalized counters on the attempt: %+v", name, r.Attempt)
	}
	if m.NumTurns != nil {
		t.Errorf("%s invented turns", name)
	}
}

func show[T int64 | float64](v *T) string {
	if v == nil {
		return "unknown"
	}
	b, _ := json.Marshal(*v)
	return string(b)
}

func rawUsage(t *testing.T, raw string) (usage, cost) {
	t.Helper()
	var u struct {
		Usage usage
		Cost  cost
	}
	if err := json.Unmarshal([]byte(raw), &u); err != nil {
		t.Fatal(err)
	}
	return u.Usage, u.Cost
}

func TestReportNormalizesReportedTurnUsage(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  []string
		want wantCounts
	}{
		{
			name: "included subsets",
			raw:  []string{`{"usage":{"inputTokens":100,"outputTokens":40,"cachedReadTokens":60,"thoughtTokens":15,"totalTokens":140}}`},
			want: wantCounts{input: known(100), output: known(40), cacheRead: known(60), reasoning: known(15), total: known(140)},
		},
		{
			name: "cache writes and measured zero",
			raw:  []string{`{"usage":{"inputTokens":0,"cachedWriteTokens":7},"cost":{"amount":0,"currency":"USD"}}`},
			want: wantCounts{input: known(0), cacheWrite: known(7), cost: usd(0)},
		},
		{
			name: "unknown values",
			raw:  []string{`{"usage":{"inputTokens":null,"outputTokens":-1,"cachedReadTokens":1.5,"cachedWriteTokens":"9","thoughtTokens":{}},"cost":{"amount":2,"currency":"EUR"}}`},
		},
		{
			name: "duplicate reports",
			raw: []string{
				`{"usage":{"inputTokens":9,"thoughtTokens":2},"cost":{"amount":0.25,"currency":"USD"}}`,
				`{"usage":{"inputTokens":9,"thoughtTokens":2},"cost":{"amount":0.25,"currency":"USD"}}`,
				`{"usage":{"outputTokens":3}}`,
			},
			want: wantCounts{input: known(9), output: known(3), reasoning: known(2), cost: usd(0.25)},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var r Report
			for _, raw := range tc.raw {
				r.usage(rawUsage(t, raw))
			}
			checkReport(t, tc.name, r, tc.want)
		})
	}
}

func TestReportPrefersTurnUsageOverSessionDelta(t *testing.T) {
	var s sessionUsage
	var r Report
	s.startTurn()
	r.observe(s.observe(newReading(rawUsage(t, `{"usage":{"inputTokens":30,"outputTokens":4,"thoughtTokens":1},"cost":{"amount":0.5,"currency":"USD"}}`))))
	r.usage(rawUsage(t, `{"usage":{"inputTokens":25,"cachedReadTokens":20}}`))
	checkReport(t, "turn", r, wantCounts{input: known(25), output: known(4), cacheRead: known(20), reasoning: known(1), cost: usd(0.5)})
}

func TestSessionUsageDeltas(t *testing.T) {
	type turn struct {
		readings []string
		want     wantCounts
	}
	for _, tc := range []struct {
		name  string
		turns []turn
	}{
		{
			name: "known baseline",
			turns: []turn{
				{readings: []string{`{"usage":{"inputTokens":100}}`}, want: wantCounts{input: known(100)}},
				{readings: []string{`{"usage":{"inputTokens":130}}`, `{"usage":{"inputTokens":150}}`}, want: wantCounts{input: known(50)}},
			},
		},
		{
			name: "missing baseline",
			turns: []turn{
				{readings: []string{`{"usage":{"outputTokens":5}}`}, want: wantCounts{output: known(5)}},
				{want: wantCounts{}},
				{readings: []string{`{"usage":{"inputTokens":40,"outputTokens":9}}`}, want: wantCounts{}},
				{readings: []string{`{"usage":{"inputTokens":45,"outputTokens":12}}`}, want: wantCounts{input: known(5), output: known(3)}},
			},
		},
		{
			name: "unexplained reset",
			turns: []turn{
				{readings: []string{`{"usage":{"inputTokens":100,"thoughtTokens":8},"cost":{"amount":1,"currency":"USD"}}`}, want: wantCounts{input: known(100), reasoning: known(8), cost: usd(1)}},
				{readings: []string{`{"usage":{"inputTokens":20,"thoughtTokens":9},"cost":{"amount":0.5,"currency":"USD"}}`}, want: wantCounts{reasoning: known(1)}},
				{readings: []string{`{"usage":{"inputTokens":35,"thoughtTokens":12},"cost":{"amount":0.75,"currency":"USD"}}`}, want: wantCounts{input: known(15), reasoning: known(3), cost: usd(0.25)}},
			},
		},
		{
			name: "reset within a turn",
			turns: []turn{
				{readings: []string{`{"usage":{"inputTokens":50}}`, `{"usage":{"inputTokens":40}}`, `{"usage":{"inputTokens":60}}`}, want: wantCounts{}},
				{readings: []string{`{"usage":{"inputTokens":70}}`}, want: wantCounts{input: known(10)}},
			},
		},
		{
			name: "duplicate readings",
			turns: []turn{
				{readings: []string{`{"usage":{"cachedReadTokens":30}}`, `{"usage":{"cachedReadTokens":30}}`}, want: wantCounts{cacheRead: known(30)}},
				{readings: []string{`{"usage":{"cachedReadTokens":30}}`, `{"usage":{"cachedReadTokens":30}}`}, want: wantCounts{cacheRead: known(0)}},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var s sessionUsage
			for i, turn := range tc.turns {
				s.startTurn()
				var r Report
				for _, raw := range turn.readings {
					r.observe(s.observe(newReading(rawUsage(t, raw))))
				}
				checkReport(t, "turn "+strconv.Itoa(i+1), r, turn.want)
			}
		})
	}
}

func TestSessionUsageNeedsATurn(t *testing.T) {
	var s sessionUsage
	var r Report
	r.observe(s.observe(newReading(rawUsage(t, `{"usage":{"inputTokens":5}}`))))
	checkReport(t, "outside a turn", r, wantCounts{})
}

func TestRetainedSessionCumulativeUsage(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	s, _, err := openTestSession(ctx, t, "cumulative", &Report{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.close() }()
	want := []wantCounts{
		{input: known(100), output: known(20), cacheRead: known(40), reasoning: known(5), total: known(120), cost: usd(0.5)},
		{input: known(50), output: known(10), total: known(60), cost: usd(0.25)},
		{input: known(20), output: known(5), reasoning: known(1), total: known(25)},
	}
	for i, w := range want {
		var report Report
		if err := s.prompt(ctx, strconv.Itoa(i+1), nil, &report); err != nil {
			t.Fatal(err)
		}
		checkReport(t, "turn "+strconv.Itoa(i+1), report, w)
	}
	if err := s.close(); err != nil {
		t.Fatal(err)
	}
}
