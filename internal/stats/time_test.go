package stats

import (
	"math"
	"testing"
	"time"
	_ "time/tzdata"

	"dumb-factory/internal/fleet"
	"dumb-factory/internal/store"
)

func waiting(start, end time.Time) store.TaskRecord {
	r := merged(end, 1)
	r.StartedAt = start
	r.Phases = &store.TaskPhases{AfterReady: end.Sub(start), FinalWait: &store.ReadySplit{Merge: end.Sub(start)},
		HumanWaits: []store.HumanWait{{Reason: store.WaitMerge, Start: start, End: end, Final: true}}}
	return r
}

func checkTime(t *testing.T, p Period, phase Phase, elapsed, adjusted time.Duration) {
	t.Helper()
	sample := p.Seconds[phase]
	for _, v := range []struct {
		d    Distribution
		want time.Duration
	}{{sample.Elapsed, elapsed}, {sample.Adjusted, adjusted}} {
		if v.want < 0 {
			if v.d.Median.Value != nil || v.d.Median.Counted != 0 || v.d.P90 != nil {
				t.Fatalf("%v: expected unknown, got %+v", phase, v.d)
			}
		} else {
			figure(t, v.d.Median, v.want.Seconds(), 1, 1)
			check(t, v.d.P90, v.want.Seconds())
		}
	}
}

func TestWarsawClockChanges(t *testing.T) {
	zone, err := time.LoadLocation("Europe/Warsaw")
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		month                      time.Month
		day, endHour               int
		elapsed, outside, repeated time.Duration
	}{
		{time.March, 29, 10, 9 * time.Hour, 0, 0},
		{time.March, 29, 12, 11 * time.Hour, 2 * time.Hour, 0},
		{time.October, 25, 10, 11 * time.Hour, 0, 2 * time.Hour},
	} {
		start := time.Date(2026, test.month, test.day, 0, 0, 0, 0, zone).UTC()
		end := time.Date(2026, test.month, test.day, test.endHour, 0, 0, 0, zone).UTC()
		q := Query{Now: end, Location: zone, QuietEnd: 10 * time.Hour}
		p := Calculate([]fleet.RepositoryStatistics{repo("a", waiting(start, end))}, q).Current
		checkTime(t, p, HumanWait, test.elapsed, test.outside)
		checkTime(t, p, Delivery, test.elapsed, test.outside)
		q.QuietStart, q.QuietEnd = 2*time.Hour, 3*time.Hour
		if got := q.overlap(start, end); got != test.repeated {
			t.Fatalf("%v: counted %v in local 02:00-03:00", start, got)
		}
	}
}

func utc(day, hour, minute int) time.Time {
	return time.Date(2026, 12, day, hour, minute, 0, 0, time.UTC)
}

func TestOvernightWaits(t *testing.T) {
	for _, test := range []struct {
		start, end time.Time
		outside    time.Duration
	}{
		{utc(29, 21, 0), utc(30, 7, 0), 2 * time.Hour},
		{utc(29, 22, 0), utc(30, 6, 0), 0},
		{utc(29, 6, 0), utc(29, 22, 0), 16 * time.Hour},
		{utc(22, 21, 0), utc(30, 7, 0), 114 * time.Hour},
		{utc(29, 22, 0).Add(-1), utc(30, 6, 0).Add(1), 2},
	} {
		p := Calculate([]fleet.RepositoryStatistics{repo("a", waiting(test.start, test.end))}, Query{Now: now, QuietStart: 22 * time.Hour, QuietEnd: 6 * time.Hour}).Current
		checkTime(t, p, Merge, test.end.Sub(test.start), test.outside)
		if *p.Slowest[0].Adjusted != test.outside {
			t.Fatal("incorrect exact time")
		}
	}
}

func TestRecalculateBothPeriods(t *testing.T) {
	input := []fleet.RepositoryStatistics{repo("a", waiting(utc(23, 2, 0), utc(23, 8, 0)), waiting(utc(30, 2, 0), utc(30, 8, 0)))}
	for _, end := range []int{6, 4, 0} {
		report := Calculate(input, Query{Now: now, QuietEnd: time.Duration(end) * time.Hour})
		for _, p := range []Period{report.Current, report.Previous} {
			checkTime(t, p, HumanWait, 6*time.Hour, time.Duration(8-max(end, 2))*time.Hour)
		}
		check(t, report.Current.Seconds[Delivery].Adjusted.Median.Change.Percent, 0)
	}
}

func TestTaskPhases(t *testing.T) {
	const m = time.Minute
	q := Query{Now: now, QuietEnd: 10 * time.Hour}
	a := waiting(utc(29, 20, 5), utc(30, 8, 0))
	a.StartedAt = utc(29, 20, 0)
	a.EndedAt = utc(30, 9, 0)
	a.Phases.AfterReady = 740 * m
	a.Phases.ConflictRepair = 40 * m
	a.Phases.HumanWaits[0].Final = false
	a.Phases.HumanWaits = append(a.Phases.HumanWaits, store.HumanWait{Reason: store.WaitMerge, Start: utc(30, 8, 45), End: a.EndedAt, Final: true})
	a.Phases.FinalWait = &store.ReadySplit{CI: 5 * m, Merge: 15 * m}
	p := Calculate([]fleet.RepositoryStatistics{repo("a", a)}, q).Current
	checkTime(t, p, AfterReady, 740*m, 245*m)
	checkTime(t, p, ConflictRepair, 40*m, 40*m)
	checkTime(t, p, CI, 5*m, 5*m)
	checkTime(t, p, Merge, 15*m, 0)
	checkTime(t, p, Delivery, 780*m, 285*m)
	figure(t, p.Seconds[Merge].MedianWhenElapsedPositive, 0, 1, 1)
	for _, test := range []struct{ ready, fix, ci, merge time.Duration }{
		{484 * m, 0, 4 * m, 480 * m}, {75 * m, 20 * m, 5 * m, 60 * m}, {70 * m, 20 * m, 0, 60 * m}, {80 * m, 0, 20 * m, 60 * m},
	} {
		end := utc(30, 10, 0)
		b := waiting(end.Add(-test.merge), end)
		b.StartedAt = end.Add(-test.ready - test.fix)
		b.Phases.AfterReady, b.Phases.Fix = test.ready, test.fix
		b.Phases.FinalWait.CI = test.ci
		p = Calculate([]fleet.RepositoryStatistics{repo("b", b)}, q).Current
		checkTime(t, p, AfterReady, test.ready, test.ready-test.merge)
		checkTime(t, p, Merge, test.merge, 0)
		checkTime(t, p, CI, test.ci, test.ci)
		checkTime(t, p, Fix, test.fix, test.fix)
	}
}

func TestOnlyHumanWaitIsRemoved(t *testing.T) {
	a := waiting(utc(29, 20, 0), utc(30, 5, 0))
	a.StartedAt = utc(29, 17, 0)
	a.Phases.Coding = 3 * time.Hour
	q := Query{Now: now, QuietEnd: 10 * time.Hour}
	p := Calculate([]fleet.RepositoryStatistics{repo("a", a)}, q).Current
	checkTime(t, p, Delivery, 12*time.Hour, 7*time.Hour)
	checkTime(t, p, Merge, 9*time.Hour, 4*time.Hour)
	a.Phases.HumanWaits[0].Start = utc(30, 4, 0)
	a.Phases.HumanWaits = append([]store.HumanWait{{Reason: store.WaitEscalation, Start: utc(30, 1, 0), End: utc(30, 3, 0)}}, a.Phases.HumanWaits...)
	a.Phases.AfterReady = 2 * time.Hour
	a.Phases.Other = 7 * time.Hour
	a.Phases.FinalWait.Merge = 2 * time.Hour
	p = Calculate([]fleet.RepositoryStatistics{repo("a", a)}, q).Current
	checkTime(t, p, Delivery, 12*time.Hour, 9*time.Hour)
	checkTime(t, p, AfterReady, 2*time.Hour, time.Hour)
	checkTime(t, p, Merge, 2*time.Hour, time.Hour)
	checkTime(t, p, HumanWait, 3*time.Hour, 0)
}

func TestUnknownWaits(t *testing.T) {
	q := Query{Now: now, QuietEnd: 10 * time.Hour}
	for _, tc := range []struct {
		reason     string
		start, end *time.Time
		outside    time.Duration
	}{
		{store.WaitAfterReady, ptr(utc(30, 13, 0)), ptr(utc(30, 15, 0)), 4 * time.Hour},
		{store.WaitAfterReady, ptr(utc(30, 8, 0)), ptr(utc(30, 9, 0)), unknown},
		{store.WaitAfterReady, nil, nil, unknown},
		{store.WaitEscalation, ptr(utc(29, 21, 0)), ptr(utc(30, 8, 0)), unknown},
		{store.WaitDraft, ptr(utc(29, 21, 0)), ptr(utc(30, 8, 0)), unknown},
	} {
		a := merged(utc(30, 16, 0), 1)
		a.StartedAt = utc(30, 12, 0)
		if tc.outside < 0 {
			a.StartedAt = utc(29, 20, 0)
			a.EndedAt = utc(30, 9, 0)
		}
		d := a.EndedAt.Sub(a.StartedAt)
		a.Phases = &store.TaskPhases{AfterReady: 2 * time.Hour, Other: d - 2*time.Hour, UnknownWaits: []store.UnknownWait{{Reason: tc.reason, Start: tc.start, End: tc.end}}}
		input := []fleet.RepositoryStatistics{repo("a", a)}
		p := Calculate(input, q).Current
		checkTime(t, p, HumanWait, unknown, unknown)
		checkTime(t, p, Delivery, d, tc.outside)
		checkTime(t, p, Merge, unknown, unknown)
		ready := 2 * time.Hour
		if tc.reason == store.WaitAfterReady && tc.outside < 0 {
			ready = unknown
		}
		checkTime(t, p, AfterReady, 2*time.Hour, ready)
		checkTime(t, Calculate(input, Query{Now: now}).Current, Delivery, d, d)
	}
}

func TestUnsplitAndMissingPhases(t *testing.T) {
	a := merged(utc(30, 9, 0), 1)
	a.Phases = &store.TaskPhases{AfterReady: time.Hour, UnknownWaits: []store.UnknownWait{{Reason: store.WaitAfterReady, Start: &a.StartedAt, End: &a.EndedAt}}}
	r := repo("a")
	for i := 0; i < 10; i++ {
		r.Tasks.Tasks = append(r.Tasks.Tasks, a)
	}
	q := Query{Now: now, QuietEnd: 10 * time.Hour}
	p := Calculate([]fleet.RepositoryStatistics{r}, q).Current
	if f := p.Seconds[Delivery].Adjusted.Median; f.Value != nil || f.Coverage != (Coverage{0, 10}) {
		t.Fatal(f)
	}
	a.Phases.AfterReadyUnknown, a.Phases.LimitPauseUnknown = true, true
	p = Calculate([]fleet.RepositoryStatistics{repo("a", a)}, q).Current
	checkTime(t, p, AfterReady, unknown, unknown)
	checkTime(t, p, LimitPause, unknown, unknown)
	a.Phases = nil
	p = Calculate([]fleet.RepositoryStatistics{repo("a", a)}, q).Current
	checkTime(t, p, Delivery, time.Hour, unknown)
	checkTime(t, p, HumanWait, unknown, unknown)
}

func TestCorruptTasks(t *testing.T) {
	a, b, c := merged(now, math.NaN()), merged(now, math.Inf(1)), merged(now, -1)
	a.StartedAt = now.Add(time.Hour)
	b.StartedAt = now.AddDate(-400, 0, 0)
	c.Phases = &store.TaskPhases{Coding: -1, Other: time.Hour + 1}
	a.Usage.InputTokens = metric(int64(math.MaxInt64), 2)
	a.ChangeSize = &store.ChangeSize{TestData: &store.LineCounts{}, Code: store.LineCounts{Added: math.MaxUint64, Deleted: 1}}
	b.Commands = []store.TaskCommandStep{command("fix", -1, 0, false), command("implementation", 1, 2, false)}
	c.Commands = []store.TaskCommandStep{command("fix", 1, -1, false)}
	p := Calculate([]fleet.RepositoryStatistics{repo("a", a, b, c)}, Query{Now: now}).Current
	if p.CostUSD.Median.Value != nil || p.Changes.Code.Value != nil || p.TestTime.Value != nil || p.Seconds[Coding].Elapsed.Median.Value != nil {
		t.Fatal("invalid values counted")
	}
	figure(t, p.Seconds[Delivery].Elapsed.Median, 3600, 1, 3)
	figure(t, p.Tokens.Median, 30, 2, 3)
}

func TestMalformedWaitWithAndWithoutQuietHours(t *testing.T) {
	a := waiting(utc(30, 8, 0), utc(30, 9, 0))
	a.Phases.HumanWaits[0].Start = utc(30, 10, 0)
	input := []fleet.RepositoryStatistics{repo("a", a)}
	p := Calculate(input, Query{Now: now}).Current
	checkTime(t, p, Delivery, time.Hour, time.Hour)
	checkTime(t, p, HumanWait, unknown, unknown)
	p = Calculate(input, Query{Now: now, QuietEnd: 10 * time.Hour}).Current
	checkTime(t, p, Delivery, time.Hour, unknown)
	checkTime(t, p, Merge, time.Hour, unknown)
}

func TestEscalationWithoutResume(t *testing.T) {
	a := merged(utc(30, 8, 0), 1)
	a.StartedAt = utc(29, 20, 0)
	a.Escalations = 1
	a.Phases = &store.TaskPhases{Coding: time.Hour, Other: 11 * time.Hour, AfterReadyUnknown: true, UnknownWaits: []store.UnknownWait{{Reason: store.WaitEscalation, Start: ptr(utc(29, 21, 0)), End: &a.EndedAt}}}
	p := Calculate([]fleet.RepositoryStatistics{repo("a", a)}, Query{Now: now, QuietEnd: 10 * time.Hour}).Current
	checkTime(t, p, Delivery, 12*time.Hour, unknown)
	checkTime(t, p, Other, 11*time.Hour, 11*time.Hour)
	checkTime(t, p, AfterReady, unknown, unknown)
}
