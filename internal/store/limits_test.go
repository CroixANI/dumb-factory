package store

import (
	"math"
	"testing"
	"time"
)

var limitReset = time.Date(2026, 12, 26, 15, 0, 0, 0, time.UTC)

func percentOf(v float64) *float64 { return &v }

func fiveHourWindow(used *float64) LimitWindow {
	reset := limitReset
	return LimitWindow{Kind: LimitWindow5h, UsedPercent: used, DurationSeconds: LimitWindow5hSeconds, ResetsAt: &reset}
}

func TestLimitPace(t *testing.T) {
	start := limitReset.Add(-5 * time.Hour)
	after := func(d time.Duration) time.Time { return start.Add(d) }
	half := after(150 * time.Minute)
	withoutReset := fiveHourWindow(percentOf(80))
	withoutReset.ResetsAt = nil
	withDuration := func(seconds int64) LimitWindow {
		w := fiveHourWindow(percentOf(80))
		w.DurationSeconds = seconds
		return w
	}
	weekly := fiveHourWindow(percentOf(50))
	weekly.Kind, weekly.DurationSeconds = LimitWindowWeekly, LimitWindowWeeklySeconds

	cases := []struct {
		name      string
		window    LimitWindow
		observed  time.Time
		rendered  time.Time
		elapsed   *float64
		limitAt   time.Time
		outOfDate bool
	}{
		{name: "ahead of pace", window: fiveHourWindow(percentOf(80)), observed: half, elapsed: percentOf(50), limitAt: after(187*time.Minute + 30*time.Second)},
		{name: "exactly on pace", window: fiveHourWindow(percentOf(50)), observed: half, elapsed: percentOf(50)},
		{name: "on pace with an uneven share", window: fiveHourWindow(percentOf(39)), observed: after(117 * time.Minute), elapsed: percentOf(39)},
		{name: "below pace", window: fiveHourWindow(percentOf(20)), observed: half, elapsed: percentOf(50)},
		{name: "measured zero", window: fiveHourWindow(percentOf(0)), observed: half, elapsed: percentOf(50)},
		{name: "below ten percent", window: fiveHourWindow(percentOf(9.9)), observed: after(3 * time.Minute), elapsed: percentOf(1)},
		{name: "ten percent", window: fiveHourWindow(percentOf(10)), observed: after(3 * time.Minute), elapsed: percentOf(1), limitAt: after(30 * time.Minute)},
		{name: "limit reached", window: fiveHourWindow(percentOf(100)), observed: half, elapsed: percentOf(50)},
		{name: "above one hundred", window: fiveHourWindow(percentOf(140)), observed: half, elapsed: percentOf(50)},
		{name: "not reported", window: fiveHourWindow(nil), observed: half, elapsed: percentOf(50)},
		{name: "not a number", window: fiveHourWindow(percentOf(math.NaN())), observed: half, elapsed: percentOf(50)},
		{name: "infinite", window: fiveHourWindow(percentOf(math.Inf(1))), observed: half, elapsed: percentOf(50)},
		{name: "negative", window: fiveHourWindow(percentOf(-20)), observed: half, elapsed: percentOf(50)},
		{name: "missing reset", window: withoutReset, observed: half},
		{name: "zero duration", window: withDuration(0), observed: half},
		{name: "negative duration", window: withDuration(-60), observed: half},
		{name: "overflowing duration", window: withDuration(math.MaxInt64), observed: half},
		{name: "observed at the start", window: fiveHourWindow(percentOf(80)), observed: start, elapsed: percentOf(0)},
		{name: "observed before the start", window: fiveHourWindow(percentOf(80)), observed: start.Add(-time.Minute)},
		{name: "never observed", window: fiveHourWindow(percentOf(80))},
		{name: "expired before rendering", window: fiveHourWindow(percentOf(80)), observed: half, rendered: limitReset.Add(time.Minute), elapsed: percentOf(50), outOfDate: true},
		{name: "expires at rendering", window: fiveHourWindow(percentOf(80)), observed: half, rendered: limitReset, elapsed: percentOf(50), outOfDate: true},
		{name: "observed after the reset", window: fiveHourWindow(percentOf(80)), observed: limitReset.Add(time.Minute), rendered: limitReset.Add(time.Minute), outOfDate: true},
		{name: "projection already passed", window: fiveHourWindow(percentOf(80)), observed: half, rendered: limitReset.Add(-time.Minute), elapsed: percentOf(50), limitAt: after(187*time.Minute + 30*time.Second)},
		{name: "weekly window", window: weekly, observed: limitReset.Add(-126 * time.Hour), elapsed: percentOf(25), limitAt: limitReset.Add(-84 * time.Hour)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rendered := tc.rendered
			if rendered.IsZero() {
				rendered = tc.observed
			}
			got := tc.window.Pace(tc.observed, rendered)
			switch {
			case (got.ElapsedPercent == nil) != (tc.elapsed == nil):
				t.Errorf("elapsed = %v, want %v", got.ElapsedPercent, tc.elapsed)
			case tc.elapsed != nil && math.Abs(*got.ElapsedPercent-*tc.elapsed) > 1e-9:
				t.Errorf("elapsed = %v, want %v", *got.ElapsedPercent, *tc.elapsed)
			}
			if got.OutOfDate != tc.outOfDate {
				t.Errorf("out of date = %v, want %v", got.OutOfDate, tc.outOfDate)
			}
			if wantAhead := !tc.limitAt.IsZero(); got.AheadOfPace != wantAhead || (got.LimitAt != nil) != wantAhead {
				t.Fatalf("ahead = %v, limit at %v; want ahead %v", got.AheadOfPace, got.LimitAt, wantAhead)
			}
			if got.LimitAt != nil && !got.LimitAt.Equal(tc.limitAt) {
				t.Errorf("limit at %v, want %v", got.LimitAt, tc.limitAt)
			}
		})
	}
}

func TestLimitWindowElapsedPercentAtAnyTime(t *testing.T) {
	w := fiveHourWindow(nil)
	for _, tc := range []struct {
		at   time.Time
		want float64
		ok   bool
	}{
		{at: limitReset.Add(-5*time.Hour - time.Second)},
		{at: limitReset.Add(-5 * time.Hour), want: 0, ok: true},
		{at: limitReset.Add(-time.Hour), want: 80, ok: true},
		{at: limitReset, want: 100, ok: true},
		{at: limitReset.Add(time.Second)},
	} {
		got, ok := w.ElapsedPercent(tc.at)
		if ok != tc.ok || math.Abs(got-tc.want) > 1e-9 {
			t.Errorf("elapsed at %v = %v, %v; want %v, %v", tc.at, got, ok, tc.want, tc.ok)
		}
	}
}

func TestCloneProviderLimitsIsolatesAndNormalizes(t *testing.T) {
	zone := time.FixedZone("CET", 3600)
	reset := limitReset.In(zone)
	in := []ProviderLimits{{Provider: "claude", ObservedAt: limitReset.Add(-time.Hour).In(zone), Windows: []LimitWindow{
		{Kind: LimitWindow5h, UsedPercent: percentOf(72), DurationSeconds: LimitWindow5hSeconds, ResetsAt: &reset},
		{Kind: LimitWindowWeekly, UsedPercent: percentOf(120)},
		{Kind: LimitWindowWeekly, UsedPercent: percentOf(math.NaN())},
	}}, {Provider: "codex"}}
	out := CloneProviderLimits(in)
	*in[0].Windows[0].UsedPercent = 1
	*in[0].Windows[0].ResetsAt = time.Time{}
	in[0].Windows[1].Kind = "changed"
	in[1].Provider = "changed"

	first := out[0].Windows[0]
	if *first.UsedPercent != 72 || !first.ResetsAt.Equal(limitReset) || out[0].Windows[1].Kind != LimitWindowWeekly || out[1].Provider != "codex" {
		t.Errorf("clone shares memory with its source: %+v", out)
	}
	if first.ResetsAt.Location() != time.UTC || out[0].ObservedAt.Location() != time.UTC {
		t.Errorf("times are not UTC: %v, %v", first.ResetsAt, out[0].ObservedAt)
	}
	if v := out[0].Windows[1].UsedPercent; v == nil || *v != 100 {
		t.Errorf("percent above 100 = %v, want 100", v)
	}
	if v := out[0].Windows[2].UsedPercent; v != nil {
		t.Errorf("percent that is not a number = %v, want null", *v)
	}
	if out[1].Windows == nil || CloneProviderLimits(nil) == nil {
		t.Error("a clone has a null list")
	}
}
