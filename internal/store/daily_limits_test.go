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
