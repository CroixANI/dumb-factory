package hub

import (
	"strconv"
	"testing"
	"time"
	_ "time/tzdata"

	"dumb-factory/internal/fleet"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
)

func measured[T int64 | float64](v T, steps int) store.Metric[T] {
	return store.Metric[T]{Total: &v, Measured: steps, Eligible: steps}
}

func usage(steps int, cost float64) store.Usage {
	return store.Usage{Steps: steps, CostUSD: measured(cost, steps), InputTokens: measured(int64(steps)*400_000, steps), OutputTokens: measured(int64(steps)*20_000, steps)}
}

func recorded(name string, tasks ...store.TaskRecord) fleet.RepositoryStatistics {
	first := now.AddDate(0, 0, -89)
	return fleet.RepositoryStatistics{
		Name:  name,
		Tasks: store.TasksFile{FirstRunAt: &first, CommandTimeStartedAt: first, ChangeSizeStartedAt: first, TestDataStartedAt: &first, PhasesStartedAt: &first, Tasks: tasks},
		Daily: store.DailyFile{WrittenAt: now, TasksWritten: true, SlotTimeStartedAt: &first},
	}
}

func delivered(issue int, end time.Time, elapsed time.Duration, cost float64) store.TaskRecord {
	number := strconv.Itoa(issue)
	return store.TaskRecord{
		CycleID: "cycle-" + number, IssueNumber: issue, Title: "[Task]: Deliver part " + number, PRURL: "https://github.com/o/r/pull/" + number,
		Status: store.TaskSucceeded, Reason: store.DeliveryMerged, StartedAt: end.Add(-elapsed), EndedAt: end, Listed: true, Usage: usage(3, cost),
	}
}

func withWait(t store.TaskRecord, coding, ci time.Duration) store.TaskRecord {
	ready := t.StartedAt.Add(coding)
	t.Phases = &store.TaskPhases{
		Coding: coding, AfterReady: t.EndedAt.Sub(ready),
		FinalWait:  &store.ReadySplit{CI: ci, Merge: t.EndedAt.Sub(ready.Add(ci))},
		HumanWaits: []store.HumanWait{{Reason: store.WaitMerge, Start: ready.Add(ci), End: t.EndedAt, Final: true}},
	}
	return t
}

func dayRecord(at time.Time, hours ...store.DailyHour) store.DailyRecord {
	return store.DailyRecord{Day: at.UTC().Format(store.DayLayout), Hours: hours}
}

func fullStatistics() []fleet.RepositoryStatistics {
	long := "Statistics page with a very long task title that has to wrap or be cut on a narrow phone screen without a horizontal scroll bar"
	busy, small := recorded("o/r"), recorded("owner-with-a-long-name/repository-with-a-very-long-name")
	for i := 0; i < 50; i++ {
		end := now.Add(-time.Duration(i) * 6 * time.Hour)
		task := delivered(i+1, end, time.Duration(2+i%9)*time.Hour, 1.5+float64(i%7))
		if i%3 == 0 {
			task.Usage.CostUSD = store.Metric[float64]{Eligible: 3}
		}
		if i%4 == 0 {
			task = withWait(task, 40*time.Minute, 5*time.Minute)
		}
		if i%5 != 0 {
			task.ReviewRounds, task.FirstVerdict = 1+i%3/2, store.ReviewVerdictApprove
			if i%3 == 2 {
				task.FirstVerdict = store.ReviewVerdictRequestChanges
			}
		}
		minutes, commandTime := int64(40*60000), &runner.CommandTime{TestsMS: 9 * 60000, ChecksMS: 60000}
		if i%6 != 0 {
			commandTime = nil
		}
		task.Commands = []store.TaskCommandStep{{StageID: "implementation", DurationMS: &minutes, CommandTime: commandTime}}
		if i%4 == 1 {
			task.ChangeSize = &store.ChangeSize{Code: store.LineCounts{Added: 300}, Tests: store.LineCounts{Added: 100}, TestData: &store.LineCounts{Added: 150, Deleted: 50}, Documentation: store.LineCounts{Deleted: 300}, Other: store.LineCounts{Added: 100}}
		}
		task.Listed = i%2 == 0
		busy.Tasks.Tasks = append(busy.Tasks.Tasks, task)
	}
	busy.Tasks.Tasks[8].Title, busy.Tasks.Tasks[8].Usage.CostUSD = long, measured(99.5, 3)
	busy.Tasks.Tasks[8].StartedAt = busy.Tasks.Tasks[8].StartedAt.Add(-48 * time.Hour)
	closed := delivered(90, now.Add(-time.Hour), time.Hour, 3)
	closed.Reason, closed.Status = store.DeliveryClosed, store.TaskFailed
	busy.Tasks.Tasks = append(busy.Tasks.Tasks, closed)
	small.Tasks.Tasks = []store.TaskRecord{delivered(7, now.Add(-20*time.Hour), 90*time.Minute, 0.4)}
	upgraded := now.AddDate(0, 0, -5)
	busy.Daily.SlotTimeStartedAt, busy.Tasks.PhasesStartedAt = &upgraded, &upgraded
	busy.Tasks.TestDataStartedAt = &upgraded
	busy.Tasks.CommandTimeStartedAt, busy.Tasks.ChangeSizeStartedAt = upgraded, upgraded
	const minute = int64(time.Minute)
	for i := 0; i < 5; i++ {
		day := dayRecord(now.AddDate(0, 0, -i))
		for hour := 0; hour < 10; hour++ {
			day.Hours = append(day.Hours, store.DailyHour{Hour: hour, RunningNS: 60 * minute, WorkingNS: 50 * minute, WaitingNS: 20 * minute, PausedNS: 5 * minute,
				FreeByReason: map[string]int64{"blocked_by_merge": 15 * minute, "no_tasks": 30 * minute}})
		}
		unpriced := usage(4, 0)
		unpriced.CostUSD = store.Metric[float64]{Eligible: 4}
		partial := usage(6, 5)
		partial.CostUSD.Measured = 4
		day.AgentUsage = []store.DailyAgentUsage{
			{Provider: "antigravity", Model: "gemini-pro", Role: "review", Usage: unpriced},
			{Provider: "claude", Model: "claude-opus", Role: "implementation", Usage: partial},
			{Provider: "claude", Model: "claude-opus", Role: "fix", Usage: usage(2, 1.25)},
		}
		points := 11.5
		day.LimitUse = []store.DailyLimitUse{
			{LimitKey: store.LimitKey{Provider: "claude", Window: store.LimitWindowWeekly}, Readings: 5, Points: &points},
			{LimitKey: store.LimitKey{Provider: "codex", Window: store.LimitWindowWeekly}, Readings: 1},
		}
		busy.Daily.Days = append(busy.Daily.Days, day)
	}
	return []fleet.RepositoryStatistics{
		busy, small,
		{Name: "o/old", Excluded: fleet.StatisticsOutdated, RecordedUntil: now.Add(-48 * time.Hour)},
		{Name: "o/new", Excluded: fleet.StatisticsNoData},
	}
}

func newStatisticsServer(t *testing.T, schedule Schedule, repositories ...fleet.RepositoryStatistics) *Server {
	t.Helper()
	s := NewServer(testHome, schedule, func(err error) { t.Errorf("warn: %v", err) })
	s.statistics.now = func() time.Time { return now }
	if repositories != nil {
		s.PublishStatistics(repositories)
	}
	return s
}

func newSchedule(t *testing.T, zone, quietHours string) Schedule {
	t.Helper()
	var schedule Schedule
	if zone != "" {
		if err := schedule.SetTimeZone(zone); err != nil {
			t.Fatal(err)
		}
	}
	if quietHours != "" {
		if err := schedule.SetQuietHours(quietHours); err != nil {
			t.Fatal(err)
		}
	}
	return schedule
}
