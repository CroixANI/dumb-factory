package hub

import (
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/fleet"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
)

func signalSection(t *testing.T, page string) string {
	t.Helper()
	return plainText(block(t, page, `<section id="signals" aria-labelledby="signals-title">`, "</section>"))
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
	requireAll(t, "signals", signalSection(t, statisticsPageOf(t, s, "")), "Signals (2)", "Median cost per task $8.00 12 tasks ▲ +60% from $5.00 in 15 tasks", "Average review rounds 1.8 10 reviewed tasks ▲ +50% from 1.2 in 10 reviewed tasks")
	r.Tasks.Tasks[0].FirstVerdict = store.ReviewVerdictRequestChanges
	s.PublishStatistics([]fleet.RepositoryStatistics{r})
	requireAll(t, "approvals", signalSection(t, statisticsPageOf(t, s, "")), "First-round approvals 70% 10 reviewed tasks ▼ −10 percentage points from 80% in 10 reviewed tasks")
	s.PublishStatistics([]fleet.RepositoryStatistics{costSample("o/r", 6, 15)})
	page := statisticsPageOf(t, s, "")
	requireAll(t, "tile", tile(t, page, "cost"), "$8.00", "6 tasks", "+60% from $5.00 in 15 tasks")
	requireAll(t, "small sample", signalSection(t, page), "Not enough data to check for signals.")
	requireNone(t, "small sample", signalSection(t, page), "No signals", "$8.00")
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
	requireAll(t, "phase comparisons", signals, "Signals (2)", "After Ready · adjusted median", "Merge in the last wait · adjusted median")
	if strings.Count(signals, "10m 10 tasks was 0m in 10 tasks") != 2 || strings.Contains(signals, "%") {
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
	requireAll(t, "thresholds", signals, "Signals (7)",
		"Weekly limit · provider · group 75% used at 10:00 UTC Projected to reach 100% at 2026-12-28 14:00 UTC", "56 hours before the reset at 2026-12-30 22:00 UTC",
		"No eligible tasks · o/r 40% 16 of 40 slot hours Threshold 30%", "Blocked by merges · o/r · outside quiet hours 25% 6 of 24 slot hours Threshold 20%",
		"Conflicts 10% 10 tasks Threshold 10%", "Failed CI after Ready 10% 10 tasks Threshold 10%", "Escalations 10% 10 tasks Threshold 10%",
		"Test time 40% 10 of 10 coding and fix steps in 10 tasks Threshold 40%")
	r.Name, r.Limits[0].Group = "<script>", "<img>"
	s.PublishStatistics([]fleet.RepositoryStatistics{r})
	markup := block(t, statisticsPageOf(t, s, ""), `<section id="signals"`, "</section>")
	requireNone(t, "escaped signals", markup, "<script>", "<img>")
	requireAll(t, "escaped signals", markup, "&lt;script&gt;", "&lt;img&gt;")
}

func TestOverviewSignalCountTracksDefaultSelectionOnly(t *testing.T) {
	s := newStatisticsServer(t, Schedule{})
	first, second := activeRepository("o/a"), activeRepository("o/b")
	second.State = fleet.StateStopped
	first.NeedsAttention = true
	snap := snapshot(first, second)
	snap.Summary.NeedsAttention = 1
	s.Publish(snap)
	before := readStatus(t, s)
	check := func(want string, version uint64) {
		t.Helper()
		st := readStatus(t, s)
		if st.Version != version {
			t.Errorf("version %d, want %d", st.Version, version)
		}
		st.Version = before.Version
		if !reflect.DeepEqual(st, before) {
			t.Fatalf("overview changed: %+v", st)
		}
		page := request(s, http.MethodGet, "/").Body.String()
		requireAll(t, "overview", page, `data-version="`+strconv.FormatUint(version, 10)+`"`, `data-filter="attention" aria-pressed="false">Needs attention <span class="mono">1</span>`, `data-repository="o/a" data-filters="all active attention"`, `data-repository="o/b" data-filters="all stopped"`)
		if got := plainText(block(t, page, `id="statistics-link" href="statistics">`, "</a>")); got != want+" →" {
			t.Errorf("link = %q, want %q", got, want)
		}
	}
	check("Statistics", 1)
	s.PublishStatistics([]fleet.RepositoryStatistics{recorded("o/a"), {Name: "o/b", Excluded: fleet.StatisticsNoData}})
	check("Statistics", 1)
	a, b := costSample("o/a", 6, 7), costSample("o/b", 6, 8)
	a.Tasks.Tasks[0].ConflictRepair = true
	b.Tasks.Tasks[0].ConflictRepair = true
	s.PublishStatistics([]fleet.RepositoryStatistics{a, b})
	check("Statistics · 2 signals", 2)
	for query, want := range map[string]string{"": "Signals (2)", "?days=7": "Signals (2)", "?days=30": "No signals", "?repository=o/a": "Not enough data", "?repository=o/b": "Not enough data"} {
		requireAll(t, query, signalSection(t, statisticsPageOf(t, s, query)), want)
	}
	check("Statistics · 2 signals", 2)
	s.Publish(snap)
	check("Statistics · 2 signals", 2)
	b.Tasks.Tasks[0].ConflictRepair = false
	s.PublishStatistics([]fleet.RepositoryStatistics{a, b})
	check("Statistics · 1 signal", 3)
	s.PublishStatistics([]fleet.RepositoryStatistics{costSample("o/a", 10, 0)})
	check("Statistics · 0 signals", 4)
	s.PublishStatistics(nil)
	check("Statistics", 5)
}

func TestOverviewDoesNotWaitForSignalCalculation(t *testing.T) {
	s := newStatisticsServer(t, Schedule{})
	started, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	s.statistics.now = func() time.Time { close(started); <-release; return now }
	go func() {
		defer close(done)
		s.PublishStatistics([]fleet.RepositoryStatistics{costSample("o/a", 12, 15)})
	}()
	<-started
	s.Publish(snapshot(activeRepository("o/a")))
	requireAll(t, "before", request(s, http.MethodGet, "/").Body.String(), `href="statistics">Statistics<span`)
	close(release)
	<-done
	requireAll(t, "after", request(s, http.MethodGet, "/").Body.String(), `href="statistics">Statistics · 1 signal`)
}
