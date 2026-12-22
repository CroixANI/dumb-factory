package config

import (
	"errors"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

const maxSetupPollSeconds = min(math.MaxInt, 9_223_372_036)

func TestValidPollInterval(t *testing.T) {
	for _, tc := range []struct {
		seconds int64
		want    bool
	}{
		{-1, false},
		{0, false},
		{1, true},
		{maxSetupPollSeconds, true},
		{maxSetupPollSeconds + 1, false},
	} {
		if tc.seconds > math.MaxInt {
			continue
		}
		if got := validPollInterval(int(tc.seconds)); got != tc.want {
			t.Errorf("validPollInterval(%d) = %t, want %t", tc.seconds, got, tc.want)
		}
	}
}

func TestRunSetupRejectsNonPositivePollInterval(t *testing.T) {
	for _, raw := range []string{"0", "-1"} {
		t.Run(raw, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.json")
			input := strings.NewReader("o/r\nclaude\nskill.md\n\n" + raw + "\n\n")
			cfg, err := runSetup(path, input)
			want := "invalid poll interval " + strconv.Quote(raw)
			if cfg != nil || err == nil || err.Error() != want {
				t.Errorf("runSetup = (%+v, %v), want nil config and %q", cfg, err, want)
			}
			if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("stat after rejected poll interval = %v, want no config file", err)
			}
		})
	}
}

func TestRunSetupMaxPollInterval(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	input := strings.NewReader("o/r\nclaude\nskill.md\n\n" + strconv.Itoa(maxSetupPollSeconds) + "\n\n")
	cfg, err := runSetup(path, input)
	if err != nil || cfg == nil || cfg.PollInterval != maxSetupPollSeconds {
		t.Fatalf("runSetup = (%+v, %v), want poll_interval %d", cfg, err, maxSetupPollSeconds)
	}
	saved, err := Load(path)
	if err != nil || saved == nil || saved.PollInterval != maxSetupPollSeconds {
		t.Fatalf("Load = (%+v, %v), want poll_interval %d", saved, err, maxSetupPollSeconds)
	}
}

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
