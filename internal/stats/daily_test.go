package stats

import (
	"math"
	"slices"
	"testing"
	"time"

	"dumb-factory/internal/fleet"
	"dumb-factory/internal/store"
)

func weekly(group string, points float64) store.DailyLimitUse {
	return store.DailyLimitUse{LimitKey: store.LimitKey{Provider: "provider", Group: group, Window: store.LimitWindowWeekly}, Readings: 2, Points: &points}
}

func TestWeeklyLimits(t *testing.T) {
	a, b := repo("a"), repo("b")
	missing := weekly("missing", 30)
	missing.Readings = 1
	short := weekly("short", 2)
	short.Window = store.LimitWindow5h
	a.Daily.Days = []store.DailyRecord{
		{Day: "2026-12-22", LimitUse: []store.DailyLimitUse{weekly("first", 90)}},
		{Day: "2026-12-24", LimitUse: []store.DailyLimitUse{weekly("first", 20), weekly("zero", 0), missing, short}},
		{Day: "2026-12-25", LimitUse: []store.DailyLimitUse{weekly("first", 3)}},
	}
	b.Daily.Days = []store.DailyRecord{
		{Day: "2026-12-24", LimitUse: []store.DailyLimitUse{weekly("first", 15)}},
		{Day: "2026-12-25", LimitUse: []store.DailyLimitUse{weekly("first", 8)}},
	}
	got := Calculate([]fleet.RepositoryStatistics{a, b}, Query{Now: now})
	limits := got.Current.Limits
	if len(limits) != 3 || limits[0].Days != (Coverage{2, 7}) || limits[1].Days.Counted != 0 || limits[1].Points != nil || limits[2].Days.Counted != 1 {
		t.Fatalf("limits = %+v", limits)
	}
	check(t, limits[0].Points, 28)
	check(t, limits[2].Points, 0)
	check(t, got.Previous.Limits[0].Points, 90)
	check(t, got.Repositories[1].Current.Limits[0].Points, 23)
	b.Daily.Days = b.Daily.Days[:1]
	a.Daily.Days = a.Daily.Days[1:2]
	check(t, Calculate([]fleet.RepositoryStatistics{a, b}, Query{Now: now}).Current.Limits[0].Points, 20)
}

func work(provider, model, role string, cost float64) store.DailyAgentUsage {
	return store.DailyAgentUsage{Provider: provider, Model: model, Role: role, Usage: store.Usage{
		Steps: 1, InputTokens: metric(int64(11), 1), OutputTokens: metric(int64(4), 1), CostUSD: metric(cost, 1),
	}}
}

func TestAllAgentWork(t *testing.T) {
	a := repo("a", merged(now, 6))
	b := repo("b")
	open := work("a", "model", "code", 4)
	archive := work("a", "model", "archive", 2)
	missing := work("b", "model", "code", 0)
	missing.Usage.CostUSD = store.Metric[float64]{Eligible: 1}
	a.Daily.Days = []store.DailyRecord{
		{Day: "2026-12-23", AgentUsage: []store.DailyAgentUsage{archive}},
		{Day: "2026-12-29", AgentUsage: []store.DailyAgentUsage{open, missing, archive}},
	}
	b.Daily.Days = []store.DailyRecord{{Day: "2026-12-30", AgentUsage: []store.DailyAgentUsage{open, work("a", "other", "code", 1)}}}
	report := Calculate([]fleet.RepositoryStatistics{a, b}, Query{Now: now})
	figure(t, report.Current.CostUSD.Median, 6, 1, 1)
	check(t, report.Repositories[0].Current.Work[1].CostUSD.Total, 4)
	check(t, report.Previous.Work[0].CostUSD.Total, 2)
	rows := report.Current.Work
	if len(rows) != 4 || rows[0].Role != "archive" || rows[2].Model != "other" || rows[3].CostUSD.Known() || rows[3].CostUSD.Eligible != 1 {
		t.Fatalf("work = %+v", rows)
	}
	check(t, rows[0].CostUSD.Total, 2)
	check(t, rows[1].CostUSD.Total, 8)
	if *rows[1].Steps != 2 || *rows[1].InputTokens.Total != 22 || *rows[1].OutputTokens.Total != 8 {
		t.Fatal(rows[1])
	}
}

func TestSlotUse(t *testing.T) {
	r := repo("a")
	day := store.DailyRecord{Day: "2026-12-29"}
	const hour = int64(time.Hour)
	for i := 0; i < 10; i++ {
		h := store.DailyHour{Hour: i, RunningNS: hour, FreeByReason: map[string]int64{"no_tasks": 2 * hour}}
		if i < 5 {
			h.WorkingNS = hour
			h.FreeByReason["no_tasks"] -= hour
		}
		day.Hours = append(day.Hours, h)
	}
	r.Daily.Days = []store.DailyRecord{{Day: "2026-12-28", Incomplete: true}, day}
	s := Calculate([]fleet.RepositoryStatistics{r}, Query{Now: now}).Current.Slots
	figure(t, s.Working, .25, 10, 168)
	figure(t, s.Free, .75, 10, 168)
	figure(t, s.FreeByReason["no_tasks"], .75, 10, 168)
	figure(t, s.Paused, 0, 10, 168)
	if *s.Elapsed.Running != 10*time.Hour || *s.Elapsed.Total != 20*time.Hour || *s.Outside.Total != 20*time.Hour || s.Outside.Estimated || !slices.Equal(s.IncompleteDays, []string{"2026-12-28"}) {
		t.Fatalf("slot totals = %+v", s)
	}
}

func TestPartialSlotHour(t *testing.T) {
	r := repo("a")
	const minute = int64(time.Minute)
	r.Daily.Days = []store.DailyRecord{{Day: "2026-12-30", Hours: []store.DailyHour{
		{Hour: 0, RunningNS: 60 * minute, WaitingNS: 20 * minute, PausedNS: 30 * minute, FreeByReason: map[string]int64{"blocked_by_merge": 10 * minute}},
	}}}
	q := Query{Now: now, Location: time.FixedZone("east", 5*3600+1800), QuietEnd: 6 * time.Hour}
	s := Calculate([]fleet.RepositoryStatistics{r}, q).Current.Slots
	figure(t, s.Paused, .5, 1, 168)
	figure(t, s.Waiting, 1.0/3, 1, 168)
	figure(t, s.BlockedOutside, 1.0/6, 1, 168)
	if *s.Elapsed.Waiting != 20*time.Minute || *s.Elapsed.BlockedByMerge != 10*time.Minute || *s.Outside.Waiting != 10*time.Minute || *s.Outside.BlockedByMerge != 5*time.Minute ||
		*s.Outside.Total != 30*time.Minute || *s.Outside.Running != 30*time.Minute || !s.Outside.Estimated {
		t.Fatalf("slot times = %+v", s)
	}
	q.QuietEnd = 7 * time.Hour
	s = Calculate([]fleet.RepositoryStatistics{r}, q).Current.Slots
	if *s.Outside.Total != 0 || s.BlockedOutside.Value != nil || s.Outside.Estimated {
		t.Fatal("expected a measured zero with no share")
	}
}

func TestInvalidDailyValues(t *testing.T) {
	r := repo("a")
	const huge = math.MaxInt64
	row := work("a", "b", "c", math.MaxFloat64)
	row.Usage.InputTokens = metric(int64(huge), 1)
	for i := 0; i < 2; i++ {
		r.Daily.Days = append(r.Daily.Days, store.DailyRecord{
			Day:        now.AddDate(0, 0, i-1).Format(store.DayLayout),
			Hours:      []store.DailyHour{{RunningNS: 1, WorkingNS: huge}, {Hour: 1, RunningNS: 1, PausedNS: -1}},
			AgentUsage: []store.DailyAgentUsage{row},
			LimitUse:   []store.DailyLimitUse{weekly("a", math.Inf(1)), weekly("b", math.MaxFloat64)},
		})
	}
	p := Calculate([]fleet.RepositoryStatistics{r}, Query{Now: now}).Current
	if p.Slots.Working.Value != nil || p.Slots.Elapsed.Total != nil || p.Work[0].CostUSD.Known() || p.Work[0].InputTokens.Known() ||
		p.Limits[0].Points != nil || p.Limits[1].Points != nil {
		t.Fatal("invalid values counted")
	}
}

func TestStepCountOverflow(t *testing.T) {
	r := repo("a")
	huge := work("a", "b", "c", 1)
	huge.Usage.Steps = math.MaxInt
	r.Daily.Days = []store.DailyRecord{{Day: "2026-12-29", AgentUsage: []store.DailyAgentUsage{huge}}, {Day: "2026-12-30", AgentUsage: []store.DailyAgentUsage{huge}}}
	row := Calculate([]fleet.RepositoryStatistics{r}, Query{Now: now}).Current.Work[0]
	if row.Steps != nil || row.CostUSD.Known() || row.InputTokens.Known() || row.OutputTokens.Known() {
		t.Fatal(row)
	}
}

func TestOutsideSlotDenominators(t *testing.T) {
	r := repo("a")
	for _, date := range []string{"2026-12-28", "2026-12-29"} {
		day := store.DailyRecord{Day: date}
		for i := 0; i < 20; i++ {
			h := store.DailyHour{Hour: i, RunningNS: int64(time.Hour)}
			switch {
			case i < 8:
				h.FreeByReason = map[string]int64{"no_tasks": h.RunningNS}
			case i < 11:
				h.FreeByReason = map[string]int64{"blocked_by_merge": h.RunningNS}
			default:
				h.WorkingNS = h.RunningNS
			}
			day.Hours = append(day.Hours, h)
		}
		r.Daily.Days = append(r.Daily.Days, day)
	}
	s := Calculate([]fleet.RepositoryStatistics{r}, Query{Now: now, QuietEnd: 8 * time.Hour}).Current.Slots
	figure(t, s.BlockedOutside, .25, 40, 168)
	figure(t, s.FreeByReason["no_tasks"], .4, 40, 168)
	figure(t, s.FreeByReason["blocked_by_merge"], .15, 40, 168)
	if *s.Outside.Running != 24*time.Hour || *s.Outside.Total != 24*time.Hour || *s.Outside.BlockedByMerge != 6*time.Hour || *s.Elapsed.Running != 40*time.Hour {
		t.Fatal(s)
	}
}
