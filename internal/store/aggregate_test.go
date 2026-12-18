package store

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"
)

func findKey(t *testing.T, list []KeyUsage, key string) Usage {
	t.Helper()
	for _, k := range list {
		if k.Key == key {
			return k.Usage
		}
	}
	t.Fatalf("key %q not found in %+v", key, list)
	return Usage{}
}

func checkMetric[T int64 | float64](t *testing.T, name string, m Metric[T], total *T, measured, eligible int) {
	t.Helper()
	if (m.Total == nil) != (total == nil) || (total != nil && *m.Total != *total) {
		got, want := "nil", "nil"
		if m.Total != nil {
			got = jsonString(t, *m.Total)
		}
		if total != nil {
			want = jsonString(t, *total)
		}
		t.Errorf("%s total = %s, want %s", name, got, want)
	}
	if m.Measured != measured || m.Eligible != eligible {
		t.Errorf("%s coverage = %d/%d, want %d/%d", name, m.Measured, m.Eligible, measured, eligible)
	}
}

func jsonString(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func sampleRuns() []RunSummary {
	day2 := t0.Add(24 * time.Hour)
	return []RunSummary{
		{
			RunID: "r1", Status: StatusSucceeded, StartedAt: t0,
			Steps: []Step{
				{Role: "coding", Provider: "claude", Model: "opus", DurationMS: 1000,
					InputTokens: ptr(int64(100)), OutputTokens: ptr(int64(10)), CostUSD: ptr(0.0)},
				{Role: "reviewing", Provider: "codex", Model: "gpt", DurationMS: 3000,
					InputTokens: ptr(int64(50))},
			},
		},
		{
			RunID: "r2", Status: StatusFailed, StartedAt: t0.Add(time.Hour),
			Steps: []Step{
				{Role: "coding", Provider: "claude", Model: "opus", DurationMS: 2000,
					FinishedAt: &day2},
			},
		},
		{RunID: "r3", Status: StatusEscalated, StartedAt: day2},
		{RunID: "r4", Status: StatusInterrupted, StartedAt: day2},
		{RunID: "r5", Status: StatusRunning, StartedAt: day2},
	}
}

func TestAggregateKnownZeroPartialAndMissing(t *testing.T) {
	agg := Aggregate(sampleRuns())

	want := RunCounts{Total: 5, Running: 1, Succeeded: 1, Failed: 1, Escalated: 1, Interrupted: 1}
	if agg.Runs != want {
		t.Errorf("runs = %+v, want %+v", agg.Runs, want)
	}
	u := agg.Usage
	if u.Steps != 3 || u.DurationMS != 6000 || u.AvgDurationMS != 2000 {
		t.Errorf("usage steps/duration = %d/%d/%d", u.Steps, u.DurationMS, u.AvgDurationMS)
	}
	// One step measured zero cost and two omitted it: a known zero with
	// partial coverage.
	checkMetric(t, "cost", u.CostUSD, ptr(0.0), 1, 3)
	if !u.CostUSD.Known() || !u.CostUSD.Partial() {
		t.Error("cost should be known and partial")
	}
	checkMetric(t, "input", u.InputTokens, ptr(int64(150)), 2, 3)
	checkMetric(t, "output", u.OutputTokens, ptr(int64(10)), 1, 3)

	// Codex never reported cost: the total stays unknown, not zero.
	codex := findKey(t, agg.ByProvider, "codex")
	checkMetric(t, "codex cost", codex.CostUSD, nil, 0, 1)
	if codex.CostUSD.Known() || codex.CostUSD.Partial() {
		t.Error("codex cost should be unknown and not partial")
	}
	claude := findKey(t, agg.ByProvider, "claude")
	if claude.Steps != 2 {
		t.Errorf("claude steps = %d", claude.Steps)
	}

	coding := findKey(t, agg.ByRole, "coding")
	if coding.Steps != 2 || coding.AvgDurationMS != 1500 {
		t.Errorf("coding = %+v", coding)
	}
	if r := findKey(t, agg.ByRole, "reviewing"); r.AvgDurationMS != 3000 {
		t.Errorf("reviewing avg = %d", r.AvgDurationMS)
	}

	if len(agg.ByModel) != 2 || agg.ByModel[0].Provider != "claude" || agg.ByModel[0].Model != "opus" ||
		agg.ByModel[0].Usage.Steps != 2 || agg.ByModel[1].Provider != "codex" {
		t.Errorf("by model = %+v", agg.ByModel)
	}

	if len(agg.ByDay) != 2 {
		t.Fatalf("by day = %+v", agg.ByDay)
	}
	d1, d2 := agg.ByDay[0], agg.ByDay[1]
	if d1.Day != "2026-12-18" || d2.Day != "2026-12-19" {
		t.Errorf("days = %s, %s", d1.Day, d2.Day)
	}
	if d1.Runs.Total != 2 || d1.Usage.Steps != 2 {
		t.Errorf("day1 = %+v", d1)
	}
	// r2 started on day 1 but its step finished on day 2.
	if d2.Runs.Total != 3 || d2.Usage.Steps != 1 {
		t.Errorf("day2 = %+v", d2)
	}
}

func TestAggregateUnknownValuesAndDuplicates(t *testing.T) {
	runs := []RunSummary{
		{RunID: "a", Status: StatusRunning, StartedAt: t0, Steps: []Step{{DurationMS: 5}}},
		{RunID: "b", Status: "weird", StartedAt: t0, Steps: []Step{
			{Provider: "p", DurationMS: -10, InputTokens: ptr(int64(-1)), CostUSD: ptr(math.NaN())},
			{Provider: "p", CostUSD: ptr(math.Inf(1))},
			{Provider: "p", CostUSD: ptr(-2.0)},
		}},
		// A later copy of run a replaces the earlier one.
		{RunID: "a", Status: StatusSucceeded, StartedAt: t0, Steps: []Step{{DurationMS: 5}, {DurationMS: 7}}},
	}
	agg := Aggregate(runs)
	if agg.Runs.Total != 2 || agg.Runs.Succeeded != 1 || agg.Runs.Running != 0 || agg.Runs.Other != 1 {
		t.Errorf("runs = %+v", agg.Runs)
	}
	if agg.Usage.Steps != 5 || agg.Usage.DurationMS != 12 {
		t.Errorf("usage = %+v", agg.Usage)
	}
	checkMetric(t, "cost", agg.Usage.CostUSD, nil, 0, 5)
	checkMetric(t, "input", agg.Usage.InputTokens, nil, 0, 5)
	// Steps without provider, model or role are grouped under empty keys.
	if u := findKey(t, agg.ByProvider, ""); u.Steps != 2 {
		t.Errorf("unknown provider steps = %d", u.Steps)
	}
	if u := findKey(t, agg.ByRole, ""); u.Steps != 5 {
		t.Errorf("unknown role steps = %d", u.Steps)
	}
	if _, err := json.Marshal(agg); err != nil {
		t.Errorf("aggregates must encode: %v", err)
	}
}

func TestAggregateEmpty(t *testing.T) {
	agg := Aggregate(nil)
	data := jsonString(t, agg)
	for _, want := range []string{`"cost_usd":{"total":null,"measured":0,"eligible":0}`, `"by_day":[]`, `"by_model":[]`} {
		if !strings.Contains(data, want) {
			t.Errorf("empty aggregates %s missing %s", data, want)
		}
	}
}

func TestAggregatesDistinguishZeroAfterRestart(t *testing.T) {
	s, _ := openTest(t)
	runs := sampleRuns()
	for _, r := range runs[:2] {
		created, err := s.StartRun(RunSummary{StartedAt: r.StartedAt}, t0)
		if err != nil {
			t.Fatal(err)
		}
		r.RunID = created.RunID
		r.SchemaVersion = SchemaVersion
		if err := s.WriteSummary(r); err != nil {
			t.Fatal(err)
		}
	}
	before := Aggregate(runs[:2])

	rec, err := s.Recover(t0.Add(48 * time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	after := Aggregate(rec.Runs)
	if got, want := jsonString(t, after), jsonString(t, before); got != want {
		t.Errorf("aggregates after restart:\n%s\nwant\n%s", got, want)
	}
	data := jsonString(t, after.ByProvider)
	if !strings.Contains(data, `"key":"codex","usage":{"steps":1,"duration_ms":3000,"avg_duration_ms":3000,"input_tokens":{"total":50,"measured":1,"eligible":1},"output_tokens":{"total":null,"measured":0,"eligible":1},"cost_usd":{"total":null,"measured":0,"eligible":1}}`) {
		t.Errorf("codex breakdown lost unknown totals: %s", data)
	}
	if !strings.Contains(data, `"cost_usd":{"total":0,"measured":1,"eligible":2}`) {
		t.Errorf("claude breakdown lost the measured zero: %s", data)
	}
}

func TestStepTimeSkipsZeroTimestamps(t *testing.T) {
	r := RunSummary{StartedAt: t0}
	start := t0.Add(24 * time.Hour)
	st := Step{FinishedAt: &time.Time{}, StartedAt: &start}
	if got := stepTime(&r, &st); got != start {
		t.Errorf("got %v, want step start %v", got, start)
	}
	st.StartedAt = &time.Time{}
	if got := stepTime(&r, &st); got != t0 {
		t.Errorf("got %v, want run start %v", got, t0)
	}
}
