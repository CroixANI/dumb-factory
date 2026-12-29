package hub

import (
	"context"
	"fmt"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"dumb-factory/internal/fleet"
	"dumb-factory/internal/store"
)

func recordStatisticsDelivery(t *testing.T, st *store.Store, repo string, issue int, start time.Time, duration time.Duration, cost float64) {
	t.Helper()

	recovery, err := st.Recover(start)
	if err != nil {
		t.Fatal(err)
	}
	var elapsed atomic.Int64
	writer, err := store.NewWriter(st, recovery, store.WriterOptions{
		Repository: repo, Continuous: true, Slots: 1, HeartbeatInterval: time.Minute,
		Now:  func() time.Time { return start.Add(time.Duration(elapsed.Load())) },
		Warn: func(err error) { t.Error(err) },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := writer.Close(context.Background()); err != nil {
			t.Error(err)
		}
	}()
	run, err := writer.Begin(store.RunSummary{Repository: repo, Kind: store.KindIssue, IssueNumber: issue, Slot: 1, Stage: store.StageCoding})
	if err != nil {
		t.Fatal(err)
	}
	elapsed.Add(int64(time.Minute))
	ready := writer.Now()
	run.PRURL = fmt.Sprintf("https://github.com/%s/pull/%d", repo, issue)
	run.Stage = store.StageWaitingMerge
	run.Steps = []store.Step{{StageID: "implementation", Role: "coding", Provider: "claude", StartedAt: &start, FinishedAt: &ready, CostUSD: &cost}}
	run.ChangeSizes = []store.ChangeSize{{HeadSHA: "abc", Tests: store.LineCounts{Added: 3}, TestData: &store.LineCounts{Deleted: 1}}}
	run.Phases = &store.RunPhases{Events: []store.PhaseEvent{{Kind: store.ReadyConfirmed, Time: ready, HeadSHA: "abc"}}}
	if !writer.Update(run, nil) {
		t.Fatal("Ready update refused")
	}
	elapsed.Add(int64(time.Minute))
	run.CIObservations = []store.CIObservation{{Time: writer.Now(), HeadSHA: "abc", Conclusion: store.CIPassed}}
	for writer.Now().Before(start.Add(duration)) {
		if !writer.Update(run, nil) {
			t.Fatal("waiting update refused")
		}
		elapsed.Add(int64(time.Minute))
	}
	merged := writer.Now()
	run.Status, run.Stage, run.Summary, run.FinishedAt = store.StatusSucceeded, store.StageCompleted, store.SummaryMerged, &merged
	run.Delivery = &store.DeliveryEvidence{Kind: store.DeliveryMerged, At: merged, PRURL: run.PRURL, HeadSHA: "abc"}
	if !writer.Update(run, nil) {
		t.Fatal("merge update refused")
	}
}

func TestStatisticsFromTwoFactories(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{}
	read := func(path string) string {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	for i, name := range []string{"alpha", "beta"} {
		st, err := store.Open(root, "o", name)
		if err != nil {
			t.Fatal(err)
		}
		recordStatisticsDelivery(t, st, "o/"+name, 1, now.AddDate(0, 0, -8), 8*time.Minute, 1)
		recordStatisticsDelivery(t, st, "o/"+name, 2, now.AddDate(0, 0, -1), 6*time.Minute, float64(2+2*i))
		for _, path := range []string{st.DailyPath(), st.TasksPath(), st.StatePath()} {
			files[path] = read(path)
		}
	}
	for _, tc := range []struct{ quiet, current, previous, wait, previousWait string }{
		{"10:03-10:04", "5m", "7m", "3m", "5m"},
		{"10:04-10:06", "4m", "6m", "2m", "4m"},
	} {
		t.Run(tc.quiet, func(t *testing.T) {
			repos, err := fleet.NewStatisticsReader(root, fleet.Options{}).Scan()
			if err != nil {
				t.Fatal(err)
			}
			s := newStatisticsServer(t, newSchedule(t, "UTC", tc.quiet), repos...)
			page := statisticsPageOf(t, s, "")
			requireAll(t, "test data", tableRow(t, page, "changes", "test-data"), "Test data", "25% 2 tasks", "from 25%")
			requireAll(t, "delivered", tableRow(t, page, "outcomes", "delivered"), "Tasks 2 ", "Reported cost $6.00 2 tasks")
			requireAll(t, "cost", tile(t, page, "cost"), "Cost per task $3.00")
			requireAll(t, "delivery", tile(t, page, "delivery"), "Delivery time 6m", "adjusted "+tc.current, "from "+tc.previous+" in 2 tasks")
			requireAll(t, "human wait", tableRow(t, page, "phases", "human_wait"), "Median per task 4m", "Adjusted median "+tc.wait, "from "+tc.previousWait+" in 2 tasks")
			requireAll(t, "agent work", tableRow(t, page, "work", "0"), "Steps 2 ", "Reported cost $6.00 2 steps")
			requireAll(t, "working", tile(t, page, "working"), "17%")
			requireAll(t, "waiting", tableRow(t, page, "slots", "waiting"), "83%", "10m of slot time")
			requireAll(t, "alpha", tableRow(t, page, "repositories", "o/alpha"), "Delivered tasks 1 ", "Cost per task $2.00")
			requireAll(t, "beta", tableRow(t, page, "repositories", "o/beta"), "Delivered tasks 1 ", "Cost per task $4.00")
			requireAll(t, "signals", signalSection(t, page), "Not enough data to check for signals.")
			for path, before := range files {
				if read(path) != before {
					t.Errorf("%s changed", path)
				}
			}
		})
	}
}
