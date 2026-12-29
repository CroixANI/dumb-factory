package store

import (
	"reflect"
	"testing"
	"time"
)

func TestDailyLimitReadings(t *testing.T) {
	monday := time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)
	tuesday := monday.AddDate(0, 0, 1)
	thursday := monday.AddDate(0, 0, 3)
	reset := monday.Add(23 * time.Hour)
	next := reset.AddDate(0, 0, 7)
	key := LimitKey{Provider: "claude", Window: LimitWindowWeekly}
	type reading struct {
		start, end time.Time
		used       *float64
		reset      *time.Time
	}
	sample := func(at time.Time, used float64, reset time.Time) reading {
		return reading{at, at, ptr(used), utcPtr(&reset)}
	}
	result := func(day time.Time, count int, points *float64) DailyRecord {
		return DailyRecord{Day: day.Format(DayLayout), LimitUse: []DailyLimitUse{{key, count, points}}}
	}
	for _, tt := range []struct {
		name     string
		readings []reading
		want     []DailyRecord
	}{
		{
			name: "fall and later rise",
			readings: []reading{
				sample(monday, 10, reset), sample(monday.Add(time.Minute), 30, reset),
				sample(monday.Add(2*time.Minute), 29, reset), sample(monday.Add(3*time.Minute), 30, reset),
				sample(monday.Add(4*time.Minute), 35, reset),
			},
			want: []DailyRecord{result(monday, 5, ptr(25.0))},
		},
		{
			name: "reset on the same day",
			readings: []reading{
				sample(monday, 10, reset), sample(monday.Add(22*time.Hour), 60, reset),
				{monday.Add(23*time.Hour + time.Minute), monday.Add(23*time.Hour + time.Minute), ptr(15.0), nil},
				sample(monday.Add(23*time.Hour+2*time.Minute), 20, next),
			},
			want: []DailyRecord{result(monday, 4, ptr(70.0))},
		},
		{
			name: "reset on the previous day and missing reset in the first reading",
			readings: []reading{
				sample(monday, 80, reset), {tuesday, tuesday, ptr(15.0), nil},
				sample(tuesday.Add(time.Minute), 15, next),
			},
			want: []DailyRecord{result(monday, 1, nil), result(tuesday, 2, ptr(0.0))},
		},
		{
			name: "shifted and missing reset times keep the high water mark",
			readings: []reading{
				sample(monday, 20, reset), sample(monday.Add(time.Minute), 30, reset.Add(2*time.Minute)),
				{monday.Add(2 * time.Minute), monday.Add(2 * time.Minute), ptr(29.0), nil},
				sample(monday.Add(3*time.Minute), 30, reset.Add(62*time.Minute)),
			},
			want: []DailyRecord{result(monday, 4, ptr(10.0))},
		},
		{
			name: "first reading after downtime sets the new baseline",
			readings: []reading{
				sample(monday, 10, next), sample(thursday, 40, next), sample(thursday.Add(time.Minute), 45, next),
			},
			want: []DailyRecord{result(monday, 1, nil), result(thursday, 2, ptr(5.0))},
		},
		{
			name: "older reading has no effect",
			readings: []reading{
				sample(monday.Add(time.Minute), 10, reset), {monday, monday.Add(2 * time.Minute), ptr(60.0), ptr(next)},
				sample(monday.Add(3*time.Minute), 20, reset),
			},
			want: []DailyRecord{result(monday, 2, ptr(10.0))},
		},
		{
			name: "request across midnight updates only the window",
			readings: []reading{
				sample(monday, 30, next),
				{tuesday.Add(-10 * time.Second), tuesday.Add(5 * time.Second), ptr(38.0), ptr(next)},
				sample(tuesday.Add(time.Minute), 35, next), sample(tuesday.Add(2*time.Minute), 40, next),
			},
			want: []DailyRecord{result(monday, 1, nil), result(tuesday, 2, ptr(2.0))},
		},
		{
			name: "a reset without a share never counts",
			readings: []reading{
				sample(monday, 30, reset), {monday.Add(time.Minute), monday.Add(time.Minute), nil, ptr(next)},
			},
			want: []DailyRecord{result(monday, 1, nil)},
		},
		{
			name: "a reset without a share provides no reset evidence",
			readings: []reading{
				{monday, monday, nil, ptr(reset)}, {monday.Add(time.Minute), monday.Add(time.Minute), ptr(10.0), nil},
				sample(monday.Add(23*time.Hour+time.Minute), 20, next),
			},
			want: []DailyRecord{result(monday, 2, ptr(10.0))},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			clock := &fakeClock{now: monday}
			be := newFakeBackend()
			w, release := blockedLimitsWriter(t, be, clock.Now)
			for _, r := range tt.readings {
				at := clock.Advance(r.end.Sub(clock.Now()))
				if !at.Equal(r.end) || !w.RecordLimits(key.Provider, r.start, []ProviderLimits{
					usedLimits("", LimitWindow{Kind: key.Window, UsedPercent: r.used, ResetsAt: r.reset}),
				}) {
					t.Fatalf("reading at %v not accepted", r.start)
				}
			}
			release()
			closeWriter(t, w)
			got := be.daily[len(be.daily)-1].Days
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("daily limit use = %v, want %v", describeDailyLimits(got), describeDailyLimits(tt.want))
			}
			if len(be.limits) != 1 {
				t.Errorf("limits.json writes = %d, want one", len(be.limits))
			}
		})
	}
}

func describeDailyLimits(days []DailyRecord) map[string][]any {
	values := map[string][]any{}
	for _, day := range days {
		for _, usage := range day.LimitUse {
			var points any
			if usage.Points != nil {
				points = *usage.Points
			}
			values[day.Day] = append(values[day.Day], usage.LimitKey, usage.Readings, points)
		}
	}
	return values
}

func TestDailyLimitGroups(t *testing.T) {
	be := newFakeBackend()
	w, release := blockedLimitsWriter(t, be, clockAt(60))
	recordLimits(t, w, "antigravity", 1,
		usedLimits("gemini", usedWindow(LimitWindow5h, 15), usedWindow(LimitWindowWeekly, 20)),
		usedLimits("claude-gpt", usedWindow(LimitWindowWeekly, 5)))
	recordLimits(t, w, "antigravity", 2, usedLimits("gemini", usedWindow(LimitWindow5h, 20)))
	recordLimits(t, w, "antigravity", 3, usedLimits("claude-gpt", usedWindow(LimitWindowWeekly, 15)))
	recordLimits(t, w, "antigravity", 4, usedLimits("gemini", usedWindow(LimitWindowWeekly, 40)))
	recordLimits(t, w, "claude", 1, usedLimits("", usedWindow(LimitWindowWeekly, 50)))
	release()
	closeWriter(t, w)
	want := []DailyLimitUse{
		{LimitKey{"antigravity", "claude-gpt", LimitWindowWeekly}, 2, ptr(10.0)},
		{LimitKey{"antigravity", "gemini", LimitWindow5h}, 2, ptr(5.0)},
		{LimitKey{"antigravity", "gemini", LimitWindowWeekly}, 2, ptr(20.0)},
		{LimitKey{"claude", "", LimitWindowWeekly}, 1, nil},
	}
	days := be.daily[len(be.daily)-1].Days
	if len(days) != 1 || !reflect.DeepEqual(days[0].LimitUse, want) {
		t.Fatalf("daily limit use = %v, want %v", describeDailyLimits(days), want)
	}
}

func TestDailyLimitUseAfterRestart(t *testing.T) {
	s, _ := openTest(t)
	w := openDailyWriter(t, s, clockAt(3), nil)
	recordLimits(t, w, "claude", 1, usedLimits("", usedWindow(LimitWindowWeekly, 10)))
	recordLimits(t, w, "claude", 2, usedLimits("", usedWindow(LimitWindowWeekly, 30)))
	recordLimits(t, w, "claude", 3, usedLimits("", usedWindow(LimitWindowWeekly, 20)))
	recordLimits(t, w, "codex", 3, usedLimits("", usedWindow(LimitWindowWeekly, 40)))
	closeWriter(t, w)

	w = openDailyWriter(t, s, clockAt(6), nil)
	recordLimits(t, w, "claude", 2, usedLimits("", usedWindow(LimitWindowWeekly, 50)))
	recordLimits(t, w, "claude", 4, usedLimits("", usedWindow(LimitWindowWeekly, 25)))
	recordLimits(t, w, "claude", 5, usedLimits("", usedWindow(LimitWindowWeekly, 35)))
	recordLimits(t, w, "codex", 6, usedLimits("", usedWindow(LimitWindowWeekly, 40)))
	closeWriter(t, w)
	f := mustReadDaily(t, s)
	want := []DailyLimitUse{
		{LimitKey{"claude", "", LimitWindowWeekly}, 5, ptr(25.0)},
		{LimitKey{"codex", "", LimitWindowWeekly}, 2, ptr(0.0)},
	}
	if len(f.Days) != 1 || !reflect.DeepEqual(f.Days[0].LimitUse, want) || !f.LimitUseStartedAt.Equal(limitTime(3)) {
		t.Fatalf("after restart = %v, started %v; want %v, started %v",
			describeDailyLimits(f.Days), f.LimitUseStartedAt, want, limitTime(3))
	}
}

func TestDailyLimitDaysSurviveTwoRestarts(t *testing.T) {
	s, _ := openTest(t)
	clock := &fakeClock{now: t0}
	w := openDailyWriter(t, s, clock.Now, nil)
	hours := usedWindow(LimitWindow5h, 15)
	week := usedWindow(LimitWindowWeekly, 20)
	week.ResetsAt = ptr(t0.AddDate(0, 0, 4))
	record := func() {
		t.Helper()
		if !w.RecordLimits("claude", clock.Now(), []ProviderLimits{usedLimits("", hours, week)}) {
			t.Fatal("limit reading was dropped")
		}
	}
	record()
	clock.Advance(time.Minute)
	hours.UsedPercent, week.UsedPercent = ptr(18.0), ptr(25.0)
	record()
	secondDay := clock.Advance(24 * time.Hour)
	hours.ResetsAt = ptr(secondDay.Add(time.Hour))
	hours.UsedPercent, week.UsedPercent = ptr(5.0), ptr(35.0)
	record()
	last := clock.Advance(time.Minute)
	hours.UsedPercent, week.UsedPercent = ptr(12.0), ptr(45.0)
	record()
	closeWriter(t, w)

	hoursKey := LimitKey{Provider: "claude", Window: LimitWindow5h}
	weekKey := LimitKey{Provider: "claude", Window: LimitWindowWeekly}
	wantDays := []DailyRecord{
		{Day: t0.Format(DayLayout), LimitUse: []DailyLimitUse{{hoursKey, 2, ptr(3.0)}, {weekKey, 2, ptr(5.0)}}},
		{Day: secondDay.Format(DayLayout), LimitUse: []DailyLimitUse{{hoursKey, 2, ptr(7.0)}, {weekKey, 2, ptr(10.0)}}},
	}
	wantWindows := []dailyLimitWindow{
		{hoursKey, last, hours.ResetsAt, 12, secondDay.Format(DayLayout)},
		{weekKey, last, week.ResetsAt, 45, secondDay.Format(DayLayout)},
	}
	for restart := 0; restart <= 2; restart++ {
		if restart > 0 {
			clock.Advance(time.Minute)
			closeWriter(t, openDailyWriter(t, s, clock.Now, nil))
		}
		f := mustReadDaily(t, s)
		if !reflect.DeepEqual(f.Days, wantDays) {
			t.Errorf("after %d restarts, days = %v, want %v", restart, describeDailyLimits(f.Days), describeDailyLimits(wantDays))
		}
		if !reflect.DeepEqual(f.LimitWindows, wantWindows) || !f.LimitUseStartedAt.Equal(t0) {
			t.Errorf("after %d restarts, windows = %+v, want %+v; limit use started at %v, want %v",
				restart, f.LimitWindows, wantWindows, f.LimitUseStartedAt, t0)
		}
	}
}

func TestDailyLimitUseAfterClockCorrection(t *testing.T) {
	for _, tt := range []struct {
		name        string
		corrected   float64
		resetAt     *time.Time
		nextResetAt time.Time
		wantPoints  float64
	}{
		{"lower share", 35, nil, limitTime(120), 8},
		{"same share", 41, ptr(limitTime(120)), limitTime(120), 8},
		{"higher share", 45, ptr(limitTime(121)), limitTime(120), 4},
		{"later reset", 45, ptr(limitTime(240)), limitTime(240), 3},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s, _ := openTest(t)
			record := func(w *Writer, minute int, used float64, resetAt *time.Time) {
				t.Helper()
				recordLimits(t, w, "claude", minute, usedLimits("", LimitWindow{
					Kind: LimitWindowWeekly, UsedPercent: &used, ResetsAt: resetAt,
				}))
			}
			w := openDailyWriter(t, s, clockAt(60), nil)
			record(w, 59, 40, ptr(limitTime(120)))
			record(w, 60, 41, ptr(limitTime(120)))
			closeWriter(t, w)

			day := t0.Format(DayLayout)
			key := LimitKey{Provider: "claude", Window: LimitWindowWeekly}
			w = openDailyWriter(t, s, clockAt(10), nil)
			record(w, 10, tt.corrected, tt.resetAt)
			closeWriter(t, w)
			f := mustReadDaily(t, s)
			wantDays := []DailyRecord{{Day: day, LimitUse: []DailyLimitUse{{key, 3, ptr(1.0)}}}}
			if !reflect.DeepEqual(f.Days, wantDays) {
				t.Fatalf("after correction, use = %v, want %v", describeDailyLimits(f.Days), describeDailyLimits(wantDays))
			}
			if len(f.LimitWindows) != 1 {
				t.Fatalf("after correction, windows = %+v", f.LimitWindows)
			}
			window := f.LimitWindows[0]
			if window.Highest != max(41, tt.corrected) || !window.ObservedAt.Equal(limitTime(10)) ||
				window.ResetsAt == nil || !window.ResetsAt.Equal(limitTime(120)) {
				t.Fatalf("after correction, window = %+v, want high-water mark %v and reset at %v",
					window, max(41, tt.corrected), limitTime(120))
			}

			w = openDailyWriter(t, s, clockAt(12), nil)
			record(w, 11, 46, ptr(tt.nextResetAt))
			record(w, 12, 48, ptr(tt.nextResetAt))
			closeWriter(t, w)
			wantDays[0].LimitUse = []DailyLimitUse{{key, 5, ptr(tt.wantPoints)}}
			f = mustReadDaily(t, s)
			if !reflect.DeepEqual(f.Days, wantDays) {
				t.Fatalf("after later readings, use = %v, want %v", describeDailyLimits(f.Days), describeDailyLimits(wantDays))
			}
		})
	}
}

func TestDailyLimitClockCorrectionAcrossDays(t *testing.T) {
	h := dailyHistory{days: map[string]*DailyRecord{}, windows: map[LimitKey]dailyLimitWindow{}}
	key := LimitKey{Provider: "claude", Window: LimitWindowWeekly}
	tomorrow := t0.AddDate(0, 0, 1)
	reset := tomorrow.Add(-time.Hour)
	nextReset := reset.AddDate(0, 0, 7)
	record := func(at time.Time, used float64, resetsAt time.Time) {
		h.recordWindow(ProviderLimits{Provider: key.Provider, ObservedAt: at},
			LimitWindow{Kind: key.Window, UsedPercent: &used, ResetsAt: &resetsAt}, at)
	}
	record(tomorrow, 40, reset)
	record(t0, 41, reset)
	record(tomorrow.Add(time.Minute), 20, nextReset)
	record(tomorrow.Add(2*time.Minute), 22, nextReset)

	want := []DailyRecord{
		{Day: t0.Format(DayLayout), LimitUse: []DailyLimitUse{{key, 1, nil}}},
		{Day: tomorrow.Format(DayLayout), LimitUse: []DailyLimitUse{{key, 2, ptr(2.0)}}},
	}
	if got := h.build(tomorrow, nil).Days; !reflect.DeepEqual(got, want) {
		t.Fatalf("daily limit use = %v, want %v", describeDailyLimits(got), describeDailyLimits(want))
	}
}

func TestDailyLimitCorrectionDoesNotCountFirstReadingAfterRestart(t *testing.T) {
	s, _ := openTest(t)
	tomorrow := utcMidnight(t0).AddDate(0, 0, 1)
	key := LimitKey{Provider: "claude", Window: LimitWindowWeekly}
	reset := tomorrow.AddDate(0, 0, 6)
	record := func(w *Writer, now time.Time, used float64) {
		t.Helper()
		if !w.RecordLimits(key.Provider, now, []ProviderLimits{usedLimits("", LimitWindow{
			Kind: key.Window, UsedPercent: &used, ResetsAt: &reset,
		})}) {
			t.Fatal("limit reading was refused")
		}
		waitFor(t, w, "latest limit reading", func(s *Snapshot) bool {
			return len(s.ProviderLimits) == 1 && s.ProviderLimits[0].ObservedAt.Equal(now)
		})
	}

	fast := tomorrow.Add(30 * time.Minute)
	w := openDailyWriter(t, s, func() time.Time { return fast }, nil)
	record(w, fast, 40)
	closeWriter(t, w)

	corrected := fast.Add(-2 * time.Hour)
	clock := &fakeClock{now: corrected}
	w = openDailyWriter(t, s, clock.Now, nil)
	record(w, corrected, 41)
	record(w, clock.Advance(time.Minute), 42)
	closeWriter(t, w)
	want := []DailyRecord{{Day: corrected.Format(DayLayout), LimitUse: []DailyLimitUse{{key, 2, ptr(1.0)}}}}
	if got := mustReadDaily(t, s).Days; !reflect.DeepEqual(got, want) {
		t.Fatalf("after correction, use = %v, want %v", describeDailyLimits(got), describeDailyLimits(want))
	}

	at := tomorrow.Add(9 * time.Hour)
	w = openDailyWriter(t, s, func() time.Time { return at }, nil)
	record(w, at, 70)
	closeWriter(t, w)
	want = append(want, DailyRecord{Day: tomorrow.Format(DayLayout), LimitUse: []DailyLimitUse{{key, 1, nil}}})
	if got := mustReadDaily(t, s).Days; !reflect.DeepEqual(got, want) {
		t.Fatalf("on the next day, use = %v, want %v", describeDailyLimits(got), describeDailyLimits(want))
	}
}
