package store

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"
)

func expectedDay(agg Aggregates, day string) DaySummary {
	for _, d := range agg.ByDay {
		if d.Day == day {
			return DaySummary{Day: d.Day, Runs: d.Runs, CostUSD: d.Usage.CostUSD}
		}
	}
	return DaySummary{Day: day}
}

func checkDay(t *testing.T, st FactoryState, want DaySummary) {
	t.Helper()
	if st.Today == nil || !reflect.DeepEqual(*st.Today, want) {
		t.Errorf("today = %s, want %s", jsonString(t, st.Today), jsonString(t, want))
	}
}

func TestStateDayMatchesDailyAggregates(t *testing.T) {
	runs := []RunSummary{
		{RunID: "early", Status: StatusSucceeded, StartedAt: t0.Add(-24 * time.Hour), Steps: []Step{
			{Role: "coding", FinishedAt: ptr(t0), CostUSD: ptr(4.0)},
		}},
		{RunID: "done", Status: StatusSucceeded, StartedAt: t0, Steps: []Step{
			{Role: "coding", CostUSD: ptr(1.5)},
			{Role: "reviewing"},
			{Role: "host", WorkerID: WorkerHost},
		}},
		{RunID: "failed", Status: StatusFailed, StartedAt: t0},
		{RunID: "live", Status: StatusRunning, StartedAt: t0},
	}
	agg := Aggregate(runs, t0)
	got := summarizeDay(agg.ByDay, t0)
	if want := expectedDay(agg, t0.Format(DayLayout)); !reflect.DeepEqual(*got, want) {
		t.Fatalf("summary = %s, want %s", jsonString(t, got), jsonString(t, want))
	}
	if want := (RunCounts{Total: 3, Running: 1, Succeeded: 1, Failed: 1}); got.Runs != want {
		t.Errorf("runs = %+v, want %+v", got.Runs, want)
	}
	checkMetric(t, "partial cost", got.CostUSD, ptr(5.5), 2, 3)
	*got.CostUSD.Total = 99
	checkMetric(t, "aggregate cost", expectedDay(agg, got.Day).CostUSD, ptr(5.5), 2, 3)
}

func TestStateDayUsesUTC(t *testing.T) {
	local := time.Date(2026, 12, 19, 1, 0, 0, 0, time.FixedZone("east", 3*3600))
	if got := summarizeDay(nil, local); got.Day != "2026-12-18" {
		t.Errorf("day = %q, want the UTC day", got.Day)
	}
}

func TestStateDayCostCoverage(t *testing.T) {
	cases := []struct {
		name     string
		costs    []*float64
		total    *float64
		measured int
		wire     string
	}{
		{"no steps", nil, nil, 0, `{"total":null,"measured":0,"eligible":0}`},
		{"unknown", []*float64{nil, nil}, nil, 0, `{"total":null,"measured":0,"eligible":2}`},
		{"measured zero", []*float64{ptr(0.0)}, ptr(0.0), 1, `{"total":0,"measured":1,"eligible":1}`},
		{"partial", []*float64{ptr(0.25), nil}, ptr(0.25), 1, `{"total":0.25,"measured":1,"eligible":2}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			run := RunSummary{RunID: "r", Status: StatusSucceeded, StartedAt: t0}
			for _, cost := range tc.costs {
				run.Steps = append(run.Steps, Step{Role: "coding", CostUSD: cost})
			}
			got := summarizeDay(Aggregate([]RunSummary{run}, t0).ByDay, t0)
			checkMetric(t, "cost", got.CostUSD, tc.total, tc.measured, len(tc.costs))
			if wire := jsonString(t, got.CostUSD); wire != tc.wire {
				t.Errorf("wire = %s, want %s", wire, tc.wire)
			}
		})
	}
}

func TestHeartbeatMovesIdleFactoryToNewDay(t *testing.T) {
	h := newHeartbeatWriter(t, 1)
	checkDay(t, h.waitState(t, 1, nil), DaySummary{Day: "2026-12-18"})
	r, err := h.w.Begin(RunSummary{Slot: 1, Stage: StageCoding})
	if err != nil {
		t.Fatal(err)
	}
	finished := h.clock.Now()
	r.Status, r.Stage, r.FinishedAt = StatusSucceeded, StageCompleted, &finished
	r.Steps = []Step{{Role: "coding", FinishedAt: &finished, CostUSD: ptr(2.0)}}
	h.w.Update(r, nil)
	st := h.waitState(t, 2, func(s FactoryState) bool { return s.Today.Runs.Succeeded == 1 })
	checkDay(t, st, expectedDay(h.w.Snapshot().Aggregates, "2026-12-18"))
	checkMetric(t, "cost before midnight", st.Today.CostUSD, ptr(2.0), 1, 1)

	snapshots, writes := h.snapshots(), len(h.states())
	h.clock.Advance(time.Date(2026, 12, 18, 23, 59, 59, 0, time.UTC).Sub(h.clock.Now()))
	h.ticker.tick(t, h.clock.Now())
	if st = h.waitState(t, writes+1, nil); st.Today.Day != "2026-12-18" || st.Today.Runs.Total != 1 {
		t.Errorf("today before midnight = %+v", st.Today)
	}
	h.ticker.tick(t, h.clock.Advance(time.Second))
	st = h.waitState(t, writes+2, nil)
	checkDay(t, st, DaySummary{Day: "2026-12-19"})
	checkMetric(t, "all-time cost after midnight", *st.AllTimeCostUSD, ptr(2.0), 1, 1)
	if h.snapshots() != snapshots {
		t.Errorf("day change triggered %d snapshot callbacks", h.snapshots()-snapshots)
	}
}

func TestStateDayIsNotAliased(t *testing.T) {
	st := cloneState(FactoryState{Today: &DaySummary{Day: "2026-12-18", CostUSD: Metric[float64]{Total: ptr(1.0), Measured: 1, Eligible: 1}}})
	st.AllTimeCostUSD = st.Today.CostUSD.Clone()
	copied := cloneState(st)
	*copied.AllTimeCostUSD.Total = 7
	checkMetric(t, "original all-time cost", *st.AllTimeCostUSD, ptr(1.0), 1, 1)
	copied.Today.Day = "changed"
	*copied.Today.CostUSD.Total = 9
	if st.Today.Day != "2026-12-18" || *st.Today.CostUSD.Total != 1 {
		t.Errorf("caller changed the state: %+v", st.Today)
	}
}

func TestStateFolderAndDaySurviveRestart(t *testing.T) {
	s, _ := openTest(t)
	clock := &fakeClock{now: t0}
	start := func() *Writer {
		t.Helper()
		rec, err := s.Recover(clock.Now())
		if err != nil {
			t.Fatal(err)
		}
		w, err := NewWriter(s, rec, WriterOptions{Now: clock.Now, Repository: "o/r", Folder: "/work/clone", Slots: 1})
		if err != nil {
			t.Fatal(err)
		}
		return w
	}
	first := start()
	r, err := first.Begin(RunSummary{Slot: 1, Stage: StageCoding})
	if err != nil {
		t.Fatal(err)
	}
	finished := clock.Now()
	r.Status, r.Stage, r.FinishedAt = StatusFailed, StageFailed, &finished
	r.Steps = []Step{{Role: "coding", FinishedAt: &finished, CostUSD: ptr(0.75)}, {Role: "reviewing", FinishedAt: &finished}}
	first.Update(r, nil)
	closeWriter(t, first)
	before, err := s.ReadState()
	if err != nil {
		t.Fatal(err)
	}

	clock.Advance(time.Hour)
	closeWriter(t, start())
	after, err := s.ReadState()
	if err != nil {
		t.Fatal(err)
	}
	if after.SchemaVersion != 1 || after.Folder != "/work/clone" {
		t.Errorf("schema version %d, folder %q", after.SchemaVersion, after.Folder)
	}
	if after.Today == nil || after.Today.Runs != (RunCounts{Total: 1, Failed: 1}) || !reflect.DeepEqual(before.Today, after.Today) {
		t.Errorf("today = %s, want %s", jsonString(t, after.Today), jsonString(t, before.Today))
	}
	checkMetric(t, "cost after restart", after.Today.CostUSD, ptr(0.75), 1, 2)

	clock.Advance(24 * time.Hour)
	closeWriter(t, start())
	idle, err := s.ReadState()
	if err != nil {
		t.Fatal(err)
	}
	checkDay(t, idle, DaySummary{Day: clock.Now().UTC().Format(DayLayout)})
	checkMetric(t, "all-time cost after restart", *idle.AllTimeCostUSD, ptr(0.75), 1, 2)
}

func TestReadStateWithoutFolderAndDay(t *testing.T) {
	s, _ := openTest(t)
	data := `{"schema_version": 1, "repository": "o/r", "status": "running", "slots": 1, "slot_activity": []}`
	if err := WriteFileAtomic(s.StatePath(), []byte(data)); err != nil {
		t.Fatal(err)
	}
	st, err := s.ReadState()
	if err != nil || st.Folder != "" || st.Today != nil || st.AllTimeCostUSD != nil {
		t.Fatalf("state = %+v, %v; want unknown folder and day", st, err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(jsonString(t, st)), &fields); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"folder", "today", "all_time_cost_usd"} {
		if _, written := fields[name]; written {
			t.Errorf("unknown %s was written", name)
		}
	}
}
