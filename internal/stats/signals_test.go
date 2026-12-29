package stats

import (
	"math"
	"slices"
	"strconv"
	"testing"
	"time"

	"dumb-factory/internal/fleet"
	"dumb-factory/internal/store"
)

func signalKinds(t *testing.T, report Report, want ...SignalKind) {
	t.Helper()
	var got []SignalKind
	for _, s := range report.Signals {
		got = append(got, s.Kind)
	}
	if !slices.Equal(got, want) || len(want) > 0 && !report.SignalsAvailable {
		t.Fatalf("signals = %v, available = %t, want %v", got, report.SignalsAvailable, want)
	}
}

func TestChecksNameTheirState(t *testing.T) {
	fresh, calm, old := repo("a"), repo("a"), repo("a")
	fresh.Limits = []store.ProviderLimits{reading("g", 0, 75)}
	calm.Limits = []store.ProviderLimits{reading("g", 0, 10)}
	old.Limits = []store.ProviderLimits{reading("g", time.Hour, 75)}
	for want, r := range map[SignalState]fleet.RepositoryStatistics{SignalFired: fresh, SignalWithin: calm, SignalInsufficient: old} {
		report := Calculate([]fleet.RepositoryStatistics{r}, Query{Now: now})
		fired := 0
		for _, check := range report.Checks {
			if check.State == SignalFired {
				fired++
			}
			expected := SignalInsufficient
			if check.Kind == WeeklyPace {
				expected = want
				if got := check.Forecast.ElapsedPercent; got < 49 || got > 51 {
					t.Errorf("%s: elapsed = %v, want half of the week", want, got)
				}
			}
			if check.State != expected {
				t.Errorf("%s: %s is %s, want %s", want, check.Kind, check.State, expected)
			}
		}
		if len(report.Checks) != 18 || fired != len(report.Signals) || report.SignalsAvailable != (want != SignalInsufficient) {
			t.Errorf("%s: %d checks, %d fired, %d signals, available %t", want, len(report.Checks), fired, len(report.Signals), report.SignalsAvailable)
		}
	}
}

func TestComparisonSignalThresholds(t *testing.T) {
	for _, tc := range []struct {
		name             string
		kind             SignalKind
		before, boundary float64
		want             [3]bool
	}{
		{"cost", CostPerTask, 5, 6.5, [3]bool{false, true, true}},
		{"phase factor", PhaseTime, 900, 1350, [3]bool{false, true, true}},
		{"phase increase", PhaseTime, 60, 360, [3]bool{false, true, true}},
		{"approval floor", FirstRoundApprovals, .8, .75, [3]bool{true, false, false}},
		{"approval decline", FirstRoundApprovals, .7, .7, [3]bool{true, false, false}},
		{"rounds", ReviewRounds, 1, 1.5, [3]bool{false, true, true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for i, value := range []float64{math.Nextafter(tc.boundary, 0), tc.boundary, math.Nextafter(tc.boundary, math.Inf(1))} {
				for _, counts := range [][2]int{{9, 10}, {10, 9}, {10, 10}, {11, 11}} {
					current := Figure{Coverage: Coverage{counts[0], 20}, Value: ptr(value), exact: decimal(value)}
					previous := Figure{Coverage: Coverage{counts[1], 20}, Value: ptr(tc.before), exact: decimal(tc.before)}
					current.compare(previous, tc.kind == FirstRoundApprovals)
					var r Report
					r.comparison(tc.kind, Coding, current, previous)
					want := tc.want[i] && counts[0] >= 10 && counts[1] >= 10
					if (len(r.Signals) == 1) != want {
						t.Errorf("%v after %v, samples %v: got %d signals, want signal %t", value, tc.before, counts, len(r.Signals), want)
					}
				}
			}
		})
	}
}

func TestPhaseSignalsFollowRecordingAndSamples(t *testing.T) {
	r := repo("o/r")
	for i := 0; i < 10; i++ {
		for _, d := range []time.Duration{5 * time.Minute, 10 * time.Minute} {
			end := now
			if d == 5*time.Minute {
				end = now.AddDate(0, 0, -8)
			}
			task := merged(end, d.Minutes())
			task.StartedAt = end.Add(-8 * d)
			task.Phases = &store.TaskPhases{Coding: d, Review: d, Fix: d, ConflictRepair: d, LimitPause: d, AfterReady: 2 * d, Other: d, FinalWait: &store.ReadySplit{CI: d, Merge: d}}
			r.Tasks.Tasks = append(r.Tasks.Tasks, task)
		}
	}
	for _, end := range []time.Time{now, now.AddDate(0, 0, -8)} {
		for i := 0; i < 15; i++ {
			zero := merged(end, 1)
			zero.Phases = &store.TaskPhases{Other: time.Hour}
			zero.Usage.CostUSD.Total = nil
			r.Tasks.Tasks = append(r.Tasks.Tasks, zero)
		}
	}
	for _, tc := range []struct {
		name       string
		late       bool
		incomplete int
		all        bool
	}{
		{"complete", false, 0, true}, {"late", true, 0, false}, {"earlier incomplete", false, 20, false}, {"current incomplete", false, 29, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			other := repo("o/other", merged(now.AddDate(0, 0, -8), 5))
			if tc.late {
				other.Tasks.PhasesStartedAt = &now
			}
			if tc.incomplete > 0 {
				other.Daily.Days = []store.DailyRecord{{Day: utc(tc.incomplete, 0, 0).Format(store.DayLayout), Incomplete: true}}
			}
			report := Calculate([]fleet.RepositoryStatistics{r, other}, Query{Now: now})
			want := []Phase{Coding, Review, Fix, ConflictRepair}
			if tc.all {
				want = append(want, LimitPause, AfterReady, CI, Merge)
			}
			if len(report.Signals) != len(want)+1 || report.Signals[0].Kind != CostPerTask {
				t.Fatalf("signals = %+v", report.Signals)
			}
			for i, s := range report.Signals[1:] {
				if s.Kind != PhaseTime || s.Phase != want[i] || s.Current.Counted != 10 || s.Previous.Counted != 10 {
					t.Fatalf("phase signal = %+v", s)
				}
			}
		})
	}
}

func TestAdjustedSignalSamples(t *testing.T) {
	q := Query{Now: now, QuietEnd: 10 * time.Hour}
	earlier := waiting(utc(23, 9, 0), utc(23, 10, 0))
	current := waiting(utc(30, 9, 0), utc(30, 10, 10))
	unknown := waiting(utc(30, 8, 0), utc(30, 9, 0))
	unknown.Phases.FinalWait = nil
	unknown.Phases.HumanWaits = nil
	unknown.Phases.UnknownWaits = []store.UnknownWait{{Reason: store.WaitAfterReady}}
	r := repo("o/r")
	for i := 0; i < 10; i++ {
		r.Tasks.Tasks = append(r.Tasks.Tasks, earlier, current, unknown, unknown)
	}
	got := Calculate([]fleet.RepositoryStatistics{r}, q)
	signalKinds(t, got, PhaseTime, PhaseTime)
	for i, phase := range []Phase{AfterReady, Merge} {
		s := got.Signals[i]
		if s.Phase != phase || s.Current.Change.Percent != nil {
			t.Fatalf("signal = %+v", s)
		}
		figure(t, s.Previous, 0, 10, 10)
		figure(t, s.Current, 600, 10, 30)
	}
	r.Tasks.Tasks[1] = unknown
	signalKinds(t, Calculate([]fleet.RepositoryStatistics{r}, q))

	ci := waiting(utc(30, 8, 0), utc(30, 9, 0))
	ci.StartedAt = utc(30, 7, 40)
	ci.Phases.AfterReady = 80 * time.Minute
	ci.Phases.FinalWait.CI = 20 * time.Minute
	repair := waiting(utc(29, 20, 5), utc(30, 8, 0))
	repair.StartedAt, repair.EndedAt = utc(29, 20, 0), utc(30, 9, 0)
	repair.Phases.AfterReady, repair.Phases.ConflictRepair = 740*time.Minute, 40*time.Minute
	repair.Phases.HumanWaits[0].Final = false
	repair.Phases.HumanWaits = append(repair.Phases.HumanWaits, store.HumanWait{Reason: store.WaitMerge, Start: utc(30, 8, 45), End: repair.EndedAt, Final: true})
	repair.Phases.FinalWait = &store.ReadySplit{CI: 5 * time.Minute, Merge: 15 * time.Minute}
	for _, tc := range []struct {
		task                     store.TaskRecord
		elapsed, adjusted, merge float64
	}{{ci, 80, 20, 60}, {repair, 740, 245, 15}} {
		r := repo("o/r")
		for i := 0; i < 10; i++ {
			r.Tasks.Tasks = append(r.Tasks.Tasks, earlier, tc.task)
		}
		got := Calculate([]fleet.RepositoryStatistics{r}, q)
		signalKinds(t, got, PhaseTime)
		if got.Signals[0].Phase != AfterReady {
			t.Fatal(got.Signals)
		}
		figure(t, got.Signals[0].Current, tc.adjusted*60, 10, 10)
		figure(t, got.Current.Seconds[Merge].MedianWhenElapsedPositive, 0, 10, 10)
		off := Calculate([]fleet.RepositoryStatistics{r}, Query{Now: now})
		figure(t, off.Current.Seconds[AfterReady].MedianWhenElapsedPositive, tc.elapsed*60, 10, 10)
		figure(t, off.Current.Seconds[Merge].MedianWhenElapsedPositive, tc.merge*60, 10, 10)
	}
}

func TestOutcomeSignalThresholds(t *testing.T) {
	for _, tc := range []struct {
		n, affected int
		show        bool
	}{{9, 1, false}, {10, 1, true}, {11, 1, false}, {11, 2, true}, {1001, 100, false}, {1000, 100, true}, {999, 100, true}} {
		r := repo("a")
		for i := 0; i < tc.n; i++ {
			task := merged(now, 1)
			task.CIAfterReady = []string{store.CIPassed}
			if i < tc.affected {
				task.ConflictRepair = true
				task.CIAfterReady = []string{store.CIFailed, store.CIPassed}
				task.Escalations = 2
			}
			r.Tasks.Tasks = append(r.Tasks.Tasks, task)
		}
		got := Calculate([]fleet.RepositoryStatistics{r}, Query{Now: now})
		if tc.show {
			signalKinds(t, got, Conflicts, FailedCI, Escalations)
		} else {
			signalKinds(t, got)
		}
		if tc.n == 10 {
			r.Tasks.Tasks[9].CIAfterReady = []string{store.CIPending}
			signalKinds(t, Calculate([]fleet.RepositoryStatistics{r}, Query{Now: now}), Conflicts, Escalations)
			r.Tasks.Tasks[9].Reason = store.DeliveryClosed
			signalKinds(t, Calculate([]fleet.RepositoryStatistics{r}, Query{Now: now}), Escalations)
		}
	}
}

func TestTestTimeSignal(t *testing.T) {
	for _, tc := range []struct {
		tasks, steps, partial int
		tests                 int64
		show                  bool
	}{
		{1, 9, 9, 50, false}, {9, 12, 0, 50, false}, {10, 10, 11, 40, false}, {10, 10, 10, 40, true}, {11, 11, 10, 41, true}, {10, 10, 9, 39, false},
	} {
		r := repo("a")
		for i := 0; i < max(tc.tasks, tc.partial+1); i++ {
			task := merged(now, 1)
			if i < tc.tasks {
				for j := i; j < tc.steps; j += tc.tasks {
					task.Commands = append(task.Commands, command("implementation", 100, tc.tests, false))
				}
			}
			if i > 0 && i <= tc.partial {
				task.Commands = append(task.Commands, command("fix", 100, 0, true))
			}
			r.Tasks.Tasks = append(r.Tasks.Tasks, task)
		}
		got := Calculate([]fleet.RepositoryStatistics{r}, Query{Now: now})
		if tc.show {
			signalKinds(t, got, TestTime)
			if s := got.Signals[0]; s.Current.Counted != tc.tasks || s.Steps != (Coverage{tc.steps, tc.steps + tc.partial}) {
				t.Fatal(s)
			}
		} else {
			signalKinds(t, got)
		}
	}
}

func slotRepo(name string, days, hours int, hour func(int) store.DailyHour) fleet.RepositoryStatistics {
	r := repo(name)
	for day := 0; day < days; day++ {
		d := store.DailyRecord{Day: now.AddDate(0, 0, -day).Format(store.DayLayout)}
		for i := 0; i < hours; i++ {
			h := hour(i)
			h.Hour = i
			d.Hours = append(d.Hours, h)
		}
		r.Daily.Days = append(r.Daily.Days, d)
	}
	return r
}

func TestSlotSignalThresholds(t *testing.T) {
	const hour = int64(time.Hour)
	for _, tc := range []struct {
		reason  string
		kind    SignalKind
		minutes int64
	}{{"no_tasks", NoEligibleTasks, 18}, {"blocked_by_merge", BlockedByMerges, 12}} {
		for _, offset := range []int64{-1, 0, 1} {
			for _, running := range []int64{-1, 0, 1} {
				r := slotRepo("o/r", 1, 24, func(i int) store.DailyHour {
					free := 2*tc.minutes*int64(time.Minute) + offset
					h := store.DailyHour{RunningNS: hour, WorkingNS: 2*hour - free, FreeByReason: map[string]int64{tc.reason: free}}
					if i == 0 && running < 0 {
						h.RunningNS--
					}
					return h
				})
				if running > 0 {
					r.Daily.Days = append(r.Daily.Days, store.DailyRecord{Day: "2026-12-29", Hours: []store.DailyHour{{RunningNS: 1, FreeByReason: map[string]int64{tc.reason: 2}}}})
				}
				got := Calculate([]fleet.RepositoryStatistics{r}, Query{Now: now})
				if offset >= 0 && running >= 0 {
					signalKinds(t, got, tc.kind)
					if got.Signals[0].Repository != "o/r" {
						t.Fatal(got.Signals)
					}
				} else {
					signalKinds(t, got)
				}
			}
		}
	}
	empty := slotRepo("a", 1, 24, func(int) store.DailyHour { return store.DailyHour{RunningNS: hour} })
	got := Calculate([]fleet.RepositoryStatistics{empty}, Query{Now: now})
	signalKinds(t, got)
	if got.Current.Slots.BlockedOutside.Value != nil || got.Current.Slots.FreeByReason["no_tasks"].Value != nil {
		t.Fatal("zero total has a share")
	}
}

func TestSlotSignalsByRepositoryAndSchedule(t *testing.T) {
	const hour = int64(time.Hour)
	queue := func(quiet int) func(int) store.DailyHour {
		return func(i int) store.DailyHour {
			h := store.DailyHour{RunningNS: hour}
			switch {
			case i < quiet:
				h.FreeByReason = map[string]int64{"no_tasks": hour}
			case i < quiet+3:
				h.FreeByReason = map[string]int64{"blocked_by_merge": hour}
			default:
				h.WorkingNS = hour
			}
			return h
		}
	}
	q := Query{Now: now, QuietEnd: 8 * time.Hour}
	a, b := slotRepo("a", 1, 12, queue(12)), slotRepo("b", 1, 12, queue(12))
	signalKinds(t, Calculate([]fleet.RepositoryStatistics{a, b}, Query{Now: now}))
	a = slotRepo("a", 2, 20, queue(8))
	got := Calculate([]fleet.RepositoryStatistics{a, b}, q)
	signalKinds(t, got, NoEligibleTasks, BlockedByMerges)
	for i, share := range []float64{.4, .25} {
		s := got.Signals[i]
		check(t, s.Current.Value, share)
		if s.Repository != "a" || *s.Slots.Total != []time.Duration{40 * time.Hour, 24 * time.Hour}[i] {
			t.Fatal(s)
		}
	}
	signalKinds(t, Calculate([]fleet.RepositoryStatistics{a}, Query{Now: now}), NoEligibleTasks)
	q.QuietEnd = 10 * time.Hour
	b = slotRepo("b", 1, 24, queue(10))
	got = Calculate([]fleet.RepositoryStatistics{b}, q)
	signalKinds(t, got, NoEligibleTasks)
	check(t, got.Signals[0].Current.Value, 10.0/24)
	check(t, got.Current.Slots.BlockedOutside.Value, 3.0/14)
	onlyQuiet := slotRepo("quiet", 3, 8, queue(0))
	got = Calculate([]fleet.RepositoryStatistics{onlyQuiet}, q)
	signalKinds(t, got)
	if got.Current.Slots.BlockedOutside.Value != nil {
		t.Fatal("share without time outside quiet hours")
	}
	q.QuietEnd = 8*time.Hour + 30*time.Minute
	partial := slotRepo("partial", 2, 21, queue(8))
	got = Calculate([]fleet.RepositoryStatistics{partial}, q)
	signalKinds(t, got, NoEligibleTasks, BlockedByMerges)
	check(t, got.Signals[1].Current.Value, 5.0/25)
	if !got.Signals[1].Slots.Estimated {
		t.Fatal("missing estimate")
	}
}

func reading(group string, age time.Duration, used float64) store.ProviderLimits {
	observed := now.Add(-age)
	return store.ProviderLimits{Provider: "provider", Group: group, ObservedAt: observed, Windows: []store.LimitWindow{{
		Kind: store.LimitWindowWeekly, UsedPercent: &used, DurationSeconds: store.LimitWindowWeeklySeconds, ResetsAt: ptr(observed.Add(84 * time.Hour)),
	}}}
}

func TestWeeklySignalPaceAndAge(t *testing.T) {
	for _, tc := range []struct {
		age  time.Duration
		used float64
		show bool
	}{
		{30*time.Minute - 1, 75, true}, {30 * time.Minute, 75, true}, {30*time.Minute + 1, 75, false},
		{0, 49.99, false}, {0, 50, false}, {0, 50.01, true}, {0, 100, true}, {30*time.Minute + 1, 100, false}, {-1, 75, false},
	} {
		r := repo("a")
		l := reading("g", tc.age, tc.used)
		r.Limits = []store.ProviderLimits{l}
		got := Calculate([]fleet.RepositoryStatistics{r}, Query{Now: now})
		if !tc.show {
			signalKinds(t, got)
			continue
		}
		signalKinds(t, got, WeeklyPace)
		f := got.Signals[0].Forecast
		if f == nil || f.UsedPercent != tc.used || f.ObservedAt != l.ObservedAt || f.ResetsAt != *l.Windows[0].ResetsAt || f.UsedUp() != f.LimitAt.IsZero() || !f.LimitAt.Before(f.ResetsAt) {
			t.Fatal(f)
		}
	}
}

func TestUsedUpWeeklyLimitNeedsAnActiveWindow(t *testing.T) {
	for name, reset := range map[string]*time.Time{"ended": ptr(now), "unknown reset": nil} {
		r := repo("a")
		l := reading("g", time.Minute, 100)
		l.Windows[0].ResetsAt = reset
		r.Limits = []store.ProviderLimits{l}
		if got := Calculate([]fleet.RepositoryStatistics{r}, Query{Now: now}); len(got.Signals) != 0 {
			t.Errorf("%s: signals = %+v", name, got.Signals)
		}
	}
}

func TestWeeklySignalsUseNewestGroupInSelection(t *testing.T) {
	a, b, x := repo("a"), repo("b"), repo("x")
	a.Limits = []store.ProviderLimits{reading("old", time.Minute, 75), reading("kept", time.Minute, 75), reading("short", time.Minute, 75)}
	b.Limits = []store.ProviderLimits{reading("old", 0, 10), reading("new", 0, 80), reading("short", 0, 90), reading("kept", 2*time.Minute, 20)}
	b.Limits[2].Windows[0].Kind = store.LimitWindow5h
	x.Limits = []store.ProviderLimits{reading("kept", 0, 10), reading("excluded", 0, 80)}
	x.Excluded = fleet.StatisticsTasksFailed
	all := []fleet.RepositoryStatistics{x, b, a}
	got := Calculate(all, Query{Now: now})
	signalKinds(t, got, WeeklyPace, WeeklyPace)
	if got.Signals[0].Forecast.Group != "kept" || got.Signals[1].Forecast.Group != "new" {
		t.Fatal(got.Signals)
	}
	signalKinds(t, Calculate(all, Query{Now: now, Repository: "a"}), WeeklyPace, WeeklyPace, WeeklyPace)
	signalKinds(t, Calculate(all, Query{Now: now, Repository: "b"}), WeeklyPace)
}

func TestExcludedRepositoriesCannotTriggerSignals(t *testing.T) {
	x := slotRepo("x", 1, 24, func(int) store.DailyHour {
		return store.DailyHour{RunningNS: int64(time.Hour), FreeByReason: map[string]int64{"no_tasks": int64(time.Hour)}}
	})
	x.Limits = []store.ProviderLimits{reading("g", 0, 75)}
	for i := 0; i < 10; i++ {
		x.Tasks.Tasks = append(x.Tasks.Tasks, merged(now, 8), merged(now.AddDate(0, 0, -8), 5))
	}
	x.RecordedUntil = now.Add(-48 * time.Hour)
	for _, reason := range []fleet.StatisticsExclusion{fleet.StatisticsOutdated, fleet.StatisticsTasksFailed, fleet.StatisticsNoData, fleet.StatisticsMissing, fleet.StatisticsUnreadable, fleet.StatisticsDamaged, fleet.StatisticsTooLarge, fleet.StatisticsUnsupported, ""} {
		x.Excluded = reason
		got := Calculate([]fleet.RepositoryStatistics{repo("a"), repo("b"), x}, Query{Now: now})
		if reason == "" {
			signalKinds(t, got, CostPerTask, WeeklyPace, NoEligibleTasks)
			continue
		}
		signalKinds(t, got)
		if got.Coverage != (Coverage{2, 3}) || got.SignalsAvailable {
			t.Fatal(got.Coverage)
		}
	}
}

func TestSignalsAtFractionalBoundaries(t *testing.T) {
	r := repo("o/r")
	for i := 0; i < 12; i++ {
		previous := merged(now.AddDate(0, 0, -8), 3)
		current := merged(now, 3.90)
		previous.ReviewRounds, current.ReviewRounds = 1, 2
		if i < 8 {
			previous.ReviewRounds++
		}
		if i < 2 {
			current.ReviewRounds++
		}
		r.Tasks.Tasks = append(r.Tasks.Tasks, previous, current)
	}
	signalKinds(t, Calculate([]fleet.RepositoryStatistics{r}, Query{Now: now}), CostPerTask, ReviewRounds)
}

func TestCostSignalDecimalMedians(t *testing.T) {
	for _, tc := range []struct {
		name            string
		before, current [2]float64
	}{
		{"even sample", [2]float64{.10, .50}, [2]float64{.13, .65}},
		{"fractional cent", [2]float64{.02, .02}, [2]float64{.026, .026}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := repo("o/r")
			for i := 0; i < 10; i++ {
				r.Tasks.Tasks = append(r.Tasks.Tasks, merged(now.AddDate(0, 0, -8), tc.before[i%2]), merged(now, tc.current[i%2]))
			}
			signalKinds(t, Calculate([]fleet.RepositoryStatistics{r}, Query{Now: now}), CostPerTask)
			for i := 1; i < len(r.Tasks.Tasks); i += 2 {
				cost := r.Tasks.Tasks[i].Usage.CostUSD.Total
				*cost -= 1e-9
			}
			signalKinds(t, Calculate([]fleet.RepositoryStatistics{r}, Query{Now: now}))
		})
	}
}

func TestCostSignalWithMultipleRuns(t *testing.T) {
	task := func(end time.Time, coder, reviewer float64) store.TaskRecord {
		runs := []store.RunSummary{
			{CycleID: "task", RunID: "coder", Steps: []store.Step{{CostUSD: &coder}}},
			{CycleID: "task", RunID: "reviewer", Steps: []store.Step{{CostUSD: &reviewer}}},
		}
		record := merged(end, 0)
		record.Usage = store.ReduceCycles(runs, nil, end)[0].Usage
		return record
	}
	previous := task(now.AddDate(0, 0, -8), .10, .20)
	for _, tc := range []struct {
		name            string
		coder, reviewer float64
		want            []SignalKind
	}{
		{"at threshold", .13, .26, []SignalKind{CostPerTask}},
		{"at threshold with both sums inexact", .04, .35, []SignalKind{CostPerTask}},
		{"below threshold", .13, .259999, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			current := task(now, tc.coder, tc.reviewer)
			r := repo("o/r")
			for i := 0; i < 10; i++ {
				r.Tasks.Tasks = append(r.Tasks.Tasks, previous, current)
			}
			got := Calculate([]fleet.RepositoryStatistics{r}, Query{Now: now})
			signalKinds(t, got, tc.want...)
			if *got.Previous.CostUSD.Median.Value != *previous.Usage.CostUSD.Total ||
				*got.Current.CostUSD.Median.Value != *current.Usage.CostUSD.Total {
				t.Fatal("cost signal changed the reported medians")
			}
		})
	}
}

func TestPhaseSignalNanosecondMedians(t *testing.T) {
	coding := func(end time.Time, d time.Duration) store.TaskRecord {
		task := merged(end, 1)
		task.StartedAt = end.Add(-d)
		task.Phases = &store.TaskPhases{Coding: d}
		return task
	}
	for _, tc := range []struct {
		name            string
		before, current time.Duration
	}{
		{"increase", 8143 * time.Millisecond, 308143 * time.Millisecond},
		{"factor", 600004 * time.Millisecond, 900006 * time.Millisecond},
		{"long phase", 120 * 24 * time.Hour, 180 * 24 * time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := repo("o/r")
			for i := 0; i < 10; i++ {
				r.Tasks.Tasks = append(r.Tasks.Tasks, coding(now.AddDate(0, 0, -8), tc.before), coding(now, tc.current))
			}
			signalKinds(t, Calculate([]fleet.RepositoryStatistics{r}, Query{Now: now}), PhaseTime)
			for i := 0; i < 5; i++ {
				r.Tasks.Tasks[i*2] = coding(now.AddDate(0, 0, -8), tc.before+1)
			}
			signalKinds(t, Calculate([]fleet.RepositoryStatistics{r}, Query{Now: now}))
		})
	}
}

func TestLargeReviewRoundSignal(t *testing.T) {
	if strconv.IntSize < 64 {
		t.Skip("round count needs a 64-bit int")
	}
	r := repo("o/r")
	rounds := int64(1<<53) + 3
	for i := 0; i < 12; i++ {
		previous := merged(now.AddDate(0, 0, -8), 1)
		current := merged(now, 1)
		previous.ReviewRounds = int(rounds / 12)
		if int64(i) < rounds%12 {
			previous.ReviewRounds++
		}
		current.ReviewRounds = previous.ReviewRounds
		if i < 6 {
			current.ReviewRounds++
		}
		r.Tasks.Tasks = append(r.Tasks.Tasks, previous, current)
	}
	signalKinds(t, Calculate([]fleet.RepositoryStatistics{r}, Query{Now: now}), ReviewRounds)
	r.Tasks.Tasks[1].ReviewRounds--
	signalKinds(t, Calculate([]fleet.RepositoryStatistics{r}, Query{Now: now}))
}

func TestLargeSlotSignalShares(t *testing.T) {
	for _, tc := range []struct {
		reason         string
		kind           SignalKind
		percent, total int64
	}{
		{"no_tasks", NoEligibleTasks, 30, 1<<55 + 22},
		{"blocked_by_merge", BlockedByMerges, 20, 1<<53 + 3},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			const hours = 7 * 24
			free := tc.total * tc.percent / 100
			r := slotRepo("o/r", 7, 24, func(int) store.DailyHour {
				return store.DailyHour{RunningNS: int64(time.Hour), WorkingNS: tc.total/hours - free/hours, FreeByReason: map[string]int64{tc.reason: free / hours}}
			})
			h := &r.Daily.Days[0].Hours[0]
			h.FreeByReason[tc.reason] += free % hours
			h.WorkingNS += tc.total%hours - free%hours
			signalKinds(t, Calculate([]fleet.RepositoryStatistics{r}, Query{Now: now}), tc.kind)
			h.FreeByReason[tc.reason]--
			h.WorkingNS++
			signalKinds(t, Calculate([]fleet.RepositoryStatistics{r}, Query{Now: now}))
		})
	}
}

func TestLargeTestTimeSignalShare(t *testing.T) {
	r := repo("o/r")
	for i := 0; i < 10; i++ {
		task := merged(now, 1)
		task.Commands = []store.TaskCommandStep{command("fix", 0, 0, false)}
		r.Tasks.Tasks = append(r.Tasks.Tasks, task)
	}
	step := &r.Tasks.Tasks[0].Commands[0]
	*step.DurationMS = 1<<53 + 3
	step.CommandTime.TestsMS = *step.DurationMS * 40 / 100
	signalKinds(t, Calculate([]fleet.RepositoryStatistics{r}, Query{Now: now}), TestTime)
	step.CommandTime.TestsMS--
	signalKinds(t, Calculate([]fleet.RepositoryStatistics{r}, Query{Now: now}))
}

func TestWeeklySignalAtProjectionBoundary(t *testing.T) {
	r := repo("o/r")
	r.Limits = []store.ProviderLimits{reading("g", 0, 55)}
	w := &r.Limits[0].Windows[0]
	elapsed := (7*24*time.Hour - time.Second/2) * 55 / 100
	reset := now.Add(7*24*time.Hour - elapsed)
	w.ResetsAt = &reset
	signalKinds(t, Calculate([]fleet.RepositoryStatistics{r}, Query{Now: now}))
	reset = reset.Add(time.Nanosecond)
	signalKinds(t, Calculate([]fleet.RepositoryStatistics{r}, Query{Now: now}), WeeklyPace)
}
