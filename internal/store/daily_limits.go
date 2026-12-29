package store

import (
	"cmp"
	"errors"
	"slices"
	"time"
)

type LimitKey struct {
	Provider string `json:"provider"`
	Group    string `json:"group,omitempty"`
	Window   string `json:"window"`
}

func (k LimitKey) compare(other LimitKey) int {
	if k.Provider != other.Provider {
		return cmp.Compare(k.Provider, other.Provider)
	}
	if k.Group != other.Group {
		return cmp.Compare(k.Group, other.Group)
	}
	return cmp.Compare(k.Window, other.Window)
}

type pendingLimitReading struct {
	entries     []ProviderLimits
	completedAt time.Time
}

type dailyLimitWindow struct {
	LimitKey
	ObservedAt  time.Time  `json:"observed_at"`
	ResetsAt    *time.Time `json:"resets_at,omitempty"`
	Highest     float64    `json:"highest"`
	ResetSeenOn string     `json:"reset_seen_on,omitempty"`
}

func (w *Writer) recordDailyLimits(reading pendingLimitReading) {
	h := &w.daily
	if h.loaded {
		h.recordLimits(reading)
		return
	}
	if len(h.pending) < maxDailyPending {
		h.pending = append(h.pending, reading)
		return
	}
	start, end := reading.entries[0].ObservedAt, reading.completedAt
	if start.After(end) {
		start, end = end, start
	}
	if h.skippedFrom.IsZero() {
		w.warn(errors.New("telemetry daily.json pending limit readings full, marking days incomplete"))
		h.skippedFrom = start
	}
	if start.Before(h.skippedFrom) {
		h.skippedFrom = start
	}
	h.skippedThrough = laterOf(h.skippedThrough, end)
}

func (h *dailyHistory) recordLimits(reading pendingLimitReading) {
	if h.disabled {
		return
	}
	for _, entry := range reading.entries {
		for _, window := range entry.Windows {
			if window.UsedPercent != nil {
				h.recordWindow(entry, window, reading.completedAt)
			}
		}
	}
}

func (h *dailyHistory) recordWindow(entry ProviderLimits, window LimitWindow, completedAt time.Time) {
	key := LimitKey{entry.Provider, entry.Group, window.Kind}
	prev := h.windows[key]
	clockCorrected := prev.ObservedAt.After(completedAt)
	if entry.ObservedAt.Before(prev.ObservedAt) && !clockCorrected {
		return
	}

	day := entry.ObservedAt.UTC().Format(DayLayout)
	sameDay := day == completedAt.UTC().Format(DayLayout)
	if clockCorrected {
		h.clearFutureLimitUse(key, completedAt.UTC().Format(DayLayout))
	}
	newWindow := prev.ResetsAt != nil && window.ResetsAt != nil && window.ResetsAt.Sub(*prev.ResetsAt) > time.Hour
	next := prev
	next.LimitKey, next.ObservedAt = key, entry.ObservedAt
	if newWindow || clockCorrected && next.ResetSeenOn != day {
		next.ResetSeenOn = ""
	}
	if !clockCorrected {
		if newWindow {
			next.Highest = 0
		}
		if window.ResetsAt != nil {
			next.ResetsAt = window.ResetsAt
			if sameDay {
				next.ResetSeenOn = day
			}
		}
	}
	next.Highest = max(next.Highest, *window.UsedPercent)
	h.windows[key] = next
	if !sameDay {
		return
	}

	record := h.day(day)
	i := slices.IndexFunc(record.LimitUse, func(usage DailyLimitUse) bool { return usage.LimitKey == key })
	if i < 0 {
		record.LimitUse = append(record.LimitUse, DailyLimitUse{LimitKey: key, Readings: 1})
		return
	}
	usage := &record.LimitUse[i]
	usage.Readings++
	var increase float64
	switch {
	case clockCorrected:
	case newWindow && prev.ResetSeenOn == day:
		increase = *window.UsedPercent
	case !newWindow:
		increase = max(*window.UsedPercent-prev.Highest, 0)
	}
	if usage.Points != nil {
		increase += *usage.Points
	}
	usage.Points = &increase
}

func (h *dailyHistory) clearFutureLimitUse(key LimitKey, correctedDay string) {
	for day, record := range h.days {
		if day > correctedDay {
			record.LimitUse = slices.DeleteFunc(record.LimitUse, func(usage DailyLimitUse) bool {
				return usage.LimitKey == key
			})
			if len(record.LimitUse) == 0 && !record.Incomplete {
				delete(h.days, day)
			}
		}
	}
}
