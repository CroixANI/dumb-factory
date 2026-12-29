package hub

import (
	"archive/zip"
	"go/build"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestScheduleRejectsInvalidValues(t *testing.T) {
	for _, zone := range []string{"", "Local", "Europe/Nowhere", "../etc/localtime", "/etc/localtime", "UTC+1", "Europe//Warsaw", "Europe/./Warsaw", "./UTC", "UTC/.", "UTC/", ".", "europe/warsaw", "utc", "posix/Europe/Warsaw", "right/Europe/Warsaw", "posixrules", "localtime"} {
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

func TestScheduleAcceptsTheTimeZonesOfGo(t *testing.T) {
	database, err := zip.OpenReader(filepath.Join(build.Default.GOROOT, "lib", "time", "zoneinfo.zip"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	var embedded []string
	for _, file := range database.File {
		if !strings.HasSuffix(file.Name, "/") {
			embedded = append(embedded, file.Name)
		}
	}
	for _, alias := range []string{"UTC", "Etc/GMT+1", "GB-Eire", "US/Pacific"} {
		if !slices.Contains(embedded, alias) {
			t.Errorf("the time zone database of %s lacks %s", runtime.Version(), alias)
		}
	}
	for _, zone := range embedded {
		var s Schedule
		if err := s.SetTimeZone(zone); err != nil || s.zone != zone || s.location == nil {
			t.Errorf("time zone %q of %s = %v; update timezones.txt", zone, runtime.Version(), err)
		}
	}
	for _, zone := range strings.Fields(timeZoneNames) {
		if !slices.Contains(embedded, zone) {
			t.Errorf("%s does not embed the time zone %q; update timezones.txt", runtime.Version(), zone)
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
