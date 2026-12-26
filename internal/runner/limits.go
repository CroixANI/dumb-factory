package runner

import (
	"encoding/json"
	"math"
	"time"
)

const LimitSourceClaudeStream = "claude_rate_limits"

const (
	LimitLength5h     = 5 * time.Hour
	LimitLengthWeekly = 7 * 24 * time.Hour
)

const (
	maxResetUnixSeconds = 253402300799
	maxUtilization      = 2
)

type LimitWindow struct {
	Length      time.Duration
	UsedPercent *float64
	ResetsAt    *time.Time
}

type LimitReading struct {
	Provider   string
	Source     string
	ObservedAt time.Time
	Windows    []LimitWindow
}

type LimitsFunc func(LimitReading)

type claudeLimitWindow struct {
	Utilization *float64 `json:"utilization"`
	ResetsAt    *int64   `json:"resetsAt"`
}

func (w *claudeLimitWindow) valid() bool {
	if w == nil {
		return true
	}
	validShare := w.Utilization == nil || *w.Utilization >= 0 && *w.Utilization <= maxUtilization
	validReset := w.ResetsAt == nil || *w.ResetsAt >= 0 && *w.ResetsAt <= maxResetUnixSeconds
	return validShare && validReset
}

func (w *claudeLimitWindow) window(length time.Duration) LimitWindow {
	out := LimitWindow{Length: length}
	if w.Utilization != nil {
		percent := math.Min(math.Round(*w.Utilization*1e6)/1e4, 100)
		out.UsedPercent = &percent
	}
	if w.ResetsAt != nil && *w.ResetsAt > 0 {
		reset := time.Unix(*w.ResetsAt, 0).UTC()
		out.ResetsAt = &reset
	}
	return out
}

func decodeClaudeLimits(b []byte) ([]LimitWindow, bool) {
	var ev struct {
		Info struct {
			Windows struct {
				FiveHour *claudeLimitWindow `json:"five_hour"`
				SevenDay *claudeLimitWindow `json:"seven_day"`
			} `json:"unifiedWindows"`
		} `json:"rate_limit_info"`
	}
	if json.Unmarshal(b, &ev) != nil {
		return nil, false
	}
	var windows []LimitWindow
	measured := false
	for _, reported := range []struct {
		window *claudeLimitWindow
		length time.Duration
	}{
		{ev.Info.Windows.FiveHour, LimitLength5h},
		{ev.Info.Windows.SevenDay, LimitLengthWeekly},
	} {
		if !reported.window.valid() {
			return nil, false
		}
		if reported.window == nil {
			continue
		}
		windows = append(windows, reported.window.window(reported.length))
		measured = measured || reported.window.Utilization != nil
	}
	return windows, measured
}
