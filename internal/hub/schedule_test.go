package hub

import (
	"testing"
	"time"
)

func TestScheduleRejectsInvalidValues(t *testing.T) {
	for _, zone := range []string{"", "Local", "Europe/Nowhere", "../etc/localtime", "/etc/localtime", "UTC+1", "Europe//Warsaw", "Europe/./Warsaw", "./UTC", "UTC/.", "UTC/", "."} {
		var s Schedule
		if err := s.SetTimeZone(zone); err == nil || s != (Schedule{}) {
			t.Errorf("time zone %q = %v, %+v", zone, err, s)
		}
	}
	for _, hours := range []string{"", "00:00", "0:00-10:00", "00:00-24:00", "00:60-10:00", "25:00-08:00", "10:00-10:00", "00:00-10:00 ", "00:00–10:00", "00:00-10:00-12:00", "-1:00-10:00"} {
		var s Schedule
		if err := s.SetQuietHours(hours); err == nil || s != (Schedule{}) {
			t.Errorf("quiet hours %q = %v, %+v", hours, err, s)
		}
	}
}

func TestScheduleKeepsZoneAndQuietHours(t *testing.T) {
	s := newSchedule(t, "Europe/Warsaw", "22:30-06:05")
	if s.quietStart != 22*time.Hour+30*time.Minute || s.quietEnd != 6*time.Hour+5*time.Minute || s.quietHours != "22:30–06:05" {
		t.Errorf("schedule = %+v", s)
	}
	for at, want := range map[time.Time]string{
		time.Date(2026, 1, 5, 0, 0, 0, 0, time.UTC): "Europe/Warsaw, UTC+01:00",
		time.Date(2026, 7, 5, 0, 0, 0, 0, time.UTC): "Europe/Warsaw, UTC+02:00",
	} {
		if got := s.zoneText(at); got != want {
			t.Errorf("zone at %s = %q, want %q", at, got, want)
		}
	}
	if got := newSchedule(t, "UTC", "").zoneText(now); got != "UTC, UTC+00:00" {
		t.Errorf("UTC reads %q", got)
	}
}

func setServerZone(t *testing.T, location *time.Location) {
	t.Helper()
	previous := time.Local
	time.Local = location
	t.Cleanup(func() { time.Local = previous })
}

func TestScheduleDefaultsToServerTime(t *testing.T) {
	setServerZone(t, time.FixedZone("", 5*3600+45*60))
	var s Schedule
	if got := s.zoneText(now); got != "server time, UTC+05:45" {
		t.Errorf("default zone = %q", got)
	}
	if s.timeZone() != time.Local || s.quietHours != "" || s.quietStart != s.quietEnd {
		t.Errorf("default schedule = %+v", s)
	}
}
