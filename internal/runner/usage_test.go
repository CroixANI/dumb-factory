package runner

import (
	"encoding/json"
	"strings"
	"testing"
)

type tokenWant struct {
	input, output, cacheRead, cacheWrite, reasoning *int64
}

func tokens(v int64) *int64 { return &v }

func checkTokens(t *testing.T, name string, m Metrics, want tokenWant) {
	t.Helper()
	for _, c := range []struct {
		metric    string
		got, want *int64
	}{
		{"input", m.InputTokens, want.input},
		{"output", m.OutputTokens, want.output},
		{"cache read", m.CacheReadTokens, want.cacheRead},
		{"cache write", m.CacheWriteTokens, want.cacheWrite},
		{"reasoning", m.ReasoningTokens, want.reasoning},
	} {
		if (c.got == nil) != (c.want == nil) || (c.got != nil && *c.got != *c.want) {
			got, want := "unknown", "unknown"
			if c.got != nil {
				b, _ := json.Marshal(*c.got)
				got = string(b)
			}
			if c.want != nil {
				b, _ := json.Marshal(*c.want)
				want = string(b)
			}
			t.Errorf("%s %s = %s, want %s", name, c.metric, got, want)
		}
	}
}

func TestEnvelopeUsageKeepsCacheSubsets(t *testing.T) {
	for _, tc := range []struct {
		name, usage string
		want        tokenWant
	}{
		{
			name:  "included cache categories",
			usage: `{"input_tokens":10,"cache_creation_input_tokens":5,"cache_read_input_tokens":100,"output_tokens":42}`,
			want:  tokenWant{input: tokens(115), output: tokens(42), cacheRead: tokens(100), cacheWrite: tokens(5)},
		},
		{
			name:  "measured zero",
			usage: `{"input_tokens":0,"cache_creation_input_tokens":0,"cache_read_input_tokens":0,"output_tokens":0,"server_tool_use":{"web_search_requests":0}}`,
			want:  tokenWant{input: tokens(0), output: tokens(0), cacheRead: tokens(0), cacheWrite: tokens(0)},
		},
		{
			name:  "subset without a base total",
			usage: `{"cache_read_input_tokens":60,"output_tokens":3}`,
			want:  tokenWant{output: tokens(3), cacheRead: tokens(60)},
		},
		{
			name:  "unknown cache values",
			usage: `{"input_tokens":20,"cache_creation_input_tokens":null,"cache_read_input_tokens":-4,"output_tokens":"1","reasoning_output_tokens":9}`,
			want:  tokenWant{input: tokens(20)},
		},
		{
			name:  "malformed usage",
			usage: `[1,2]`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkTokens(t, tc.name, usageMetrics(json.RawMessage(tc.usage)), tc.want)
		})
	}
}

func TestClaudeAndAgyEnvelopesReportCacheCounters(t *testing.T) {
	res, err := parseStream(&claudeDecoder{}, claudeStream, ParseCoderOutput)
	if err != nil {
		t.Fatal(err)
	}
	checkTokens(t, "claude", res.Metrics, tokenWant{input: tokens(115), output: tokens(42), cacheRead: tokens(100), cacheWrite: tokens(5)})

	agy := `{"event":"result","result":{"status":"SUCCESS","usage":{"input_tokens":7,"cache_read_input_tokens":3,"output_tokens":2},"structured_output":{"verdict":"approve","summary":"ok","comments":[]}}}`
	review, err := parseStream(&agyDecoder{}, agy, ParseReviewOutput)
	if err != nil {
		t.Fatal(err)
	}
	checkTokens(t, "agy", review.Metrics, tokenWant{input: tokens(10), output: tokens(2), cacheRead: tokens(3)})
}

func TestCodexUsageKeepsIncludedSubsets(t *testing.T) {
	for _, tc := range []struct {
		name, usage string
		want        tokenWant
	}{
		{
			name:  "cached input and reasoning output",
			usage: `{"input_tokens":100,"cached_input_tokens":60,"output_tokens":40,"reasoning_output_tokens":15}`,
			want:  tokenWant{input: tokens(100), output: tokens(40), cacheRead: tokens(60), reasoning: tokens(15)},
		},
		{
			name:  "subsets larger than totals",
			usage: `{"input_tokens":10,"cached_input_tokens":11,"output_tokens":4,"reasoning_output_tokens":5}`,
			want:  tokenWant{input: tokens(10), output: tokens(4)},
		},
		{
			name:  "subsets with unknown totals",
			usage: `{"cached_input_tokens":11,"reasoning_output_tokens":5}`,
			want:  tokenWant{cacheRead: tokens(11), reasoning: tokens(5)},
		},
		{
			name:  "other providers keys",
			usage: `{"input_tokens":10,"cache_read_input_tokens":90,"cache_creation_input_tokens":4,"output_tokens":1}`,
			want:  tokenWant{input: tokens(10), output: tokens(1)},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkTokens(t, tc.name, codexUsageMetrics(json.RawMessage(tc.usage)), tc.want)
		})
	}
}

func codexMetrics(lines ...string) Metrics {
	dec := &codexDecoder{}
	s := &lineSplitter{limit: harnessLineLimit, dec: dec}
	_, _ = s.Write([]byte(strings.Join(lines, "\n")))
	s.flush()
	return dec.metrics()
}

func TestCodexDecoderUsesCumulativeReadings(t *testing.T) {
	turn := func(usage string) string { return `{"type":"turn.completed","usage":` + usage + `}` }
	checkTokens(t, "fixture", codexMetrics(codexUsageJSONL), tokenWant{input: tokens(100), output: tokens(9), cacheRead: tokens(80)})

	duplicate := turn(`{"input_tokens":100,"cached_input_tokens":80,"output_tokens":9}`)
	checkTokens(t, "duplicate", codexMetrics(duplicate, duplicate), tokenWant{input: tokens(100), output: tokens(9), cacheRead: tokens(80)})

	growing := codexMetrics(
		turn(`{"input_tokens":100,"cached_input_tokens":80,"output_tokens":9,"reasoning_output_tokens":2}`),
		turn(`{"input_tokens":150,"cached_input_tokens":90,"output_tokens":12,"reasoning_output_tokens":3}`),
	)
	checkTokens(t, "growing", growing, tokenWant{input: tokens(150), output: tokens(12), cacheRead: tokens(90), reasoning: tokens(3)})

	reset := codexMetrics(
		turn(`{"input_tokens":100,"cached_input_tokens":80,"output_tokens":9}`),
		turn(`{"input_tokens":40,"cached_input_tokens":90,"output_tokens":12}`),
		turn(`{"input_tokens":160,"cached_input_tokens":95,"output_tokens":12}`),
	)
	checkTokens(t, "reset", reset, tokenWant{output: tokens(12), cacheRead: tokens(95)})

	partial := codexMetrics(
		turn(`{"input_tokens":100,"output_tokens":9}`),
		turn(`{"output_tokens":11}`),
		turn(`null`),
	)
	checkTokens(t, "partial", partial, tokenWant{input: tokens(100), output: tokens(11)})
}

func TestMetricsOrElseCoversDetailCounters(t *testing.T) {
	fallback := Metrics{CacheReadTokens: tokens(1), CacheWriteTokens: tokens(2), ReasoningTokens: tokens(3), InputTokens: tokens(4)}
	got := Metrics{ReasoningTokens: tokens(9)}.orElse(fallback)
	checkTokens(t, "merged", got, tokenWant{input: tokens(4), cacheRead: tokens(1), cacheWrite: tokens(2), reasoning: tokens(9)})
}
