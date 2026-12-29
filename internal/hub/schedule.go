package hub

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

var quietHoursPattern = regexp.MustCompile(`^((?:[01]\d|2[0-3]):[0-5]\d)-((?:[01]\d|2[0-3]):[0-5]\d)$`)

type Schedule struct {
	zone                 string
	location             *time.Location
	quietStart, quietEnd time.Duration
	quietHours           string
}

func (s *Schedule) SetTimeZone(name string) error {
	irregular := slices.ContainsFunc(strings.Split(name, "/"), func(part string) bool { return part == "" || part == "." })
	if irregular || name == "Local" {
		return errors.New("use an IANA time zone name such as Europe/Warsaw")
	}
	location, err := time.LoadLocation(name)
	if err != nil {
		return fmt.Errorf("use an IANA time zone name such as Europe/Warsaw: %w", err)
	}
	s.zone, s.location = name, location
	return nil
}

func (s *Schedule) SetQuietHours(value string) error {
	ends := quietHoursPattern.FindStringSubmatch(value)
	if ends == nil {
		return errors.New("use two 24-hour clock times such as 22:00-08:00")
	}
	if ends[1] == ends[2] {
		return errors.New("the start and the end must differ")
	}
	s.quietStart, s.quietEnd = clockTime(ends[1]), clockTime(ends[2])
	s.quietHours = ends[1] + "–" + ends[2]
	return nil
}

func clockTime(clock string) time.Duration {
	number := func(i int) time.Duration { return time.Duration(clock[i]-'0')*10 + time.Duration(clock[i+1]-'0') }
	return number(0)*time.Hour + number(3)*time.Minute
}

func (s Schedule) timeZone() *time.Location {
	if s.location == nil {
		return time.Local
	}
	return s.location
}

func (s Schedule) zoneText(at time.Time) string {
	name := s.zone
	if name == "" {
		name = "server time"
	}
	return name + ", UTC" + at.In(s.timeZone()).Format("-07:00")
}
