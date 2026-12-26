package store

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestAggregateDetailTokenCounters(t *testing.T) {
	runs := []RunSummary{{
		RunID: "r1", Status: StatusSucceeded, StartedAt: t0,
		Steps: []Step{
			{Role: "coding", Provider: "claude", InputTokens: ptr(int64(100)), OutputTokens: ptr(int64(40)),
				CacheReadTokens: ptr(int64(60)), ReasoningTokens: ptr(int64(15))},
			{Role: "reviewing", Provider: "codex", InputTokens: ptr(int64(50)), CacheReadTokens: ptr(int64(20)),
				CacheWriteTokens: ptr(int64(0)), ReasoningTokens: ptr(int64(-3))},
			{Role: "waiting", Provider: "claude", WorkerID: WorkerHost, CacheReadTokens: ptr(int64(1000)), ReasoningTokens: ptr(int64(1000))},
		},
	}}
	u := Aggregate(runs, t0).Usage
	checkMetric(t, "input", u.InputTokens, ptr(int64(150)), 2, 2)
	checkMetric(t, "output", u.OutputTokens, ptr(int64(40)), 1, 2)
	checkMetric(t, "cache read", u.CacheReadTokens, ptr(int64(80)), 2, 2)
	checkMetric(t, "cache write", u.CacheWriteTokens, ptr(int64(0)), 1, 2)
	checkMetric(t, "reasoning", u.ReasoningTokens, ptr(int64(15)), 1, 2)
	if !u.CacheWriteTokens.Known() || !u.CacheWriteTokens.Partial() {
		t.Error("measured zero cache writes should stay known and partial")
	}
	claude := findKey(t, Aggregate(runs, t0).ByProvider, "claude")
	checkMetric(t, "claude cache write", claude.CacheWriteTokens, nil, 0, 1)
}

func TestAggregateLegacyACPDetailCounters(t *testing.T) {
	legacy := func(continuation string) Step {
		return Step{Role: "coding", Provider: "antigravity", Transport: "acp", ACP: &ACPAttempt{
			Continuation: continuation, CachedReadTokens: ptr(int64(7)), CachedWriteTokens: ptr(int64(2)), ThoughtTokens: ptr(int64(3)),
		}}
	}
	current := legacy("fresh")
	current.CacheReadTokens = ptr(int64(11))
	runs := []RunSummary{{RunID: "r1", Status: StatusSucceeded, StartedAt: t0, Steps: []Step{legacy("fresh"), legacy(""), legacy("reused"), current}}}
	u := Aggregate(runs, t0).Usage
	checkMetric(t, "cache read", u.CacheReadTokens, ptr(int64(25)), 3, 4)
	checkMetric(t, "cache write", u.CacheWriteTokens, ptr(int64(6)), 3, 4)
	checkMetric(t, "reasoning", u.ReasoningTokens, ptr(int64(9)), 3, 4)
}

func TestStepDetailCountersRoundTripAndLegacyRead(t *testing.T) {
	st := Step{Role: "coding", CacheReadTokens: ptr(int64(60)), CacheWriteTokens: ptr(int64(0)), ReasoningTokens: ptr(int64(15))}
	data, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{`"cache_read_tokens":60`, `"cache_write_tokens":0`, `"reasoning_tokens":15`} {
		if !strings.Contains(string(data), key) {
			t.Errorf("encoded step %s lacks %s", data, key)
		}
	}
	var back Step
	if err := json.Unmarshal(data, &back); err != nil || !reflect.DeepEqual(back, st) {
		t.Fatalf("round trip = %+v, %v", back, err)
	}
	var old Step
	if err := json.Unmarshal([]byte(`{"role":"coding","input_tokens":5}`), &old); err != nil {
		t.Fatal(err)
	}
	if old.CacheReadTokens != nil || old.CacheWriteTokens != nil || old.ReasoningTokens != nil {
		t.Errorf("legacy step invented counters: %+v", old)
	}
	if empty, _ := json.Marshal(Step{}); strings.Contains(string(empty), "cache_") || strings.Contains(string(empty), "reasoning") {
		t.Errorf("unknown counters must be omitted: %s", empty)
	}
}

func TestCloneStepCopiesDetailCounters(t *testing.T) {
	orig := Step{CacheReadTokens: ptr(int64(1)), CacheWriteTokens: ptr(int64(2)), ReasoningTokens: ptr(int64(3))}
	cp := cloneStep(orig)
	*cp.CacheReadTokens, *cp.CacheWriteTokens, *cp.ReasoningTokens = 9, 9, 9
	if *orig.CacheReadTokens != 1 || *orig.CacheWriteTokens != 2 || *orig.ReasoningTokens != 3 {
		t.Errorf("clone shares counters with original: %+v", orig)
	}
}
