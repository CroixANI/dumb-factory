package stats

import (
	"encoding/json"
	"math"
	"reflect"
	"slices"
	"strconv"
	"testing"
	"time"

	"dumb-factory/internal/fleet"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
)

var now = time.Date(2026, 12, 30, 23, 30, 0, 0, time.UTC)

func repo(name string, tasks ...store.TaskRecord) fleet.RepositoryStatistics {
	first := now.AddDate(0, 0, -60)
	return fleet.RepositoryStatistics{Name: name, Tasks: store.TasksFile{FirstRunAt: &first, CommandTimeStartedAt: first, ChangeSizeStartedAt: first, TestDataStartedAt: &first, PhasesStartedAt: &first, Tasks: tasks},
		Daily: store.DailyFile{SlotTimeStartedAt: &first, TasksWritten: true, WrittenAt: now}}
}

func metric[T int64 | float64](v T, steps int) store.Metric[T] {
	return store.Metric[T]{Total: &v, Measured: steps, Eligible: steps}
}

func merged(end time.Time, cost float64) store.TaskRecord {
	return store.TaskRecord{Status: store.TaskSucceeded, Reason: store.DeliveryMerged, StartedAt: end.Add(-time.Hour), EndedAt: end,
		Usage: store.Usage{Steps: 3, CostUSD: metric(cost, 2), InputTokens: metric(int64(20), 2), OutputTokens: metric(int64(10), 2)}}
}

func check(t *testing.T, got *float64, want float64) {
	t.Helper()
	if got == nil {
		t.Fatalf("unknown, want %v", want)
	}
	if math.IsNaN(*got) || math.Abs(*got-want) > 1e-8 {
		t.Fatalf("got %v, want %v", *got, want)
	}
}

func figure(t *testing.T, f Figure, want float64, counted, total int) {
	t.Helper()
	check(t, f.Value, want)
	if f.Coverage != (Coverage{counted, total}) {
		t.Fatalf("got coverage %+v, want %d/%d", f.Coverage, counted, total)
	}
}

func TestUTCPeriods(t *testing.T) {
	for _, days := range []int{7, 30} {
		end := now.Truncate(24*time.Hour).AddDate(0, 0, 1)
		start := end.AddDate(0, 0, -days)
		previous := start.AddDate(0, 0, -days)
		zone := time.FixedZone("east", 20700)
		closed := merged(start.Add(-1), 7)
		closed.Reason = store.DeliveryClosed
		r := repo("a", merged(previous.Add(-1), 99), merged(previous, 1), closed, merged(start.In(zone), 2), merged(now, 4), merged(end, 99))
		report := Calculate([]fleet.RepositoryStatistics{r}, Query{Days: days, Now: now.In(zone), Location: zone, QuietEnd: 10 * time.Hour})
		c, b := report.Current, report.Previous
		if c.Start != start || c.End != end || b.Start != previous || b.End != start || c.Unmerged.Count != 0 || b.Unmerged.Count != 1 || *b.Unmerged.Tokens.Total != 30 {
			t.Fatalf("wrong periods or unmerged tasks: %+v %+v", c, b)
		}
		figure(t, c.CostUSD.Median, 3, 2, 2)
		figure(t, b.CostUSD.Median, 1, 1, 1)
		check(t, b.Unmerged.CostUSD.Total, 7)
		check(t, c.CostUSD.Median.Change.Percent, 200)
		check(t, c.CostUSD.P90, 4)
	}
}

func TestRepositoryCoverage(t *testing.T) {
	for _, reason := range []fleet.StatisticsExclusion{fleet.StatisticsNoData, fleet.StatisticsTasksFailed, fleet.StatisticsOutdated, fleet.StatisticsTooLarge} {
		a := repo("a", merged(now, 2), merged(now.AddDate(0, 0, -8), 1))
		b := repo("b", merged(now, 6))
		x := repo("x", merged(now, 99), merged(now.AddDate(0, 0, -9), 99))
		x.Daily.Days = []store.DailyRecord{{
			Day: "2026-12-29", Incomplete: true,
			Hours:      []store.DailyHour{{RunningNS: 1, WorkingNS: 1}},
			LimitUse:   []store.DailyLimitUse{weekly("x", 1)},
			AgentUsage: []store.DailyAgentUsage{{Provider: "excluded"}},
		}}
		x.Excluded, x.RecordedUntil, x.File = reason, now, store.TasksFileName
		repos := []fleet.RepositoryStatistics{a, b, x}
		all := Calculate(repos, Query{Now: now})
		if all.Coverage != (Coverage{2, 3}) || len(all.Repositories) != 3 || len(all.Current.Work) != 0 || len(all.Current.Limits) != 0 || all.Current.Slots.Elapsed.Total != nil {
			t.Fatal("excluded data leaked")
		}
		row := all.Repositories[2]
		if row.Name != "x" || row.Excluded != reason || row.File != store.TasksFileName || row.RecordedUntil != now || row.Current.Delivered.Count != 0 {
			t.Fatalf("excluded row = %+v", row)
		}
		figure(t, all.Current.CostUSD.Median, 4, 2, 2)
		figure(t, all.Previous.CostUSD.Median, 1, 1, 1)
		one := Calculate(repos, Query{Now: now, Repository: "a"})
		if one.Coverage != (Coverage{1, 1}) || !reflect.DeepEqual(one.Results, all.Repositories[0].Results) {
			t.Fatal("repository selection disagrees with row")
		}
		empty := Calculate(repos, Query{Now: now, Repository: "x"})
		if empty.Coverage != (Coverage{0, 1}) || empty.Current.CostUSD.Median.Value != nil || empty.Current.Slots.Working.Value != nil {
			t.Fatal("expected unknowns for empty selection")
		}
	}
}

func TestTaskCoverageAndRanking(t *testing.T) {
	r := repo("a")
	for i := 20; i > 0; i-- {
		task := merged(now, float64(i))
		task.CycleID = strconv.Itoa(100 + i)
		task.PRURL = "https://github.com/o/r/pull/" + task.CycleID
		task.Title, task.IssueNumber, task.Listed = "task", i, i == 14
		if i > 14 {
			task.Usage.CostUSD.Measured = 1
		}
		if i == 20 {
			task.Usage.CostUSD.Total = nil
		}
		r.Tasks.Tasks = append(r.Tasks.Tasks, task)
	}
	input := []fleet.RepositoryStatistics{r}
	before, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	p := Calculate(input, Query{Now: now}).Current
	after, err := json.Marshal(input)
	if err != nil || !slices.Equal(before, after) {
		t.Fatal("changed input")
	}
	figure(t, p.CostUSD.Median, 7.5, 14, 20)
	check(t, p.CostUSD.P90, 13)
	check(t, p.Delivered.CostUSD.Total, 105)
	figure(t, p.Tokens.Median, 30, 20, 20)
	if *p.Delivered.Tokens.Total != 600 || len(p.MostExpensive) != 5 || len(p.Slowest) != 5 {
		t.Fatal("unexpected totals or list sizes")
	}
	first := p.MostExpensive[0]
	if first.Repository != "a" || first.CycleID != "114" || !first.Listed || first.PRURL != r.Tasks.Tasks[6].PRURL || first.IssueNumber != 14 || first.Title != "task" || p.MostExpensive[1].Listed {
		t.Fatalf("link data = %+v", first)
	}
	for i := 0; i < 5; i++ {
		if p.Slowest[i].IssueNumber != i+1 || p.MostExpensive[i].IssueNumber != 14-i {
			t.Fatal("wrong ordering")
		}
	}
	tie := merged(now, 1)
	for _, list := range [][]fleet.RepositoryStatistics{{repo("b", tie), repo("a", tie)}, {repo("a", tie), repo("b", tie)}} {
		c := Calculate(list, Query{Now: now}).Current
		if c.MostExpensive[0].Repository != "a" || c.Slowest[0].Repository != "a" {
			t.Fatal("unstable tie")
		}
	}
}

func partly(end time.Time, cost float64) store.TaskRecord {
	task := merged(end, cost)
	task.Usage.CostUSD = store.Metric[float64]{Total: &cost, Measured: 2, Eligible: 3}
	return task
}

func unpriced(end time.Time) store.TaskRecord {
	task := merged(end, 0)
	task.Usage.CostUSD = store.Metric[float64]{Eligible: 3}
	return task
}

func TestPartialCost(t *testing.T) {
	closed := partly(now, 9)
	closed.Reason, closed.Status = store.DeliveryClosed, store.TaskFailed
	p := Calculate([]fleet.RepositoryStatistics{repo("a", partly(now, 0), partly(now, 2), partly(now, 5), unpriced(now), closed)}, Query{Now: now}).Current
	figure(t, p.PartialCostUSD, 2, 3, 4)
	check(t, p.Delivered.PartialCostUSD.Total, 7)
	check(t, p.Unmerged.PartialCostUSD.Total, 9)
	if p.Delivered.PartialCostUSD.Measured != 3 || p.Delivered.PartialCostUSD.Eligible != 4 {
		t.Fatalf("partial sum coverage = %+v", p.Delivered.PartialCostUSD)
	}
	if p.CostUSD.Median.Value != nil || p.CostUSD.P90 != nil || p.CostUSD.Median.Coverage != (Coverage{0, 4}) || p.Delivered.CostUSD.Total != nil || len(p.MostExpensive) != 0 {
		t.Fatal("a partial cost counts as complete")
	}
	figure(t, p.Tokens.Median, 30, 4, 4)
}

func TestPartialCostBesideCompleteCost(t *testing.T) {
	p := Calculate([]fleet.RepositoryStatistics{repo("a", merged(now, 4), merged(now, 6), partly(now, 100), unpriced(now))}, Query{Now: now}).Current
	figure(t, p.CostUSD.Median, 5, 2, 4)
	check(t, p.CostUSD.P90, 6)
	check(t, p.Delivered.CostUSD.Total, 10)
	figure(t, p.PartialCostUSD, 100, 1, 4)
	if len(p.MostExpensive) != 2 || *p.MostExpensive[0].CostUSD != 6 {
		t.Fatalf("most expensive = %+v", p.MostExpensive)
	}
}

func TestNoReportedCost(t *testing.T) {
	p := Calculate([]fleet.RepositoryStatistics{repo("a", unpriced(now))}, Query{Now: now}).Current
	if p.CostUSD.Median.Value != nil || p.PartialCostUSD.Value != nil || p.PartialCostUSD.Coverage != (Coverage{0, 1}) || p.Delivered.PartialCostUSD.Total != nil {
		t.Fatalf("cost without a report = %+v %+v", p.PartialCostUSD, p.Delivered.PartialCostUSD)
	}
}

func TestPartialCostGivesNoChangeOrSignal(t *testing.T) {
	for _, tc := range []struct {
		name            string
		before, current func(time.Time, float64) store.TaskRecord
	}{
		{"partial now", merged, partly},
		{"partial before", partly, merged},
		{"partial in both", partly, partly},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := repo("a")
			for i := 0; i < MinSignalTasks; i++ {
				r.Tasks.Tasks = append(r.Tasks.Tasks, tc.before(now.AddDate(0, 0, -8), 1), tc.current(now, 10))
			}
			report := Calculate([]fleet.RepositoryStatistics{r}, Query{Now: now})
			if report.Current.CostUSD.Median.Change != nil || report.Current.PartialCostUSD.Change != nil {
				t.Fatal("compared a partial cost")
			}
			signalKinds(t, report)
			at := slices.IndexFunc(report.Checks, func(s Signal) bool { return s.Kind == CostPerTask })
			if at < 0 || report.Checks[at].State != SignalInsufficient {
				t.Fatalf("checks = %+v", report.Checks)
			}
		})
	}
}

func TestReviewFigures(t *testing.T) {
	r := repo("a", merged(now, 1))
	for _, rounds := range []int{2, 5} {
		for i := 0; i < 10; i++ {
			task := merged(now, 1)
			if rounds == 2 {
				task = merged(now.AddDate(0, 0, -8), 1)
			}
			task.ReviewRounds, task.FirstVerdict = 1, store.ReviewVerdictApprove
			if i >= 8 {
				task.ReviewRounds, task.FirstVerdict = rounds, store.ReviewVerdictRequestChanges
			}
			r.Tasks.Tasks = append(r.Tasks.Tasks, task)
		}
	}
	report := Calculate([]fleet.RepositoryStatistics{r}, Query{Now: now})
	figure(t, report.Previous.FirstApproval, .8, 10, 10)
	figure(t, report.Current.FirstApproval, .8, 10, 10)
	check(t, report.Current.FirstApproval.Change.Points, 0)
	figure(t, report.Previous.ReviewRounds, 1.2, 10, 10)
	figure(t, report.Current.ReviewRounds, 1.8, 10, 10)
	check(t, report.Current.ReviewRounds.Change.Percent, 50)
}

func TestLogicalRounds(t *testing.T) {
	review := store.StepAttempt{StageID: "review", Round: 1}
	groups := store.GroupReviewRounds(store.CycleOutcome{Attempts: []store.RunAttempt{
		{RunID: "first", Steps: []store.StepAttempt{review, review}},
		{RunID: "again", Kind: store.KindResume, Steps: []store.StepAttempt{review}},
	}})
	resumed := merged(now, 5)
	resumed.ReviewRounds, resumed.FirstVerdict = groups.Total, groups.FirstVerdict
	recorded := merged(now, 1)
	recorded.ReviewRounds, recorded.FirstVerdict = 2, store.ReviewVerdictRequestChanges
	unrecognized := merged(now, 1)
	unrecognized.ReviewRounds, unrecognized.FirstVerdict = 1, "other"
	p := Calculate([]fleet.RepositoryStatistics{repo("a", resumed, recorded, unrecognized, merged(now, 3))}, Query{Now: now}).Current
	figure(t, p.ReviewRounds, 4.0/3, 3, 3)
	figure(t, p.FirstApproval, 0, 1, 3)
	figure(t, p.CostUSD.Median, 2, 4, 4)
}

func command(stage string, minutes, tests int64, partial bool) store.TaskCommandStep {
	return store.TaskCommandStep{StageID: stage, DurationMS: ptr(minutes * 60000), CommandTime: &runner.CommandTime{TestsMS: tests * 60000, Partial: partial}}
}

func TestChangesAndCommands(t *testing.T) {
	a, b := merged(now, 1), merged(now, 2)
	b.ChangeSize = &store.ChangeSize{Tests: store.LineCounts{Added: 10000}}
	a.ChangeSize = &store.ChangeSize{Code: store.LineCounts{Added: 200, Deleted: 100}, Tests: store.LineCounts{Added: 100}, TestData: &store.LineCounts{Added: 150, Deleted: 50}, Documentation: store.LineCounts{Deleted: 300}, Other: store.LineCounts{Added: 100}}
	a.Commands = []store.TaskCommandStep{command("implementation", 60, 30, false), command("fix", 100, 60, true), command("review", 30, 30, false)}
	b.Commands = []store.TaskCommandStep{command("fix", 40, 0, false), command(store.StageIDConflictRepair, 40, 40, false)}
	p := Calculate([]fleet.RepositoryStatistics{repo("a", a, b)}, Query{Now: now}).Current
	figure(t, p.TestTime, .3, 2, 3)
	if p.TestTasks != (Coverage{2, 2}) {
		t.Fatal(p.TestTasks)
	}
	figure(t, p.Changes.Code, .3, 1, 2)
	figure(t, p.Changes.Tests, .1, 1, 2)
	figure(t, p.Changes.TestData, .2, 1, 2)
	figure(t, p.Changes.Documentation, .3, 1, 2)
	figure(t, p.Changes.Other, .1, 1, 2)
	a.ChangeSize.TestData = &store.LineCounts{}
	p = Calculate([]fleet.RepositoryStatistics{repo("a", a, b)}, Query{Now: now}).Current
	figure(t, p.Changes.TestData, 0, 1, 2)
	b.ChangeSize = nil
	b.Commands = append(b.Commands, store.TaskCommandStep{StageID: "implementation"})
	p = Calculate([]fleet.RepositoryStatistics{repo("a", b)}, Query{Now: now}).Current
	figure(t, p.TestTime, 0, 1, 2)
	if p.Changes.Code.Value != nil {
		t.Fatal("missing change size counted as zero")
	}
}

func TestOutcomeSamples(t *testing.T) {
	a, b, c, d := merged(now, 4), merged(now, 5), merged(now, 6), merged(now, 7)
	a.ConflictRepair = true
	a.CIAfterReady = []string{store.CIPending, store.CIFailed, store.CIPassed}
	b.CIAfterReady = []string{store.CIPassed}
	b.Escalations = 2
	c.CIAfterReady = []string{store.CIPending}
	d.Reason, d.Status, d.Escalations = store.DeliveryClosed, store.TaskFailed, 1
	p := Calculate([]fleet.RepositoryStatistics{repo("a", a, b, c, d)}, Query{Now: now}).Current
	figure(t, p.Conflicts, 1.0/3, 3, 3)
	figure(t, p.FailedCI, .5, 2, 3)
	figure(t, p.Escalations, .5, 4, 4)
	check(t, p.CostUSD.Median.Value, 5)
	check(t, p.Unmerged.CostUSD.Total, 7)
}

func TestNearestRank(t *testing.T) {
	d := distribution([]float64{10, 7, 9, 8, 2, 3, 1, 6, 5, 4}, 10)
	figure(t, d.Median, 5.5, 10, 10)
	check(t, d.P90, 9)
}
