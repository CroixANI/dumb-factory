package store

import (
	"maps"
	"sort"
	"time"
)

type DailyHour struct {
	Hour         int              `json:"hour"`
	RunningNS    int64            `json:"running_ns,omitempty"`
	WorkingNS    int64            `json:"working_slot_ns,omitempty"`
	WaitingNS    int64            `json:"waiting_merge_slot_ns,omitempty"`
	PausedNS     int64            `json:"paused_slot_ns,omitempty"`
	FreeByReason map[string]int64 `json:"free_slot_ns_by_reason,omitempty"`
}

func (d *DailyHour) add(other DailyHour) {
	d.RunningNS += other.RunningNS
	d.WorkingNS += other.WorkingNS
	d.WaitingNS += other.WaitingNS
	d.PausedNS += other.PausedNS
	if d.FreeByReason == nil && len(other.FreeByReason) > 0 {
		d.FreeByReason = make(map[string]int64, len(other.FreeByReason))
	}
	for reason, duration := range other.FreeByReason {
		d.FreeByReason[reason] += duration
	}
}

type slotCounts struct {
	working int64
	waiting int64
	paused  int64
	free    int64
}

func (w *Writer) updateSlotCounts(freeAllowed bool) {
	var active []RunSummary
	for _, rs := range w.runs {
		r := &rs.sum
		if r.Status == StatusRunning && r.CurrentSlot() > 0 && r.CurrentSlot() <= w.opts.Slots {
			active = append(active, *r)
		}
	}
	sort.Slice(active, func(i, j int) bool { return activeRunLess(&active[i], &active[j]) })
	snap := &Snapshot{
		Active: active, Availability: buildAvailability(nil, w.providers, nil, w.startedAt, active),
	}
	state := buildState(FactoryState{Slots: w.opts.Slots}, snap, nil)
	var counts slotCounts
	for _, slot := range state.SlotActivity {
		switch {
		case !slot.Busy:
			if freeAllowed {
				counts.free++
			}
		case slot.PausedBy != "":
			counts.paused++
		case slot.Stage == StageWaitingMerge:
			counts.waiting++
		default:
			counts.working++
		}
	}
	w.slotCounts = counts
}

func (w *Writer) advanceSlotTime(at time.Time) {
	if w.opts.Continuous && !at.IsZero() && !w.daily.disabled {
		w.recordSlotSample(at, at.Sub(w.slotAt))
	}
}

func (w *Writer) recordSlotSample(at time.Time, elapsed time.Duration) {
	from := w.slotAt.UTC()
	w.slotAt = at
	if elapsed <= 0 || elapsed > time.Minute {
		return
	}
	nextHour := from.Truncate(time.Hour).Add(time.Hour)
	first := min(elapsed, nextHour.Sub(from))
	w.daily.addSlotTime(from, first, w.slotCounts)
	if elapsed > first {
		w.daily.addSlotTime(nextHour, elapsed-first, w.slotCounts)
	}
}

func (h *dailyHistory) addSlotTime(at time.Time, elapsed time.Duration, counts slotCounts) {
	at = at.UTC()
	key := at.Format(DayLayout)
	hour := h.slotHour(key, at.Hour())
	ns := elapsed.Nanoseconds()
	hour.RunningNS += ns
	hour.WorkingNS += counts.working * ns
	hour.WaitingNS += counts.waiting * ns
	hour.PausedNS += counts.paused * ns
	if counts.free > 0 {
		if hour.FreeByReason == nil {
			hour.FreeByReason = make(map[string]int64)
		}
		hour.FreeByReason["unknown"] += counts.free * ns
	}
	if len(h.slotDays) > dailyDays {
		oldest := key
		for date := range h.slotDays {
			oldest = min(oldest, date)
		}
		delete(h.slotDays, oldest)
	}
}

func (h *dailyHistory) slotHour(day string, hour int) *DailyHour {
	hours := h.slotDays[day]
	if hours == nil {
		hours = &[24]DailyHour{}
		h.slotDays[day] = hours
	}
	record := &hours[hour]
	record.Hour = hour
	return record
}

func recordedSlotHours(hours *[24]DailyHour) []DailyHour {
	var records []DailyHour
	for _, hour := range hours {
		if hour.RunningNS > 0 {
			hour.FreeByReason = maps.Clone(hour.FreeByReason)
			records = append(records, hour)
		}
	}
	return records
}
