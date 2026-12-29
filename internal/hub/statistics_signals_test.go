package hub

import (
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/fleet"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
)

func signalSection(t *testing.T, page string) string {
	t.Helper()
	return plainText(block(t, page, `<section id="signals"`, "</section>"))
}

func costSample(name string, current, previous int) fleet.RepositoryStatistics {
	r := recorded(name)
	for i := 0; i < current; i++ {
		r.Tasks.Tasks = append(r.Tasks.Tasks, delivered(i+1, now, time.Hour, 8))
	}
	for i := 0; i < previous; i++ {
		r.Tasks.Tasks = append(r.Tasks.Tasks, delivered(current+i+1, now.AddDate(0, 0, -8), time.Hour, 5))
	}
	return r
}

func TestSignalComparisons(t *testing.T) {
	r := costSample("o/r", 12, 15)
	for i := range r.Tasks.Tasks {
		task := &r.Tasks.Tasks[i]
		n := i
		if i >= 12 {
			n -= 12
		}
		if n >= 10 {
			continue
		}
		task.ReviewRounds, task.FirstVerdict = 1, store.ReviewVerdictApprove
		if n >= 8 {
			task.ReviewRounds, task.FirstVerdict = 2, store.ReviewVerdictRequestChanges
			if i < 12 {
				task.ReviewRounds = 5
			}
		}
	}
	s := newStatisticsServer(t, Schedule{}, r)
	requireAll(t, "signals", signalSection(t, statisticsPageOf(t, s, "")), "Signals · 2 of 17 checks fired", "Median cost per task ! signal $8.00 ▲ +60% from $5.00 Signal at ≥1.3× previous median ($6.50) 12 tasks now, 15 before", "Review rounds ! signal 1.8 ▲ +50% from 1.2 Signal at +0.5 rounds (1.7) 10 reviewed tasks now, 10 before")
	r.Tasks.Tasks[0].FirstVerdict = store.ReviewVerdictRequestChanges
	s.PublishStatistics([]fleet.RepositoryStatistics{r})
	requireAll(t, "approvals", signalSection(t, statisticsPageOf(t, s, "")), "First-round approvals ! signal 70% ▼ −10 points from 80% Signal at <75% and lower than before 10 reviewed tasks now, 10 before")
	s.PublishStatistics([]fleet.RepositoryStatistics{costSample("o/r", 6, 15)})
	page := statisticsPageOf(t, s, "")
	requireAll(t, "tile", tile(t, page, "cost"), "$8.00", "+60% from $5.00", "6 tasks · 15 before")
	requireAll(t, "small sample", signalSection(t, page), "0 fired", "Not enough data to check for signals.", "Median cost per task Status ○ not enough data Value $8.00 Threshold · sample ≥1.3× previous median ($6.50) · 6 tasks now, 15 before · needs 10 in each period")
	requireNone(t, "small sample", signalSection(t, page), "No signals", "! signal")
	s.PublishStatistics([]fleet.RepositoryStatistics{costSample("o/r", 10, 0)})
	requireAll(t, "no threshold reached", signalSection(t, statisticsPageOf(t, s, "")), "No signals for this selection.")
}

func TestSignalTimesWithLowAdjustedCoverage(t *testing.T) {
	r := recorded("o/r")
	for i := 0; i < 10; i++ {
		r.Tasks.Tasks = append(r.Tasks.Tasks, withWait(delivered(i+1, now.AddDate(0, 0, -1).Add(10*time.Minute), 70*time.Minute, 1), 0, 0),
			withWait(delivered(i+11, now.AddDate(0, 0, -7), time.Hour, 1), 0, 0))
	}
	for i := 0; i < 11; i++ {
		r.Tasks.Tasks = append(r.Tasks.Tasks, delivered(i+21, now, time.Hour, 1))
	}
	s := newStatisticsServer(t, newSchedule(t, "UTC", "00:00-10:00"), r)
	page := statisticsPageOf(t, s, "")
	requireNone(t, "tile", tile(t, page, "delivery"), "adjusted")
	signals := signalSection(t, page)
	requireAll(t, "phase comparisons", signals, "Signals · 2 of 17 checks fired", "After Ready, adjusted takes longer", "Merge in last wait, adjusted takes longer")
	if strings.Count(signals, "10m = was 0m Signal at ≥1.5× previous median and +5m (5m) 10 tasks with this phase now, 10 before") != 2 {
		t.Fatal(signals)
	}
}

func signalExamples() fleet.RepositoryStatistics {
	r := costSample("o/r", 10, 0)
	for i := range r.Tasks.Tasks {
		task := &r.Tasks.Tasks[i]
		task.Commands = []store.TaskCommandStep{{StageID: "fix", DurationMS: ptr(int64(100)), CommandTime: &runner.CommandTime{TestsMS: 40}}}
		task.CIAfterReady = []string{store.CIPassed}
	}
	r.Tasks.Tasks[0].ConflictRepair = true
	r.Tasks.Tasks[0].Escalations = 2
	r.Tasks.Tasks[0].CIAfterReady = []string{store.CIFailed}
	for d := 1; d <= 2; d++ {
		day := dayRecord(now.AddDate(0, 0, -d))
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
	r.Limits = []store.ProviderLimits{{Provider: "provider", Group: "group", ObservedAt: now, Windows: []store.LimitWindow{{
		Kind: store.LimitWindowWeekly, UsedPercent: ptr(75.0), ResetsAt: ptr(now.Add(84 * time.Hour)), DurationSeconds: store.LimitWindowWeeklySeconds,
	}}}}
	return r
}

func TestSignalsShowThresholdsAndSamples(t *testing.T) {
	r := signalExamples()
	s := newStatisticsServer(t, newSchedule(t, "UTC", "00:00-08:00"), r)
	signals := signalSection(t, statisticsPageOf(t, s, ""))
	requireAll(t, "thresholds", signals, "Signals · 7 of 18 checks fired", "! 7 fired · ✓ 0 within · ○ 11 not enough data",
		"Weekly limit · provider · group ! signal 75% 100% on 2026-12-28 14:00 UTC Hits the limit 56h before reset ( 2026-12-30 22:00 UTC ) Latest reading 10:00 UTC",
		"No eligible tasks · o/r ! signal 40% 16 of 40 slot hours Signal at ≥30% of slot time · scale 0–90% Blocked", "Blocked by merges · o/r ! signal 25% 6 of 24 slot hours Signal at ≥20% of slot time outside quiet hours",
		"Conflicts ! signal 10% 1 of 10 needed a conflict repair Signal at ≥10% of deliveries · scale 0–30% 10 deliveries", "Failed CI after Ready ! signal 10% 1 of 10 failed CI after Ready",
		"Escalations ! signal 10% 1 of 10 were escalated Signal at ≥10% of finished tasks",
		"Test time ! signal 40% of coding and fix time Signal at ≥40% of coding and fix time · scale 0–100% 10 of 10 coding and fix steps in 10 tasks",
		"First-round approvals Status ○ not enough data Value no data")
	requireAll(t, "bars", block(t, statisticsPageOf(t, s, ""), `data-signal="weekly-provider-group">`, "</li>"), `class="check-fill" y="3" width="75%"`, `class="check-mark" x="50%"`)
	r.Limits[0].Windows[0].UsedPercent = ptr(100.0)
	s.PublishStatistics([]fleet.RepositoryStatistics{r})
	usedUp := signalSection(t, statisticsPageOf(t, s, ""))
	requireAll(t, "used up limit", usedUp, "Signals · 7 of 18 checks fired",
		"Weekly limit · provider · group ! signal 100% limit already reached Used up until the reset ( 2026-12-30 22:00 UTC ) Latest reading 10:00 UTC",
		"Status ! fired Value 100% Threshold · sample reaches 100% before reset · limit already reached")
	requireNone(t, "used up limit", usedUp, "Hits the limit")
	r.Name, r.Limits[0].Group = "<script>", "<img>"
	s.PublishStatistics([]fleet.RepositoryStatistics{r})
	markup := block(t, statisticsPageOf(t, s, ""), `<section id="signals"`, "</section>")
	requireNone(t, "escaped signals", markup, "<script>", "<img>")
	requireAll(t, "escaped signals", markup, "&lt;script&gt;", "&lt;img&gt;")
}
