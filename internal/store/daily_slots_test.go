package store

import (
	"fmt"
	"os"
	"reflect"
	"testing"
	"time"
)

func startSlotClock(t *testing.T, s *Store, start time.Time, slots int, continuous bool) (*Writer, *fakeClock, *fakeTicker) {
	t.Helper()
	clock := &fakeClock{now: start}
	ticker := &fakeTicker{c: make(chan time.Time)}
	rec, err := s.Recover(start)
	if err != nil {
		t.Fatal(err)
	}
	w, err := NewWriter(s, rec, WriterOptions{
		Continuous: continuous, Slots: slots, Now: clock.Now,
		NewTicker: func(time.Duration) Ticker { return ticker },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeWriter(t, w) })
	waitFor(t, w, "initial heartbeat", func(*Snapshot) bool {
		state, err := s.ReadState()
		return err == nil && state.StartedAt.Equal(start) && state.HeartbeatAt.Equal(start)
	})
	return w, clock, ticker
}

func beginTimedRun(t *testing.T, w *Writer, slot int, kind string) RunSummary {
	t.Helper()
	run, err := w.Begin(RunSummary{Slot: slot, Kind: kind, Stage: StageCoding})
	if err != nil {
		t.Fatal(err)
	}
	return run
}

func updateTimedRun(t *testing.T, w *Writer, run RunSummary) {
	t.Helper()
	if !w.Update(run, nil) {
		t.Fatal("run update was refused")
	}
}

func slotHeartbeat(t *testing.T, w *Writer, ticker *fakeTicker, at time.Time) FactoryState {
	t.Helper()
	ticker.tick(t, at)
	var state FactoryState
	waitFor(t, w, "written heartbeat", func(*Snapshot) bool {
		var err error
		state, err = w.st.ReadState()
		return err == nil && state.HeartbeatAt.Equal(at)
	})
	return state
}

func requireSlotHours(t *testing.T, f DailyFile, day time.Time, want ...DailyHour) {
	t.Helper()
	for _, record := range f.Days {
		if record.Day == day.UTC().Format(DayLayout) {
			if !reflect.DeepEqual(record.Hours, want) {
				t.Fatalf("hours on %s = %+v, want %+v", record.Day, record.Hours, want)
			}
			return
		}
	}
	t.Fatalf("no record on %s", day.Format(DayLayout))
}

func slotHour(hour int, running, working, waiting, paused, free time.Duration) DailyHour {
	out := DailyHour{
		Hour: hour, RunningNS: running.Nanoseconds(), WorkingNS: working.Nanoseconds(),
		WaitingNS: waiting.Nanoseconds(), PausedNS: paused.Nanoseconds(),
	}
	if free > 0 {
		out.FreeByReason = map[string]int64{"unknown": free.Nanoseconds()}
	}
	return out
}

func TestDailySlotTransitionsBetweenHeartbeats(t *testing.T) {
	s, _ := openTest(t)
	queueOpen := make(chan struct{})
	defer func() {
		select {
		case <-queueOpen:
		default:
			close(queueOpen)
		}
	}()
	clock := &fakeClock{now: t0}
	be := newFakeBackend()
	w := newWriter(s, be, nil, nil, WriterOptions{
		Continuous: true, Slots: 2, Now: clock.Now,
		OnSnapshot: func(*Snapshot) { <-queueOpen },
	})
	t.Cleanup(func() { closeWriter(t, w) })

	clock.Advance(time.Second)
	run := beginTimedRun(t, w, 1, KindIssue)
	clock.Advance(2 * time.Second)
	run.Stage = StageWaitingMerge
	updateTimedRun(t, w, run)
	at := clock.Advance(3 * time.Second)
	if !w.RecordProvider(ProviderEvent{Kind: "paused", Provider: "claude", Slots: []int{1}, Runs: []string{run.RunID}, Time: at}) {
		t.Fatal("pause was refused")
	}
	at = clock.Advance(4 * time.Second)
	if !w.RecordProvider(ProviderEvent{Kind: "probe", Provider: "claude", Slots: []int{1}, Runs: []string{run.RunID}, Time: at}) {
		t.Fatal("probe was refused")
	}
	at = clock.Advance(time.Second)
	if !w.RecordProvider(ProviderEvent{Kind: "recovered", Provider: "claude", Time: at}) {
		t.Fatal("recovery was refused")
	}
	at = clock.Advance(time.Second)
	run.SlotTransitions = []SlotTransition{{Time: at, Slot: 0}}
	updateTimedRun(t, w, run)
	clock.Advance(time.Second)
	archive := beginTimedRun(t, w, 0, KindArchive)
	at = clock.Advance(2 * time.Second)
	archive.Status, archive.FinishedAt = StatusSucceeded, &at
	archive.Steps = []Step{{Role: "coding", Provider: "claude", FinishedAt: &at, CostUSD: ptr(2.0)}}
	updateTimedRun(t, w, archive)
	close(queueOpen)
	closeWriter(t, w)

	f := be.daily[len(be.daily)-1]
	const second = time.Second
	requireSlotHours(t, f, t0, slotHour(t0.Hour(), 15*second, 2*second, 4*second, 5*second, 19*second))
	if len(f.Days[0].AgentUsage) != 1 || f.Days[0].AgentUsage[0].Usage.CostUSD.Total == nil ||
		*f.Days[0].AgentUsage[0].Usage.CostUSD.Total != 2 {
		t.Fatalf("archive usage = %+v", f.Days[0].AgentUsage)
	}
}

func TestDailySlotTimeAcrossMidnightAndHours(t *testing.T) {
	s, _ := openTest(t)
	start := utcMidnight(t0).Add(-10 * time.Minute)
	w, clock, ticker := startSlotClock(t, s, start, 1, true)
	run := beginTimedRun(t, w, 1, KindIssue)
	waitFor(t, w, "working slot", func(s *Snapshot) bool { return len(s.Active) == 1 && s.Active[0].RunID == run.RunID })
	for i := 0; i < 30; i++ {
		slotHeartbeat(t, w, ticker, clock.Advance(time.Minute))
	}

	clock.Advance(39*time.Minute + 50*time.Second)
	slotHeartbeat(t, w, ticker, clock.Now())
	slotHeartbeat(t, w, ticker, clock.Advance(30*time.Second))
	closeWriter(t, w)

	f := mustReadDaily(t, s)
	first, second := 10*time.Minute, 20*time.Minute+10*time.Second
	requireSlotHours(t, f, start, slotHour(23, first, first, 0, 0, 0))
	requireSlotHours(t, f, t0, slotHour(0, second, second, 0, 0, 0),
		slotHour(1, 20*time.Second, 20*time.Second, 0, 0, 0))
}

func TestDailySlotTimeUsesElapsedTimeAcrossClockCorrections(t *testing.T) {
	start := utcMidnight(t0).Add(23*time.Hour + 59*time.Minute + 55*time.Second)
	w := &Writer{
		daily:  dailyHistory{slotDays: map[string]*[24]DailyHour{}},
		slotAt: start, slotCounts: slotCounts{working: 1},
	}
	fast := utcMidnight(start).AddDate(0, 0, 2).Add(2 * time.Hour)
	w.recordSlotSample(fast, 10*time.Second)
	w.recordSlotSample(fast.Add(8*time.Second), 8*time.Second)
	w.recordSlotSample(start.Add(2*time.Second), 7*time.Second)
	w.recordSlotSample(start.Add(2*time.Minute), time.Minute+time.Nanosecond)

	f := w.daily.build(start, nil)
	requireSlotHours(t, f, start, slotHour(23, 5*time.Second, 5*time.Second, 0, 0, 0))
	requireSlotHours(t, f, start.Add(5*time.Second), slotHour(0, 5*time.Second, 5*time.Second, 0, 0, 0))
	requireSlotHours(t, f, fast, slotHour(2, 15*time.Second, 15*time.Second, 0, 0, 0))
}

func TestDailySlotTimeKeepsMonotonicClock(t *testing.T) {
	start := time.Now()
	clock := &manualClock{now: start}
	be := newFakeBackend()
	ready := make(chan struct{})
	samples := make(chan time.Time, 3)
	var w *Writer
	w, _ = newFakeWriter(t, be, WriterOptions{
		Continuous: true, Slots: 1, Now: clock.Now,
		NewTicker: func(time.Duration) Ticker { return &fakeTicker{} },
		OnSnapshot: func(*Snapshot) {
			<-ready
			samples <- w.slotAt
		},
	})
	close(ready)
	check := func(stage string, want time.Time) {
		t.Helper()
		select {
		case got := <-samples:
			if reflect.DeepEqual(got, got.Round(0)) || !got.Equal(want) {
				t.Errorf("%s slot clock = %v, want %v with monotonic time", stage, got, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("no slot clock sample at %s", stage)
		}
	}
	check("start", start)
	waitStateWith(t, be, func(st FactoryState) bool { return st.HeartbeatAt.Equal(start) })
	updated := start.Add(time.Second)
	clock.set(updated)
	beginTimedRun(t, w, 1, KindIssue)
	check("update", updated)
	waitStateWith(t, be, func(st FactoryState) bool { return st.BusySlots == 1 })

	end := time.Now()
	for i := 0; i < 1000 && end.Sub(start) == end.Round(0).Sub(start); i++ {
		end = time.Now()
	}
	end = end.Add(2*time.Second - end.Sub(start))
	clock.set(end)
	closeWriter(t, w)
	check("close", end)
	var running, working int64
	for _, day := range be.daily[len(be.daily)-1].Days {
		for _, hour := range day.Hours {
			running += hour.RunningNS
			working += hour.WorkingNS
		}
	}
	if running != (2*time.Second).Nanoseconds() || working != time.Second.Nanoseconds() {
		t.Errorf("running %d ns, working %d ns, want 2s and 1s", running, working)
	}
}

func TestDailySlotRecoveryAfterClockCorrection(t *testing.T) {
	s, _ := openTest(t)
	start := t0.Add(time.Hour)
	w, clock, ticker := startSlotClock(t, s, start, 1, true)
	run := beginTimedRun(t, w, 1, KindIssue)
	if !w.RecordProvider(ProviderEvent{Kind: "paused", Provider: "claude", Runs: []string{run.RunID}}) {
		t.Fatal("pause was refused")
	}
	waitFor(t, w, "pause", func(s *Snapshot) bool { return len(s.Providers) == 1 })
	slotHeartbeat(t, w, ticker, clock.Advance(5*time.Second))

	corrected := clock.Advance(-time.Hour)
	if !w.RecordProvider(ProviderEvent{Kind: "recovered", Provider: "claude"}) {
		t.Fatal("recovery was refused")
	}
	clock.Advance(30 * time.Second)
	closeWriter(t, w)
	got := availabilityOf(t, w.Snapshot().Availability, "claude")
	if got.Status != ProviderAvailable || got.ObservedAt == nil || !got.ObservedAt.Equal(corrected) {
		t.Errorf("availability = %+v, want recovered at %v", got, corrected)
	}
	requireSlotHours(t, mustReadDaily(t, s), t0,
		slotHour(t0.Hour(), 30*time.Second, 30*time.Second, 0, 0, 0),
		slotHour(start.Hour(), 5*time.Second, 0, 0, 5*time.Second, 0))
}

func TestDailySlotPauseBeforeStartupTimeSurvivesHistoryLimit(t *testing.T) {
	clock := &fakeClock{now: t0.Add(time.Hour)}
	be := newFakeBackend()
	w, _ := newFakeWriter(t, be, WriterOptions{
		Continuous: true, Slots: 1, Now: clock.Now, ProviderHistoryLimit: 1,
	})
	run := beginTimedRun(t, w, 1, KindIssue)
	clock.Advance(-time.Hour)
	if !w.RecordProvider(ProviderEvent{Kind: "paused", Provider: "claude", Runs: []string{run.RunID}}) ||
		!w.RecordProvider(ProviderEvent{Kind: "recovered", Provider: "codex"}) {
		t.Fatal("provider transition was refused")
	}
	clock.Advance(30 * time.Second)
	closeWriter(t, w)
	snap := w.Snapshot()
	if len(snap.Providers) != 1 || snap.Providers[0].Provider != "codex" {
		t.Fatalf("provider history = %+v, want only codex", snap.Providers)
	}
	got := availabilityOf(t, snap.Availability, "claude")
	if got.Status != ProviderPaused || got.ObservedAt == nil || !got.ObservedAt.Equal(t0) {
		t.Errorf("availability = %+v, want paused at %v", got, t0)
	}
	requireSlotHours(t, be.daily[len(be.daily)-1], t0, slotHour(t0.Hour(), 30*time.Second, 0, 0, 30*time.Second, 0))
}

func TestDailySlotTimeWhileDispatchStops(t *testing.T) {
	for _, mode := range []string{"signal", "quarantine"} {
		t.Run(mode, func(t *testing.T) {
			s, _ := openTest(t)
			start := utcMidnight(t0).Add(58*time.Minute - time.Second)
			w, clock, ticker := startSlotClock(t, s, start, 2, true)
			run := beginTimedRun(t, w, 1, KindIssue)
			clock.Advance(time.Second)
			if mode == "signal" {
				if !w.Drain() {
					t.Fatal("stop signal was refused")
				}
			} else {
				w.StopSlotDispatch()
			}
			run.ProgressNote = "dispatch stopped"
			updateTimedRun(t, w, run)
			waitFor(t, w, "update following dispatch stop", func(s *Snapshot) bool {
				return len(s.Active) == 1 && s.Active[0].ProgressNote == run.ProgressNote
			})
			for i := 0; i < 5; i++ {
				slotHeartbeat(t, w, ticker, clock.Advance(time.Minute))
			}
			at := clock.Now()
			run.Status, run.FinishedAt = StatusSucceeded, &at
			updateTimedRun(t, w, run)
			clock.Advance(time.Second)
			closeWriter(t, w)
			requireSlotHours(t, mustReadDaily(t, s), start,
				slotHour(0, 2*time.Minute+time.Second, 2*time.Minute+time.Second, 0, 0, time.Second),
				slotHour(1, 3*time.Minute+time.Second, 3*time.Minute, 0, 0, 0))
		})
	}
}

func TestDailySlotTimeRecoversWithChangedSlotCountAfterCrash(t *testing.T) {
	s, _ := openTest(t)
	w, clock, ticker := startSlotClock(t, s, t0, 1, true)
	run := beginTimedRun(t, w, 1, KindIssue)
	waitFor(t, w, "working slot before crash", func(s *Snapshot) bool { return len(s.Active) == 1 && s.Active[0].RunID == run.RunID })
	for i := 0; i < 6; i++ {
		slotHeartbeat(t, w, ticker, clock.Advance(10*time.Second))
	}
	crashed := slotHeartbeat(t, w, ticker, clock.Advance(10*time.Second))
	flushed := mustReadDaily(t, s)
	minute := time.Minute
	requireSlotHours(t, flushed, t0, slotHour(t0.Hour(), minute, minute, 0, 0, 0))
	closeWriter(t, w)
	if err := s.WriteDaily(flushed); err != nil {
		t.Fatal(err)
	}
	if err := s.WriteState(crashed); err != nil {
		t.Fatal(err)
	}

	w, clock, _ = startSlotClock(t, s, t0.Add(time.Hour), 1, false)
	beginTimedRun(t, w, 1, KindResume)
	clock.Advance(20 * time.Second)
	closeWriter(t, w)
	requireSlotHours(t, mustReadDaily(t, s), t0, slotHour(t0.Hour(), minute, minute, 0, 0, 0))

	start := t0.Add(3 * time.Hour)
	w, clock, ticker = startSlotClock(t, s, start, 3, true)
	slotHeartbeat(t, w, ticker, clock.Advance(10*time.Second))
	closeWriter(t, w)
	f := mustReadDaily(t, s)
	requireSlotHours(t, f, t0, slotHour(t0.Hour(), minute, minute, 0, 0, 0),
		slotHour(start.Hour(), 10*time.Second, 0, 0, 0, 30*time.Second))
	if f.SlotTimeStartedAt == nil || !f.SlotTimeStartedAt.Equal(t0) {
		t.Fatalf("slot time started at %v, want %v", f.SlotTimeStartedAt, t0)
	}
}

func TestDailySlotTimeStartsSeparatelyFromLimits(t *testing.T) {
	s, _ := openTest(t)
	previousDay := t0.AddDate(0, 0, -1)
	key := LimitKey{Provider: "claude", Window: LimitWindowWeekly}
	saved := DailyRecord{Day: previousDay.Format(DayLayout), LimitUse: []DailyLimitUse{{key, 2, ptr(10.0)}}}
	if err := s.WriteDaily(DailyFile{
		SchemaVersion: DailySchemaVersion, WrittenAt: previousDay, LimitUseStartedAt: previousDay,
		Days: []DailyRecord{saved},
	}); err != nil {
		t.Fatal(err)
	}
	w, clock, _ := startSlotClock(t, s, t0, 1, true)
	clock.Advance(time.Second)
	closeWriter(t, w)
	f := mustReadDaily(t, s)
	if f.SlotTimeStartedAt == nil || !f.SlotTimeStartedAt.Equal(t0) ||
		!f.LimitUseStartedAt.Equal(previousDay) || len(f.Days) != 2 || !reflect.DeepEqual(f.Days[0], saved) {
		t.Fatalf("after upgrade, history = %+v", f)
	}
	requireSlotHours(t, f, t0, slotHour(t0.Hour(), time.Second, 0, 0, 0, time.Second))
}

func TestDailySlotTimeMergesAfterTemporaryReadError(t *testing.T) {
	s, _ := openTest(t)
	w, clock, _ := startSlotClock(t, s, t0, 2, true)
	clock.Advance(3 * time.Second)
	closeWriter(t, w)
	path, backup := s.DailyPath(), s.DailyPath()+".saved"
	if err := os.Rename(path, backup); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, DirPerm); err != nil {
		t.Fatal(err)
	}
	start := t0.Add(10 * time.Second)
	w, clock, ticker := startSlotClock(t, s, start, 2, true)
	slotHeartbeat(t, w, ticker, start)
	beginTimedRun(t, w, 2, KindResume)
	waitFor(t, w, "busy resume slot", func(*Snapshot) bool {
		state, err := s.ReadState()
		return err == nil && state.BusySlots == 1
	})
	slotHeartbeat(t, w, ticker, clock.Advance(5*time.Second))
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(backup, path); err != nil {
		t.Fatal(err)
	}
	slotHeartbeat(t, w, ticker, clock.Advance(2*time.Second))
	closeWriter(t, w)
	f := mustReadDaily(t, s)
	requireSlotHours(t, f, t0, slotHour(t0.Hour(), 10*time.Second, 7*time.Second, 0, 0, 13*time.Second))
	if f.SlotTimeStartedAt == nil || !f.SlotTimeStartedAt.Equal(t0) {
		t.Fatalf("restored slot time started at %v, want %v", f.SlotTimeStartedAt, t0)
	}
}

func TestDailySlotHoursSurviveWriteRetry(t *testing.T) {
	s, _ := openTest(t)
	w, clock, ticker := startSlotClock(t, s, t0, 2, true)
	path := s.DailyPath()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, DirPerm); err != nil {
		t.Fatal(err)
	}
	slotHeartbeat(t, w, ticker, clock.Advance(time.Minute))
	if w.Snapshot().Health.StorageErrors != 1 {
		t.Fatalf("daily write failure was not reported: %+v", w.Snapshot().Health)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	at := clock.Advance(time.Second)
	slotHeartbeat(t, w, ticker, at)
	file := mustReadDaily(t, s)
	if !file.WrittenAt.Equal(at) {
		t.Fatalf("daily write was not retried at %v: %v", at, file.WrittenAt)
	}
	requireSlotHours(t, file, t0, slotHour(t0.Hour(), 61*time.Second, 0, 0, 0, 122*time.Second))
}

func TestDailySlotHoursSizeBudget(t *testing.T) {
	s, _ := openTest(t)
	file := DailyFile{SchemaVersion: DailySchemaVersion, WrittenAt: t0, SlotTimeStartedAt: &t0}
	const maxSlotNS = int64(64 * time.Hour)
	for i := dailyDays - 1; i >= 0; i-- {
		day := DailyRecord{Day: t0.AddDate(0, 0, -i).Format(DayLayout)}
		for hour := 0; hour < 24; hour++ {
			day.Hours = append(day.Hours, DailyHour{
				Hour: hour, RunningNS: int64(time.Hour), WorkingNS: maxSlotNS, WaitingNS: maxSlotNS, PausedNS: maxSlotNS,
				FreeByReason: map[string]int64{
					"paused": maxSlotNS, "pr_limit": maxSlotNS, "blocked_by_merge": maxSlotNS,
					"unknown": maxSlotNS, "blocked": maxSlotNS, "no_tasks": maxSlotNS,
				},
			})
		}
		for group := 0; group < 24; group++ {
			usage := Usage{}
			usage.add(&Step{DurationMS: 1800000, InputTokens: ptr(int64(100000)), OutputTokens: ptr(int64(10000)),
				CacheReadTokens: ptr(int64(50000)), CacheWriteTokens: ptr(int64(25000)),
				ReasoningTokens: ptr(int64(10000)), CostUSD: ptr(2.0)})
			day.AgentUsage = append(day.AgentUsage, DailyAgentUsage{
				Provider: "claude", Model: fmt.Sprintf("claude-test-model-%02d", group), Role: "coding", Usage: usage,
			})
		}
		file.Days = append(file.Days, day)
	}
	if err := s.WriteDaily(file); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(s.DailyPath())
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("daily records fixture size = %d bytes", info.Size())
	if info.Size() > MaxDailyFileSize/2 {
		t.Errorf("daily records fixture uses more than half of the %d-byte limit", MaxDailyFileSize)
	}
	got := mustReadDaily(t, s)
	if len(got.Days) != dailyDays {
		t.Fatalf("read %d days, want %d", len(got.Days), dailyDays)
	}
	if len(got.Days[0].Hours) != 24 {
		t.Fatalf("read %d hours in the first day, want 24", len(got.Days[0].Hours))
	}
}

func TestFreeSlotReasonsAcrossRestart(t *testing.T) {
	s, _ := openTest(t)
	w, clock, _ := startSlotClock(t, s, t0, 2, true)
	at := clock.Advance(time.Second)
	closeWriter(t, w)
	for _, kind := range []string{KindIssue, KindResume} {
		w, clock, _ = startSlotClock(t, s, at, 2, false)
		w.SetFreeSlotReason("paused")
		beginTimedRun(t, w, 1, kind)
		at = clock.Advance(time.Second)
		closeWriter(t, w)
		requireSlotHours(t, mustReadDaily(t, s), t0, slotHour(t0.Hour(), time.Second, 0, 0, 0, 2*time.Second))
	}
	w, clock, _ = startSlotClock(t, s, at, 2, true)
	want := slotHour(t0.Hour(), 2*time.Second, 0, 0, 0, 4*time.Second)
	clock.Advance(time.Second)
	for i, reason := range []string{"paused", "pr_limit", "blocked_by_merge", "blocked", "no_tasks"} {
		duration := time.Duration(i+1) * time.Second
		w.SetFreeSlotReason(reason)
		clock.Advance(duration)
		want.RunningNS += duration.Nanoseconds()
		want.FreeByReason[reason] = 2 * duration.Nanoseconds()
	}
	closeWriter(t, w)
	requireSlotHours(t, mustReadDaily(t, s), t0, want)
}

func TestFreeSlotReasonsWithFullQueue(t *testing.T) {
	clock := &fakeClock{now: t0}
	be := newFakeBackend()
	unblock := make(chan struct{})
	w, _ := newFakeWriter(t, be, WriterOptions{
		Continuous: true, Slots: 2, QueueSize: 1, Now: clock.Now,
		OnSnapshot: func(*Snapshot) { <-unblock },
	})
	t.Cleanup(func() {
		select {
		case <-unblock:
		default:
			close(unblock)
		}
	})
	clock.Advance(time.Second)
	w.SetFreeSlotReason("blocked")
	clock.Advance(time.Second)
	run := beginTimedRun(t, w, 1, KindIssue)
	clock.Advance(time.Second)
	w.SetFreeSlotReason("no_tasks")
	at := clock.Advance(time.Second)
	run.Status, run.FinishedAt = StatusSucceeded, &at
	updateTimedRun(t, w, run)
	sent := make(chan struct{})
	go func() {
		w.SetFreeSlotReason("pr_limit")
		clock.Advance(time.Second)
		w.SetFreeSlotReason("paused")
		clock.Advance(time.Second)
		w.StopSlotDispatch()
		w.Drain()
		w.SetFreeSlotReason("blocked")
		clock.Advance(time.Second)
		close(sent)
	}()
	select {
	case <-sent:
	case <-time.After(5 * time.Second):
		t.Fatal("scheduler blocked on a full writer queue")
	}
	close(unblock)
	closeWriter(t, w)
	want := slotHour(t0.Hour(), 7*time.Second, 2*time.Second, 0, 0, 2*time.Second)
	want.FreeByReason["blocked"] = int64(3 * time.Second)
	want.FreeByReason["no_tasks"] = int64(time.Second)
	want.FreeByReason["pr_limit"] = int64(2 * time.Second)
	want.FreeByReason["paused"] = int64(2 * time.Second)
	requireSlotHours(t, be.daily[len(be.daily)-1], t0, want)
}
