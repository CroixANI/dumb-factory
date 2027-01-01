package fleet

import (
	"math"
	"reflect"
	"testing"
	"time"

	"dumb-factory/internal/store"
)

var now = time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)

const today = "2026-12-27"

func ptr[T any](v T) *T { return &v }

func runningState(repository string) store.FactoryState {
	return store.FactoryState{
		SchemaVersion: store.StateSchemaVersion,
		Repository:    repository,
		Folder:        "/work/" + repository,
		HeartbeatAt:   now.Add(-5 * time.Second),
		Status:        store.ProcessRunning,
		Slots:         1,
		SlotActivity:  []store.SlotState{{Slot: 1}},
		Today:         &store.DaySummary{Day: today},
	}
}

func build(t *testing.T, states ...store.FactoryState) *Snapshot {
	t.Helper()
	records := map[string]*record{}
	for _, st := range states {
		records[st.Repository] = &record{readable: true, state: st}
	}
	return buildSnapshot(records, now)
}

func only(t *testing.T, st store.FactoryState) Repository {
	t.Helper()
	return build(t, st).Repositories[0]
}

func TestFactoryStateRules(t *testing.T) {
	cases := []struct {
		name      string
		status    store.ProcessStatus
		heartbeat time.Time
		want      State
		attention bool
	}{
		{"fresh heartbeat", store.ProcessRunning, now, StateActive, false},
		{"exactly at the timeout", store.ProcessRunning, now.Add(-SignalTimeout), StateActive, false},
		{"crash", store.ProcessRunning, now.Add(-SignalTimeout - time.Nanosecond), StateNoSignal, true},
		{"future heartbeat", store.ProcessRunning, now.Add(time.Nanosecond), StateNoSignal, true},
		{"missing heartbeat", store.ProcessRunning, time.Time{}, StateNoSignal, true},
		{"orderly stop", store.ProcessStopped, now.Add(-72 * time.Hour), StateStopped, false},
		{"draining", store.ProcessDraining, now.Add(-SignalTimeout), StateStopping, false},
		{"crash during a drain", store.ProcessDraining, now.Add(-SignalTimeout - time.Nanosecond), StateNoSignal, true},
		{"unknown status", "resting", now, StateUnknown, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st := runningState("o/r")
			st.Status, st.HeartbeatAt = tc.status, tc.heartbeat
			repo := only(t, st)
			if repo.State != tc.want || repo.NeedsAttention != tc.attention || !repo.HeartbeatAt.Equal(tc.heartbeat) {
				t.Errorf("repository = %+v, want %s with attention %v", repo, tc.want, tc.attention)
			}
		})
	}
}

func TestStoppingFactoryCountsAsActive(t *testing.T) {
	since := now.Add(-3 * time.Minute)
	stopping := runningState("a/stopping")
	stopping.Status, stopping.DrainingSince = store.ProcessDraining, &since
	stopping.Slots, stopping.DashboardAddr = 3, "127.0.0.1:8080"
	stopping.SlotActivity = []store.SlotState{
		{Slot: 1, Busy: true, Stage: store.StageCoding},
		{Slot: 2},
		{Slot: 3, Busy: true, Stage: store.StageReviewing, PausedBy: "claude"},
	}
	stopping.Today = &store.DaySummary{Day: "2026-12-26"}
	stopped := runningState("b/stopped")
	stopped.Status = store.ProcessStopped
	snap := build(t, stopped, stopping)
	repo := snap.Repositories[0]
	if repo.Name != "a/stopping" || repo.State != StateStopping || !repo.State.Live() || repo.StoppingSince == nil || !repo.StoppingSince.Equal(since) {
		t.Fatalf("stopping repository = %+v", repo)
	}
	want := Slots{Statuses: []SlotStatus{SlotWorking, SlotFree, SlotWaiting}, Working: 1, Waiting: 1, Free: 1}
	if !reflect.DeepEqual(repo.Slots, want) || repo.DashboardAddr != "127.0.0.1:8080" || len(repo.Pauses) != 0 {
		t.Errorf("stopping slots = %+v, pauses %+v", repo.Slots, repo.Pauses)
	}
	if repo.Today == nil || repo.Today.Day != today {
		t.Errorf("stopping factory day = %+v", repo.Today)
	}
	if snap.Summary.Active != 1 || snap.Summary.BusySlots != 2 || snap.Summary.Capacity != 3 {
		t.Errorf("summary = %+v", snap.Summary)
	}

	for name, bad := range map[string]*time.Time{"missing": nil, "after the heartbeat": ptr(now), "unrepresentable": ptr(time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC))} {
		stopping.DrainingSince = bad
		if repo := only(t, stopping); repo.State != StateStopping || repo.StoppingSince != nil {
			t.Errorf("%s start time: %+v", name, repo)
		}
	}
}

func TestOlderStateFileStillWorks(t *testing.T) {
	st, err := store.DecodeState([]byte(`{"schema_version":1,"repository":"o/r","pid":7,"started_at":"2026-12-27T09:00:00Z","heartbeat_at":"2026-12-27T09:59:55Z","status":"running","slots":2,"busy_slots":1,"slot_activity":[{"slot":1,"busy":true,"stage":"coding"},{"slot":2,"busy":false}]}`))
	if err != nil {
		t.Fatal(err)
	}
	repo := only(t, st)
	if repo.State != StateActive || repo.StoppingSince != nil || repo.Slots.Working != 1 || repo.Slots.Free != 1 {
		t.Errorf("older state file = %+v", repo)
	}
}

func TestReleasedPRsAreNotSlots(t *testing.T) {
	st := runningState("o/r")
	st.Slots = 4
	st.SlotActivity = []store.SlotState{
		{Slot: 1, Busy: true, Stage: store.StageCoding},
		{Slot: 2, Busy: true, Stage: store.StageReviewing},
		{Slot: 3, Busy: true, Stage: store.StageFixing},
		{Slot: 4},
	}
	st.Waiting = []store.WaitingPR{{IssueNumber: 1}, {IssueNumber: 2}}
	repo := only(t, st)
	want := Slots{Statuses: []SlotStatus{SlotWorking, SlotWorking, SlotWorking, SlotFree}, Working: 3, Free: 1}
	if !reflect.DeepEqual(repo.Slots, want) || repo.WaitingPRs != 2 || !repo.NeedsAttention {
		t.Errorf("repository = %+v", repo)
	}
}

func TestSlotStatuses(t *testing.T) {
	st := runningState("o/r")
	st.Slots = 5
	st.SlotActivity = []store.SlotState{
		{Slot: 0, Busy: true, Stage: store.StageArchiving},
		{Slot: 1, Busy: true, Stage: store.StageCoding, PausedBy: "claude"},
		{Slot: 2, Busy: true, Stage: store.StageWaitingMerge},
		{Slot: 4, Busy: true, Stage: store.StageCoding},
		{Slot: 5},
		{Slot: 6, Busy: true, Stage: store.StageCoding},
	}
	got := only(t, st).Slots
	want := Slots{Statuses: []SlotStatus{SlotWaiting, SlotWaiting, SlotFree, SlotWorking, SlotFree}, Working: 1, Waiting: 2, Free: 2}
	if !reflect.DeepEqual(got, want) || got.Busy() != 3 || got.Capacity() != 5 {
		t.Errorf("slots = %+v, want %+v", got, want)
	}
	for _, configured := range []int{-1, 1 << 30} {
		st.Slots = configured
		if capacity := only(t, st).Slots.Capacity(); capacity < 0 || capacity > 64 {
			t.Errorf("capacity for %d slots = %d", configured, capacity)
		}
	}
}

func TestProviderPauses(t *testing.T) {
	next := now.Add(time.Hour)
	st := runningState("o/r")
	st.Providers = []store.ProviderAvailability{
		{Provider: "antigravity", Status: store.ProviderPaused, Groups: []string{"gemini", "gemini"}, NextAttempt: &next},
		{Provider: "claude", Status: store.ProviderAvailable},
		{Provider: "codex", Status: store.ProviderProbing},
	}
	repo := only(t, st)
	want := []Pause{{Provider: "antigravity", Groups: []string{"gemini"}, NextAttempt: &next}, {Provider: "codex"}}
	if !reflect.DeepEqual(repo.Pauses, want) || !repo.NeedsAttention {
		t.Errorf("pauses = %+v, attention %v", repo.Pauses, repo.NeedsAttention)
	}
	st.Status = store.ProcessStopped
	st.SlotActivity[0] = store.SlotState{Slot: 1, Busy: true, Stage: store.StageCoding, PausedBy: "codex"}
	if repo = only(t, st); len(repo.Pauses) != 0 || repo.Slots.Waiting != 0 || repo.NeedsAttention {
		t.Errorf("stopped factory still reports a pause: %+v", repo)
	}
}

func TestLimitAlerts(t *testing.T) {
	window := func(kind string, used float64, seconds int64, reset time.Duration) store.LimitWindow {
		return store.LimitWindow{Kind: kind, UsedPercent: &used, DurationSeconds: seconds, ResetsAt: ptr(now.Add(reset))}
	}
	five := func(used float64) store.LimitWindow {
		return window(store.LimitWindow5h, used, store.LimitWindow5hSeconds, 150*time.Minute)
	}
	limits := func(age time.Duration, windows ...store.LimitWindow) []store.ProviderLimits {
		return []store.ProviderLimits{{Provider: "claude", Group: "g", ObservedAt: now.Add(-age), Windows: windows}}
	}
	for name, tc := range map[string]struct {
		limits []store.ProviderLimits
		change func(*store.FactoryState)
		want   []float64
	}{
		"calm":          {limits(0, five(40)), nil, nil},
		"ahead of pace": {limits(0, five(80)), nil, []float64{80}},
		"used up":       {limits(0, five(100)), nil, []float64{100}},
		"both windows":  {limits(0, five(80), window(store.LimitWindowWeekly, 90, store.LimitWindowWeeklySeconds, 84*time.Hour)), nil, []float64{80, 90}},
		"window ended":  {limits(0, window(store.LimitWindow5h, 100, store.LimitWindow5hSeconds, -time.Minute)), nil, nil},
		"oldest":        {limits(MaxLimitAge, window(store.LimitWindow5h, 100, store.LimitWindow5hSeconds, time.Hour)), nil, []float64{100}},
		"too old":       {limits(MaxLimitAge+1, five(100)), nil, nil},
		"future":        {limits(-time.Minute, five(100)), nil, nil},
		"unknown use":   {limits(0, store.LimitWindow{Kind: store.LimitWindow5h}), nil, nil},
		"paused group": {limits(0, five(100)), func(st *store.FactoryState) {
			st.Providers = []store.ProviderAvailability{{Provider: "claude", Status: store.ProviderPaused, Groups: []string{"g"}}}
		}, nil},
		"other group paused": {limits(0, five(100)), func(st *store.FactoryState) {
			st.Providers = []store.ProviderAvailability{{Provider: "claude", Status: store.ProviderPaused, Groups: []string{"x"}}}
		}, []float64{100}},
		"stopped":   {limits(0, five(100)), func(st *store.FactoryState) { st.Status = store.ProcessStopped }, nil},
		"no signal": {limits(0, five(100)), func(st *store.FactoryState) { st.HeartbeatAt = now.Add(-time.Hour) }, nil},
	} {
		t.Run(name, func(t *testing.T) {
			st := runningState("o/r")
			if tc.change != nil {
				tc.change(&st)
			}
			repo := buildRepository("o/r", &record{readable: true, state: st, limits: tc.limits}, now)
			var got []float64
			for _, alert := range repo.LimitAlerts {
				got = append(got, alert.UsedPercent)
				if (alert.LimitAt != nil) != (alert.UsedPercent < 100) || alert.Provider != "claude" || alert.Group != "g" {
					t.Errorf("alert = %+v", alert)
				}
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("alerts = %v, want %v", got, tc.want)
			}
			if len(tc.want) > 0 && !repo.NeedsAttention {
				t.Error("a limit alert does not need attention")
			}
		})
	}
}

func TestDaySummary(t *testing.T) {
	recorded := func(day string) *store.DaySummary {
		return &store.DaySummary{Day: day, Runs: store.RunCounts{Total: 3, Succeeded: 3}, CostUSD: store.Metric[float64]{Total: ptr(2.5), Measured: 1, Eligible: 2}}
	}
	empty := &store.DaySummary{Day: today}
	stale := now.Add(-time.Hour)
	cases := []struct {
		name      string
		status    store.ProcessStatus
		heartbeat time.Time
		day       *store.DaySummary
		want      *store.DaySummary
	}{
		{"current day", store.ProcessRunning, now, recorded(today), recorded(today)},
		{"current day after a crash", store.ProcessRunning, stale, recorded(today), recorded(today)},
		{"stopped yesterday", store.ProcessStopped, stale, recorded("2026-12-26"), empty},
		{"active before its first heartbeat of the day", store.ProcessRunning, now, recorded("2026-12-26"), empty},
		{"crashed yesterday", store.ProcessRunning, stale, recorded("2026-12-26"), nil},
		{"future day", store.ProcessStopped, stale, recorded("2026-12-28"), nil},
		{"invalid day", store.ProcessStopped, stale, recorded("yesterday"), nil},
		{"older factory version", store.ProcessRunning, now, nil, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st := runningState("o/r")
			st.Status, st.HeartbeatAt, st.Today = tc.status, tc.heartbeat, tc.day
			if got := only(t, st).Today; !reflect.DeepEqual(got, tc.want) {
				t.Errorf("today = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestStoppedRepositoryKeepsAllTimeCost(t *testing.T) {
	st := runningState("o/r")
	st.Status = store.ProcessStopped
	st.HeartbeatAt = now.Add(-24 * time.Hour)
	st.Today.Day = st.HeartbeatAt.Format(store.DayLayout)
	st.AllTimeCostUSD = &store.Metric[float64]{Total: ptr(3.0), Measured: 1, Eligible: 2}
	snap := build(t, st)
	if !reflect.DeepEqual(snap.Repositories[0].AllTimeCostUSD, st.AllTimeCostUSD) || snap.Summary.Cost != (CostSummary{}) {
		t.Errorf("historical cost missing or included in today's total: %+v", snap)
	}
}

func TestSummaryAndOrder(t *testing.T) {
	cost := func(total *float64, measured, eligible int) *store.DaySummary {
		return &store.DaySummary{Day: today, CostUSD: store.Metric[float64]{Total: total, Measured: measured, Eligible: eligible}}
	}
	working := runningState("b/working")
	working.Slots = 3
	working.SlotActivity = []store.SlotState{{Slot: 1, Busy: true, Stage: store.StageCoding}, {Slot: 2, Busy: true, Stage: store.StageWaitingMerge}, {Slot: 3}}
	working.Today = cost(ptr(1.5), 1, 2)
	unmeasured := runningState("d/unmeasured")
	unmeasured.Today = cost(nil, 0, 4)
	crashed := runningState("c/crashed")
	crashed.HeartbeatAt = now.Add(-time.Hour)
	crashed.Slots, crashed.SlotActivity = 2, []store.SlotState{{Slot: 1, Busy: true, Stage: store.StageCoding}, {Slot: 2}}
	crashed.Today = cost(ptr(0.5), 1, 1)
	stopped := runningState("a/stopped")
	stopped.Status = store.ProcessStopped
	older := runningState("e/older")
	older.Today = nil

	snap := build(t, unmeasured, stopped, crashed, older, working)
	var names []string
	for _, repo := range snap.Repositories {
		names = append(names, repo.Name)
	}
	if want := []string{"b/working", "c/crashed", "d/unmeasured", "e/older", "a/stopped"}; !reflect.DeepEqual(names, want) {
		t.Errorf("order = %v, want %v", names, want)
	}
	want := Summary{
		Repositories: 5, Active: 3, BusySlots: 2, WorkingSlots: 1, WaitingSlots: 1, Capacity: 5, NeedsAttention: 2,
		Cost: CostSummary{Steps: store.Metric[float64]{Total: ptr(2.0), Measured: 2, Eligible: 7}, MeasuredRepositories: 2, UnmeasuredRepositories: 2},
	}
	if !reflect.DeepEqual(snap.Summary, want) {
		t.Errorf("summary = %+v, want %+v", snap.Summary, want)
	}
	if snap.Day != today || !snap.GeneratedAt.Equal(now) {
		t.Errorf("snapshot of %s at %v", snap.Day, snap.GeneratedAt)
	}
}

func TestFleetCostCoverage(t *testing.T) {
	withCost := func(repository string, cost store.Metric[float64]) store.FactoryState {
		st := runningState(repository)
		st.Today = &store.DaySummary{Day: today, CostUSD: cost}
		return st
	}
	free := withCost("a/free", store.Metric[float64]{Total: ptr(0.0), Measured: 1, Eligible: 1})
	unreported := withCost("b/unreported", store.Metric[float64]{Eligible: 2})
	idle := runningState("c/idle")
	huge := func(repository string) store.FactoryState {
		return withCost(repository, store.Metric[float64]{Total: ptr(math.MaxFloat64), Measured: 1, Eligible: 1})
	}
	cases := []struct {
		name   string
		states []store.FactoryState
		want   CostSummary
	}{
		{"idle fleet", []store.FactoryState{idle}, CostSummary{}},
		{"unreported", []store.FactoryState{idle, unreported}, CostSummary{Steps: store.Metric[float64]{Eligible: 2}, UnmeasuredRepositories: 1}},
		{"measured zero", []store.FactoryState{idle, free}, CostSummary{Steps: store.Metric[float64]{Total: ptr(0.0), Measured: 1, Eligible: 1}, MeasuredRepositories: 1}},
		{"overflow", []store.FactoryState{huge("a/huge"), huge("b/huge")}, CostSummary{Steps: store.Metric[float64]{Total: ptr(math.MaxFloat64), Measured: 1, Eligible: 2}, MeasuredRepositories: 1, UnmeasuredRepositories: 1}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := build(t, tc.states...).Summary.Cost; !reflect.DeepEqual(got, tc.want) {
				t.Errorf("cost = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestNewestLimitsPerProvider(t *testing.T) {
	limit := func(provider, group string, age time.Duration, used float64) store.ProviderLimits {
		return store.ProviderLimits{Provider: provider, Group: group, ObservedAt: now.Add(-age), Windows: []store.LimitWindow{{Kind: store.LimitWindow5h, UsedPercent: &used}}}
	}
	records := map[string]*record{
		"a/one": {readable: true, state: runningState("a/one"), limits: []store.ProviderLimits{
			limit("antigravity", "old", time.Hour, 10), limit("claude", "", time.Minute, 20), limit("codex", "", -time.Minute, 90),
		}},
		"b/two": {readable: true, state: runningState("b/two"), limits: []store.ProviderLimits{
			limit("antigravity", "gemini", time.Minute, 30), limit("claude", "", time.Hour, 40), limit("codex", "", time.Hour, 50),
		}},
	}
	snap := buildSnapshot(records, now)
	want := []store.ProviderLimits{limit("antigravity", "gemini", time.Minute, 30), limit("claude", "", time.Minute, 20), limit("codex", "", time.Hour, 50)}
	if !reflect.DeepEqual(snap.Limits, want) {
		t.Errorf("limits = %+v, want %+v", snap.Limits, want)
	}
}

func TestSnapshotsShareNoMemory(t *testing.T) {
	newRecords := func() map[string]*record {
		st := runningState("o/r")
		st.Today.CostUSD = store.Metric[float64]{Total: ptr(1.0), Measured: 1, Eligible: 1}
		st.AllTimeCostUSD = st.Today.CostUSD.Clone()
		st.Providers = []store.ProviderAvailability{{Provider: "claude", Status: store.ProviderPaused, Groups: []string{"g"}, NextAttempt: ptr(now.Add(time.Hour))}}
		return map[string]*record{"o/r": {readable: true, state: st, limits: []store.ProviderLimits{
			{Provider: "claude", ObservedAt: now, Windows: []store.LimitWindow{{Kind: store.LimitWindow5h, UsedPercent: ptr(1.0), ResetsAt: ptr(now)}}},
		}}}
	}
	want := buildSnapshot(newRecords(), now)
	records := newRecords()
	first, second := buildSnapshot(records, now), buildSnapshot(records, now)
	repo, window := &first.Repositories[0], &first.Limits[0].Windows[0]
	*repo.AllTimeCostUSD.Total = 8
	*repo.Today.CostUSD.Total, *repo.Pauses[0].NextAttempt = 9, now
	repo.Pauses[0].Groups[0], repo.Slots.Statuses[0] = "changed", SlotWaiting
	*window.UsedPercent, *window.ResetsAt = 99, now.Add(time.Hour)
	*first.Summary.Cost.Steps.Total = 9
	if !reflect.DeepEqual(second, want) {
		t.Errorf("changing one snapshot changed another:\n%+v\n%+v", second, want)
	}
	if !reflect.DeepEqual(records, newRecords()) {
		t.Errorf("changing a snapshot changed the cached state: %+v", records["o/r"])
	}
}

func TestWorkOutsideSlotsStaysApartFromTheSlotCount(t *testing.T) {
	archive := store.SlotState{Slot: 0, Busy: true, Kind: store.KindArchive, Stage: store.StageWaitingMerge}
	running := runningState("a/running")
	running.Slots = 2
	running.SlotActivity = []store.SlotState{archive, {Slot: 1}, {Slot: 2}}
	stopped := runningState("b/stopped")
	stopped.Status, stopped.SlotActivity = store.ProcessStopped, []store.SlotState{{Slot: 0, Busy: true, Kind: store.KindIssue, Stage: store.StageFixing}, {Slot: 1}}

	snap := build(t, running, stopped)
	first, second := snap.Repositories[0], snap.Repositories[1]
	if first.Slots.Busy() != 0 || first.Slots.Capacity() != 2 {
		t.Errorf("slots = %+v, want two free slots", first.Slots)
	}
	merging := []OutsideWork{{Kind: store.KindArchive, WaitingMerge: true}}
	if !reflect.DeepEqual(first.Outside, merging) || !reflect.DeepEqual(second.Outside, []OutsideWork{{Kind: store.KindIssue}}) {
		t.Errorf("outside work = %+v and %+v", first.Outside, second.Outside)
	}
	if snap.Summary.BusySlots != 0 || snap.Summary.Capacity != 2 || !reflect.DeepEqual(snap.Summary.Outside, merging) {
		t.Errorf("summary = %+v, want only the outside work of the live factory", snap.Summary)
	}
	if plain := only(t, runningState("c/plain")); plain.Outside != nil {
		t.Errorf("outside work without any = %+v", plain.Outside)
	}
}

func TestStartOfTheFactoryProcess(t *testing.T) {
	started := now.Add(-6 * time.Hour)
	for name, tc := range map[string]struct {
		recorded time.Time
		want     *time.Time
	}{
		"earlier":         {started.In(time.FixedZone("east", 3600)), &started},
		"now":             {now, &now},
		"missing":         {time.Time{}, nil},
		"future":          {now.Add(time.Nanosecond), nil},
		"unrepresentable": {time.Date(-1, 1, 1, 0, 0, 0, 0, time.UTC), nil},
	} {
		st := runningState("o/r")
		st.StartedAt = tc.recorded
		if got := only(t, st).StartedAt; !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: started at %v, want %v", name, got, tc.want)
		}
	}
}
