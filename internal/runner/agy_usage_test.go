package runner

import (
	"context"
	_ "embed"
	"encoding/json"
	"strings"
	"testing"
)

//go:embed testdata/agy-usage-coder.jsonl
var agyUsageCoderJSONL string

//go:embed testdata/agy-usage-review.jsonl
var agyUsageReviewJSONL string

//go:embed testdata/agy-usage-legacy.json
var agyUsageLegacyJSON string

func TestAgyUsageNormalizesCacheAndThinking(t *testing.T) {
	for _, tc := range []struct {
		name, usage string
		want        tokenWant
	}{
		{
			name:  "recorded run",
			usage: `{"input_tokens":38176,"output_tokens":1191,"thinking_tokens":112,"cache_read_tokens":68596,"total_tokens":39367}`,
			want:  tokenWant{input: tokens(106772), output: tokens(1191), cacheRead: tokens(68596), reasoning: tokens(112)},
		},
		{
			name:  "without cache and thinking",
			usage: `{"input_tokens":7,"output_tokens":3,"total_tokens":10}`,
			want:  tokenWant{input: tokens(7), output: tokens(3)},
		},
		{
			name:  "measured zero",
			usage: `{"input_tokens":0,"output_tokens":0,"thinking_tokens":0,"cache_read_tokens":0}`,
			want:  tokenWant{input: tokens(0), output: tokens(0), cacheRead: tokens(0), reasoning: tokens(0)},
		},
		{
			name:  "invalid counters",
			usage: `{"input_tokens":7,"output_tokens":3,"thinking_tokens":"2","cache_read_tokens":-1}`,
			want:  tokenWant{input: tokens(7), output: tokens(3)},
		},
		{
			name:  "thinking above output",
			usage: `{"input_tokens":7,"output_tokens":3,"thinking_tokens":4}`,
			want:  tokenWant{input: tokens(7), output: tokens(3)},
		},
		{
			name:  "cache without input",
			usage: `{"cache_read_tokens":60,"thinking_tokens":2}`,
			want:  tokenWant{cacheRead: tokens(60), reasoning: tokens(2)},
		},
		{
			name:  "other providers keys",
			usage: `{"input_tokens":7,"cache_read_input_tokens":3,"cache_creation_input_tokens":4,"reasoning_output_tokens":1,"output_tokens":2}`,
			want:  tokenWant{input: tokens(7), output: tokens(2)},
		},
		{
			name:  "malformed usage",
			usage: `[1,2]`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkTokens(t, tc.name, agyUsageMetrics(json.RawMessage(tc.usage)), tc.want)
		})
	}
}

func TestAgyHeadlessRunsReportNormalizedUsage(t *testing.T) {
	recorded := tokenWant{input: tokens(106772), output: tokens(1191), cacheRead: tokens(68596), reasoning: tokens(112)}
	streamed := strings.Repeat("x", agyInlineLimit()+1)
	for _, tc := range []struct {
		name, mode, fixture, prompt string
		want                        tokenWant
		turns                       int
		cost                        float64
	}{
		{name: "coder stream", mode: "agy-stream-coder", fixture: agyUsageCoderJSONL, prompt: streamed, want: recorded, turns: 6, cost: 0.25},
		{name: "coder stream without detail counters", mode: "agy-stream-coder", fixture: agyNestedMetricsJSONL, prompt: streamed, want: tokenWant{input: tokens(7), output: tokens(3)}, turns: 4, cost: 0.5},
		{name: "reviewer stream", mode: "agy-stream-review", fixture: agyUsageReviewJSONL, prompt: streamed, want: recorded},
		{name: "reviewer stream without usage", mode: "agy-stream-review", fixture: agyReviewJSONL, prompt: streamed},
		{name: "reviewer inline prompt", mode: "agy-prompt", fixture: agyUsageLegacyJSON, prompt: "review", want: recorded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			var binary string
			if tc.mode == "agy-prompt" {
				t.Setenv("FIXTURE_PAYLOAD", strings.TrimSpace(tc.fixture))
				binary = writeFakeBinary(t, dir, "agy", tc.mode)
			} else {
				binary = writeFakeBinary(t, dir, "agy", tc.mode, tc.fixture)
			}
			var metrics Metrics
			if tc.mode == "agy-stream-coder" {
				c := &SubprocessCoder{Provider: "agy", Binary: binary, LogDir: dir, SuppressStderr: true}
				res, err := c.Run(context.Background(), tc.prompt, dir)
				if err != nil {
					t.Fatal(err)
				}
				metrics = res.Metrics
			} else {
				r := &SubprocessReviewer{Provider: "agy", Binary: binary, LogDir: dir, SuppressStderr: true}
				res, err := r.Review(context.Background(), tc.prompt, dir)
				if err != nil {
					t.Fatal(err)
				}
				metrics = res.Metrics
			}
			checkTokens(t, tc.name, metrics, tc.want)
			if tc.turns != 0 && (metrics.NumTurns == nil || *metrics.NumTurns != tc.turns) {
				t.Errorf("turns = %v, want %d", metrics.NumTurns, tc.turns)
			}
			if tc.cost != 0 && (metrics.CostUSD == nil || *metrics.CostUSD != tc.cost) {
				t.Errorf("cost = %v, want %v", metrics.CostUSD, tc.cost)
			}
		})
	}
}
