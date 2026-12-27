package store

import (
	_ "embed"
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"
)

//go:embed testdata/codex-breakdown.golden
var codexBreakdownOutput string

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
	agg := Aggregate(sampleRuns(), t0)

	want := RunCounts{Total: 5, Running: 1, Succeeded: 1, Failed: 1, Escalated: 1, Interrupted: 1}
	if agg.Runs != want {
		t.Errorf("runs = %+v, want %+v", agg.Runs, want)
	}
	u := agg.Usage
	if u.Steps != 3 || u.DurationMS != 6000 || u.AvgDurationMS != 2000 {
		t.Errorf("usage steps/duration = %d/%d/%d", u.Steps, u.DurationMS, u.AvgDurationMS)
	}
	checkMetric(t, "cost", u.CostUSD, ptr(0.0), 1, 3)
	if !u.CostUSD.Known() || !u.CostUSD.Partial() {
		t.Error("cost should be known and partial")
	}
	checkMetric(t, "input", u.InputTokens, ptr(int64(150)), 2, 3)
	checkMetric(t, "output", u.OutputTokens, ptr(int64(10)), 1, 3)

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
		{RunID: "a", Status: StatusSucceeded, StartedAt: t0, Steps: []Step{{DurationMS: 5}, {DurationMS: 7}}},
	}
	agg := Aggregate(runs, t0)
	if agg.Runs.Total != 2 || agg.Runs.Succeeded != 1 || agg.Runs.Running != 0 || agg.Runs.Other != 1 {
		t.Errorf("runs = %+v", agg.Runs)
	}
	if agg.Usage.Steps != 5 || agg.Usage.DurationMS != 12 {
		t.Errorf("usage = %+v", agg.Usage)
	}
	checkMetric(t, "cost", agg.Usage.CostUSD, nil, 0, 5)
	checkMetric(t, "input", agg.Usage.InputTokens, nil, 0, 5)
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
	agg := Aggregate(nil, t0)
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
	before := Aggregate(runs[:2], t0)

	rec, err := s.Recover(t0.Add(48 * time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	after := Aggregate(rec.Runs, t0)
	if got, want := jsonString(t, after), jsonString(t, before); got != want {
		t.Errorf("aggregates after restart:\n%s\nwant\n%s", got, want)
	}
	data := jsonString(t, after.ByProvider)
	if !strings.Contains(data, codexBreakdownOutput) {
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

func windowRuns() []RunSummary {
	at := func(day, hour int) *time.Time { return ptr(time.Date(2026, 12, day, hour, 0, 0, 0, time.UTC)) }
	step := func(finished *time.Time, provider, model string, cost *float64) Step {
		return Step{Role: "coding", Provider: provider, Model: model, DurationMS: 1000, FinishedAt: finished, CostUSD: cost}
	}
	repeated := step(at(25, 9), "claude", "opus", ptr(2.0))
	repeated.ExecutionID = "exec-1"
	return []RunSummary{
		{RunID: "old", Status: StatusSucceeded, StartedAt: *at(19, 23), Steps: []Step{
			step(at(19, 23), "claude", "opus", ptr(64.0)),
			step(at(20, 0), "codex", "gpt", nil),
		}},
		{RunID: "new", Revision: 1, Status: StatusRunning, StartedAt: *at(25, 8), Steps: []Step{
			step(at(25, 9), "claude", "opus", ptr(32.0)),
		}},
		{RunID: "new", Revision: 2, Status: StatusSucceeded, StartedAt: *at(25, 8), Steps: []Step{
			repeated,
			repeated,
			step(at(26, 23), "claude", "haiku", ptr(0.0)),
			step(at(27, 0), "claude", "opus", ptr(128.0)),
		}},
	}
}

func TestAggregateCoversTheLastSevenUTCDays(t *testing.T) {
	now := time.Date(2026, 12, 27, 1, 0, 0, 0, time.FixedZone("UTC+2", 2*60*60))
	agg := Aggregate(windowRuns(), now)
	w := agg.Last7Days
	if w.From != "2026-12-20" || w.To != "2026-12-26" {
		t.Fatalf("window = %s to %s", w.From, w.To)
	}
	claude := findKey(t, w.ByProvider, "claude")
	if claude.Steps != 2 || claude.DurationMS != 2000 {
		t.Errorf("claude = %+v", claude)
	}
	checkMetric(t, "claude cost", claude.CostUSD, ptr(2.0), 2, 2)
	checkMetric(t, "codex cost", findKey(t, w.ByProvider, "codex").CostUSD, nil, 0, 1)
	checkMetric(t, "role cost", findKey(t, w.ByRole, "coding").CostUSD, ptr(2.0), 2, 3)
	var models []string
	for _, m := range w.ByModel {
		models = append(models, m.Provider+"/"+m.Model)
	}
	if got := strings.Join(models, " "); got != "claude/haiku claude/opus codex/gpt" {
		t.Errorf("models = %q", got)
	}

	var days Usage
	for _, d := range agg.ByDay {
		if d.Day >= w.From && d.Day <= w.To {
			days.merge(d.Usage)
		}
	}
	var byProvider, byModel, byRole Usage
	for _, k := range w.ByProvider {
		byProvider.merge(k.Usage)
	}
	for _, m := range w.ByModel {
		byModel.merge(m.Usage)
	}
	for _, k := range w.ByRole {
		byRole.merge(k.Usage)
	}
	for name, total := range map[string]Usage{"provider": byProvider, "model": byModel, "role": byRole} {
		if got, want := jsonString(t, total), jsonString(t, days); got != want {
			t.Errorf("by %s = %s, want the by_day total %s", name, got, want)
		}
	}
}

func TestAggregateWeekWithoutWorkHasEmptyLists(t *testing.T) {
	agg := Aggregate(windowRuns(), time.Date(2027, 1, 3, 0, 0, 0, 0, time.UTC))
	want := `{"from":"2026-12-28","to":"2027-01-03","by_provider":[],"by_model":[],"by_role":[]}`
	if got := jsonString(t, agg.Last7Days); got != want {
		t.Errorf("window = %s, want %s", got, want)
	}
	if len(agg.ByProvider) != 2 {
		t.Errorf("all-time providers = %+v", agg.ByProvider)
	}
}

func TestAggregateWithoutTheCurrentTimeHasNoSevenDays(t *testing.T) {
	agg := Aggregate([]RunSummary{{RunID: "undated", Status: StatusSucceeded, Steps: []Step{{Provider: "claude", Role: "coding"}}}}, time.Time{})
	if agg.Last7Days != nil {
		t.Errorf("window = %s, want none", jsonString(t, agg.Last7Days))
	}
	if findKey(t, agg.ByProvider, "claude").Steps != 1 {
		t.Errorf("all-time providers = %+v", agg.ByProvider)
	}
}
