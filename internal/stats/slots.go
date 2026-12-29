package stats

import (
	"math/bits"
	"slices"
	"time"

	"dumb-factory/internal/store"
)

type SlotUse struct {
	Hours                          Coverage
	IncompleteDays                 []string
	Working, Waiting, Paused, Free Figure
	FreeByReason                   map[string]Figure
	Elapsed, Outside               SlotTime
	BlockedOutside                 Figure
}

type SlotTime struct {
	Running, Total, Waiting, BlockedByMerge *time.Duration
	Estimated                               bool
}

type slotTotals struct {
	hours                 Coverage
	incomplete            map[string]bool
	working, paused, free int64
	reasons               map[string]int64
	elapsed, outside      slotTime
}

type slotTime struct {
	running, total, waiting, blocked int64
	estimated                        bool
}

func (s *slotTotals) add(h store.DailyHour, day time.Time, q Query) {
	if h.Hour < 0 || h.Hour >= 24 || h.RunningNS <= 0 {
		return
	}
	at := day.Add(time.Duration(h.Hour) * time.Hour)
	if at.After(q.Now) {
		return
	}
	var free int64
	for _, ns := range h.FreeByReason {
		free = addCount(free, ns)
	}
	total := addCount(addCount(h.WorkingNS, h.WaitingNS), addCount(h.PausedNS, free))
	if total < 0 {
		return
	}
	s.hours.Counted++
	s.working = addCount(s.working, h.WorkingNS)
	s.paused = addCount(s.paused, h.PausedNS)
	s.free = addCount(s.free, free)
	if s.reasons == nil {
		s.reasons = map[string]int64{"paused": 0, "pr_limit": 0, "blocked_by_merge": 0, "unknown": 0, "blocked": 0, "no_tasks": 0}
	}
	for reason, ns := range h.FreeByReason {
		s.reasons[reason] = addCount(s.reasons[reason], ns)
	}
	s.elapsed.add(h, total, time.Hour)
	s.outside.add(h, total, time.Hour-q.overlap(at, at.Add(time.Hour)))
}

func (s *slotTime) add(h store.DailyHour, total int64, portion time.Duration) {
	scale := func(ns int64) int64 {
		if portion == time.Hour {
			return ns
		}
		hi, lo := bits.Mul64(uint64(ns), uint64(portion))
		scaled, _ := bits.Div64(hi, lo, uint64(time.Hour))
		return int64(scaled)
	}
	s.estimated = s.estimated || portion > 0 && portion < time.Hour
	s.running = addCount(s.running, scale(h.RunningNS))
	s.total = addCount(s.total, scale(total))
	s.waiting = addCount(s.waiting, scale(h.WaitingNS))
	s.blocked = addCount(s.blocked, scale(h.FreeByReason["blocked_by_merge"]))
}

func (s slotTime) result() SlotTime {
	duration := func(ns int64) *time.Duration {
		if ns < 0 {
			return nil
		}
		return ptr(time.Duration(ns))
	}
	return SlotTime{duration(s.running), duration(s.total), duration(s.waiting), duration(s.blocked), s.estimated}
}

func (s *slotTotals) result() SlotUse {
	share := func(ns int64) Figure { return ratio(float64(ns), float64(s.elapsed.total), s.hours) }
	out := SlotUse{
		Hours: s.hours, Working: share(s.working), Waiting: share(s.elapsed.waiting), Paused: share(s.paused), Free: share(s.free),
		FreeByReason:   make(map[string]Figure),
		BlockedOutside: signalRatio(s.outside.blocked, s.outside.total, s.hours),
	}
	if s.hours.Counted > 0 {
		out.Elapsed = s.elapsed.result()
		out.Outside = s.outside.result()
	}
	for reason, ns := range s.reasons {
		out.FreeByReason[reason] = signalRatio(ns, s.elapsed.total, s.hours)
	}
	for day := range s.incomplete {
		out.IncompleteDays = append(out.IncompleteDays, day)
	}
	slices.Sort(out.IncompleteDays)
	return out
}
