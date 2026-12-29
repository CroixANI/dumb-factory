package store

import (
	"math"
	"math/big"
	"strconv"
	"time"
)

const (
	LimitWindow5h     = "5h"
	LimitWindowWeekly = "weekly"
)

const (
	LimitWindow5hSeconds     int64 = 5 * 60 * 60
	LimitWindowWeeklySeconds int64 = 7 * 24 * 60 * 60
)

const (
	minPacePercent         = 10
	maxWindowSeconds int64 = 366 * 24 * 60 * 60
)

type ProviderLimits struct {
	Provider   string        `json:"provider"`
	Group      string        `json:"group,omitempty"`
	Label      string        `json:"label,omitempty"`
	Source     string        `json:"source,omitempty"`
	ObservedAt time.Time     `json:"observed_at"`
	Windows    []LimitWindow `json:"windows"`
}

type LimitWindow struct {
	Kind            string     `json:"kind"`
	UsedPercent     *float64   `json:"used_percent"`
	DurationSeconds int64      `json:"duration_seconds"`
	ResetsAt        *time.Time `json:"resets_at"`
}

type LimitPace struct {
	ElapsedPercent *float64
	AheadOfPace    bool
	LimitAt        *time.Time
	OutOfDate      bool
}

func (w LimitWindow) ElapsedPercent(at time.Time) (float64, bool) {
	elapsed, ok := w.elapsedSeconds(at)
	if !ok {
		return 0, false
	}
	return elapsed / float64(w.DurationSeconds) * 100, true
}

func (w LimitWindow) Pace(observedAt, renderedAt time.Time) LimitPace {
	var pace LimitPace
	if w.ResetsAt == nil {
		return pace
	}
	pace.OutOfDate = !renderedAt.Before(*w.ResetsAt)
	elapsedPercent, ok := w.ElapsedPercent(observedAt)
	if !ok {
		return pace
	}
	pace.ElapsedPercent = &elapsedPercent
	used := validPercent(w.UsedPercent)
	if pace.OutOfDate || elapsedPercent == 0 || used == nil || *used < minPacePercent || *used >= 100 {
		return pace
	}
	start := w.start()
	limitAt := start.Add(projectedDuration(observedAt.Sub(start), *used)).UTC()
	if limitAt.Before(*w.ResetsAt) {
		pace.AheadOfPace, pace.LimitAt = true, &limitAt
	}
	return pace
}

func projectedDuration(elapsed time.Duration, used float64) time.Duration {
	percent, _ := new(big.Rat).SetString(strconv.FormatFloat(used, 'g', -1, 64))
	seconds := big.NewRat(int64(elapsed), int64(time.Second/100))
	seconds.Quo(seconds, percent)
	seconds.Add(seconds, big.NewRat(1, 2))
	whole := new(big.Int).Quo(seconds.Num(), seconds.Denom())
	return time.Duration(whole.Int64()) * time.Second
}

func (w LimitWindow) start() time.Time {
	return w.ResetsAt.Add(-time.Duration(w.DurationSeconds) * time.Second)
}

func (w LimitWindow) elapsedSeconds(at time.Time) (float64, bool) {
	if w.ResetsAt == nil || w.DurationSeconds <= 0 || w.DurationSeconds > maxWindowSeconds {
		return 0, false
	}
	start := w.start()
	if at.Before(start) || at.After(*w.ResetsAt) {
		return 0, false
	}
	return at.Sub(start).Seconds(), true
}

func validPercent(v *float64) *float64 {
	if v == nil || math.IsNaN(*v) || math.IsInf(*v, 0) || *v < 0 {
		return nil
	}
	percent := math.Min(*v, 100)
	return &percent
}

func CloneProviderLimits(in []ProviderLimits) []ProviderLimits {
	out := make([]ProviderLimits, len(in))
	for i, l := range in {
		windows := make([]LimitWindow, len(l.Windows))
		for j, w := range l.Windows {
			w.UsedPercent = validPercent(w.UsedPercent)
			w.ResetsAt = utcPtr(w.ResetsAt)
			windows[j] = w
		}
		l.ObservedAt = l.ObservedAt.UTC()
		l.Windows = windows
		out[i] = l
	}
	return out
}
