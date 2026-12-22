package config

import (
	"math"
	"testing"
	"time"
)

func TestPollDuration(t *testing.T) {
	for _, tc := range []struct {
		seconds int64
		want    time.Duration
	}{
		{-1, 30 * time.Second},
		{0, 30 * time.Second},
		{1, time.Second},
		{45, 45 * time.Second},
		{9_223_372_036, 9_223_372_036 * time.Second},
		{9_223_372_037, 0},
		{18_446_744_074, 0},
		{math.MaxInt64, 0},
	} {
		if tc.seconds > math.MaxInt {
			continue
		}
		cfg := Config{PollInterval: int(tc.seconds)}
		got, err := cfg.PollDuration()
		if got != tc.want || (err != nil) != (tc.want == 0) {
			t.Errorf("poll_interval %d: got (%v, %v), want duration %v, error %t", tc.seconds, got, err, tc.want, tc.want == 0)
		}
	}
}
