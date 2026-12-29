package stats

import (
	"testing"
	"time"

	"dumb-factory/internal/fleet"
	"dumb-factory/internal/store"
)

func comparisonRepo() fleet.RepositoryStatistics {
	r := repo("a")
	for _, day := range []int{20, 29} {
		a := waiting(utc(day, 2, 0), utc(day, 3, 0))
		a.Usage.CostUSD = metric(float64(day-20), 2)
		a.ReviewRounds, a.FirstVerdict = 1, store.ReviewVerdictApprove
		a.ChangeSize = &store.ChangeSize{TestData: &store.LineCounts{}, Code: store.LineCounts{Added: 1}}
		a.Commands = []store.TaskCommandStep{command("implementation", 60, 10, false)}
		r.Tasks.Tasks = append(r.Tasks.Tasks, a)
		r.Daily.Days = append(r.Daily.Days, store.DailyRecord{Day: a.EndedAt.Format(store.DayLayout),
			Hours: []store.DailyHour{{Hour: 2, RunningNS: 100, WorkingNS: int64(day), WaitingNS: int64(100 - day)}}})
	}
	return r
}

func TestComparisonUnits(t *testing.T) {
	r := comparisonRepo()
	report := Calculate([]fleet.RepositoryStatistics{r}, Query{Now: now})
	f := report.Current.CostUSD.Median
	check(t, report.Previous.CostUSD.Median.Value, 0)
	check(t, f.Value, 9)
	if f.Change == nil || f.Change.Percent != nil || f.Change.Points != nil {
		t.Fatal("expected comparison without a percentage")
	}
	check(t, report.Current.Slots.Working.Change.Points, 9)
	check(t, report.Current.Slots.Waiting.Change.Points, -9)
	if report.Current.Slots.Working.Change.Percent != nil || report.Previous.Slots.Working.Change != nil {
		t.Fatal("unexpected percentage or previous change")
	}
	r.Tasks.Tasks[1].Usage.CostUSD.Measured = 1
	report = Calculate([]fleet.RepositoryStatistics{r}, Query{Now: now})
	if report.Current.CostUSD.Median.Change != nil {
		t.Fatal("compared unknown cost")
	}
}

func TestRecordingStarts(t *testing.T) {
	q := Query{Now: now, QuietEnd: 10 * time.Hour}
	late := now.AddDate(0, 0, -5)
	idle := func(r *fleet.RepositoryStatistics) {
		start := utc(20, 2, 0)
		r.Tasks = store.TasksFile{CommandTimeStartedAt: start, ChangeSizeStartedAt: start, TestDataStartedAt: &start, PhasesStartedAt: &start}
		r.Daily.SlotTimeStartedAt = &start
		r.Daily.Days = []store.DailyRecord{{Day: "2026-12-20", Hours: []store.DailyHour{
			{Hour: 2, RunningNS: 100, FreeByReason: map[string]int64{"no_tasks": 100}},
		}}}
	}
	for _, tc := range []struct {
		name   string
		change func(*fleet.RepositoryStatistics)
		want   recording
	}{
		{"all", func(*fleet.RepositoryStatistics) {}, recording{true, true, true, true}},
		{"upgraded before previous period", func(r *fleet.RepositoryStatistics) {
			start := utc(10, 0, 0)
			r.Daily.SlotTimeStartedAt = &start
			r.Tasks.CommandTimeStartedAt = start
			r.Tasks.TestDataStartedAt = &start
			r.Tasks.PhasesStartedAt = &start
		}, recording{true, true, true, true}},
		{"slots", func(r *fleet.RepositoryStatistics) { r.Daily.SlotTimeStartedAt = &late }, recording{false, true, true, true}},
		{"commands", func(r *fleet.RepositoryStatistics) { r.Tasks.CommandTimeStartedAt = late }, recording{true, false, true, true}},
		{"legacy sizes", func(r *fleet.RepositoryStatistics) { r.Tasks.TestDataStartedAt = nil }, recording{true, true, false, true}},
		{"changes", func(r *fleet.RepositoryStatistics) { r.Tasks.TestDataStartedAt = &late }, recording{true, true, false, true}},
		{"phases", func(r *fleet.RepositoryStatistics) { r.Tasks.PhasesStartedAt = &late }, recording{true, true, true, false}},
		{"previous incomplete", func(r *fleet.RepositoryStatistics) { r.Daily.Days[0].Incomplete = true }, recording{}},
		{"current incomplete", func(r *fleet.RepositoryStatistics) { r.Daily.Days[1].Incomplete = true }, recording{}},
		{"no runs", idle, recording{true, true, true, true}},
		{"first run in current period", func(r *fleet.RepositoryStatistics) {
			idle(r)
			r.Tasks.FirstRunAt = ptr(utc(29, 2, 0))
		}, recording{true, true, true, true}},
		{"previous work only in daily records", func(r *fleet.RepositoryStatistics) {
			idle(r)
			r.Tasks.FirstRunAt = ptr(utc(16, 2, 0))
			r.Tasks.PhasesStartedAt = &late
			r.Daily.Days[0].Hours[0] = store.DailyHour{Hour: 2, RunningNS: 100, WorkingNS: 100}
		}, recording{}},
		{"no runs with previous incomplete day", func(r *fleet.RepositoryStatistics) {
			idle(r)
			r.Daily.Days[0].Incomplete = true
		}, recording{}},
		{"no runs with current incomplete day", func(r *fleet.RepositoryStatistics) {
			idle(r)
			r.Daily.Days = append(r.Daily.Days, store.DailyRecord{Day: "2026-12-29", Incomplete: true})
		}, recording{}},
		{"missing", func(r *fleet.RepositoryStatistics) {
			r.Daily.SlotTimeStartedAt = nil
			r.Tasks.PhasesStartedAt = nil
			r.Tasks.TestDataStartedAt = nil
			r.Tasks.CommandTimeStartedAt = time.Time{}
		}, recording{}},
		{"first run", func(r *fleet.RepositoryStatistics) {
			start := r.Tasks.Tasks[0].StartedAt
			r.Tasks.FirstRunAt = &start
			r.Daily.SlotTimeStartedAt = &start
			r.Tasks.PhasesStartedAt = &start
			r.Tasks.TestDataStartedAt = &start
			r.Tasks.CommandTimeStartedAt = start
		}, recording{true, true, true, true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := comparisonRepo()
			r.Name = "upgraded"
			tc.change(&r)
			report := Calculate([]fleet.RepositoryStatistics{comparisonRepo(), r}, q)
			p := report.Current
			if p.CostUSD.Median.Change == nil || p.Tokens.Median.Change == nil || p.Seconds[Delivery].Elapsed.Median.Change == nil || p.ReviewRounds.Change == nil || p.FirstApproval.Change == nil {
				t.Fatal("lost comparisons from existing run records")
			}
			if report.Repositories[0].Current.Slots.Working.Change == nil {
				t.Fatal("another repository affected the row")
			}
			got := recording{p.Slots.Working.Change != nil, p.TestTime.Change != nil, p.Changes.Code.Change != nil, p.Seconds[Delivery].Adjusted.Median.Change != nil}
			if (p.Changes.TestData.Change != nil) != tc.want.changes {
				t.Fatal("wrong test data comparison")
			}
			if got != tc.want {
				t.Fatalf("comparisons = %+v, want %+v", got, tc.want)
			}
			for _, phase := range []Phase{Coding, Review, Fix, ConflictRepair} {
				if p.Seconds[phase].Elapsed.Median.Change == nil {
					t.Fatalf("lost comparison for %s", phase)
				}
			}
			for _, phase := range []Phase{AfterReady, LimitPause, CI, Merge, HumanWait, Other} {
				if (p.Seconds[phase].Elapsed.Median.Change != nil) != tc.want.phases {
					t.Fatalf("wrong comparison for %s", phase)
				}
			}
		})
	}
}

func TestInactiveRepositoryDoesNotBlockComparison(t *testing.T) {
	r := repo("new", merged(now, 4))
	r.Tasks.FirstRunAt = &now
	r.Daily.SlotTimeStartedAt = nil
	r.Tasks.PhasesStartedAt = nil
	r.Tasks.TestDataStartedAt = &now
	r.Tasks.CommandTimeStartedAt = now
	p := Calculate([]fleet.RepositoryStatistics{comparisonRepo(), r}, Query{Now: now}).Current
	if p.Slots.Working.Change == nil || p.TestTime.Change == nil || p.Changes.Code.Change == nil || p.Seconds[CI].Elapsed.Median.Change == nil {
		t.Fatal("new repository blocked comparison")
	}
}

func TestAdjustedPositiveSamples(t *testing.T) {
	r := repo("a")
	for i := 0; i < 10; i++ {
		r.Tasks.Tasks = append(r.Tasks.Tasks, waiting(utc(23, 9, 0), utc(23, 10, 0)), waiting(utc(30, 9, 0), utc(30, 10, 10)))
	}
	r.Tasks.Tasks = append(r.Tasks.Tasks, waiting(utc(30, 10, 0), utc(30, 10, 0)))
	got := Calculate([]fleet.RepositoryStatistics{r}, Query{Now: now, QuietEnd: 10 * time.Hour})
	figure(t, got.Previous.Seconds[Merge].MedianWhenElapsedPositive, 0, 10, 10)
	figure(t, got.Current.Seconds[Merge].MedianWhenElapsedPositive, 600, 10, 11)
	if change := got.Current.Seconds[Merge].MedianWhenElapsedPositive.Change; change == nil || change.Percent != nil {
		t.Fatal("expected comparison against zero")
	}
}
