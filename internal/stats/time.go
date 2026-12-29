package stats

import (
	"math/big"
	"slices"
	"time"

	"dumb-factory/internal/store"
)

type Phase string

const (
	Delivery       Phase = "delivery"
	Coding         Phase = "coding"
	Review         Phase = "review"
	Fix            Phase = "fix"
	ConflictRepair Phase = "conflict_repair"
	LimitPause     Phase = "limit_pause"
	AfterReady     Phase = "after_ready"
	Other          Phase = "other"
	CI             Phase = "ci"
	Merge          Phase = "merge"
	HumanWait      Phase = "human_wait"
)

type TimeStats struct {
	Elapsed, Adjusted         Distribution
	MedianWhenElapsedPositive Figure
}

type timeSample struct {
	elapsed, adjusted []float64
	positive          []time.Duration
}

func (s *timeSample) add(elapsed, adjusted time.Duration) {
	if elapsed < 0 {
		return
	}
	s.elapsed = append(s.elapsed, elapsed.Seconds())
	if adjusted < 0 {
		return
	}
	s.adjusted = append(s.adjusted, adjusted.Seconds())
	if elapsed > 0 {
		s.positive = append(s.positive, adjusted)
	}
}

func (s *timeSample) positiveMedian(total int) Figure {
	n := len(s.positive)
	f := Figure{Coverage: Coverage{n, total}}
	if n > 0 {
		slices.Sort(s.positive)
		a, b := s.positive[(n-1)/2], s.positive[n/2]
		f.Value = ptr(a.Seconds() + (b.Seconds()-a.Seconds())/2)
		f.exact = new(big.Rat).Add(big.NewRat(int64(a), int64(2*time.Second)), big.NewRat(int64(b), int64(2*time.Second)))
	}
	return f
}

func (q Query) quiet() bool {
	const day = 24 * time.Hour
	return q.QuietStart != q.QuietEnd && q.QuietStart >= 0 && q.QuietStart < day && q.QuietEnd >= 0 && q.QuietEnd < day
}

func (q Query) overlap(start, end time.Time) time.Duration {
	if !q.quiet() {
		return 0
	}
	var total time.Duration
	for at := start.In(q.Location); at.Before(end); {
		h, m, s := at.Clock()
		clock := time.Duration(h)*time.Hour + time.Duration(m)*time.Minute + time.Duration(s)*time.Second + time.Duration(at.Nanosecond())
		inside := clock >= q.QuietStart && clock < q.QuietEnd
		if q.QuietStart > q.QuietEnd {
			inside = clock >= q.QuietStart || clock < q.QuietEnd
		}
		boundary := q.QuietStart
		if inside {
			boundary = q.QuietEnd
		}
		if boundary <= clock {
			boundary += 24 * time.Hour
		}
		next := at.Add(boundary - clock)
		if _, change := at.ZoneBounds(); change.After(at) && change.Before(next) {
			next = change
		}
		if end.Before(next) {
			next = end
		}
		if inside {
			total += next.Sub(at)
		}
		at = next
	}
	return total
}

const unknown time.Duration = -1

type waits struct {
	human, deliveryCut, readyCut, mergeCut time.Duration
}

func (q Query) taskWaits(t *store.TaskRecord) waits {
	p := t.Phases
	var w waits
	last := t.StartedAt
	for _, span := range p.HumanWaits {
		if span.Start.Before(last) || span.End.Before(span.Start) || span.End.After(t.EndedAt) ||
			span.Reason != store.WaitMerge && span.Reason != store.WaitEscalation {
			if !q.quiet() {
				return waits{human: unknown}
			}
			return waits{unknown, unknown, unknown, unknown}
		}
		last = span.End
		w.human += span.End.Sub(span.Start)
		cut := q.overlap(span.Start, span.End)
		w.deliveryCut += cut
		if span.Reason == store.WaitMerge {
			w.readyCut += cut
			if span.Final {
				w.mergeCut += cut
			}
		}
	}
	for _, span := range p.UnknownWaits {
		w.human = unknown
		if !q.quiet() {
			continue
		}
		if span.Start != nil && span.End != nil && !span.Start.IsZero() && !span.End.Before(*span.Start) &&
			!span.Start.Before(t.StartedAt) && !span.End.After(t.EndedAt) && q.overlap(*span.Start, *span.End) == 0 {
			continue
		}
		w.deliveryCut = unknown
		if span.Reason != store.WaitEscalation && span.Reason != store.WaitDraft {
			w.readyCut = unknown
		}
	}
	return w
}

func adjusted(d, cut time.Duration) time.Duration {
	if cut < 0 || cut > d {
		return unknown
	}
	return d - cut
}

func (s *taskSamples) times(t *store.TaskRecord, q Query) (time.Duration, time.Duration) {
	elapsed := t.EndedAt.Sub(t.StartedAt)
	if t.StartedAt.IsZero() || elapsed < 0 || !t.StartedAt.Add(elapsed).Equal(t.EndedAt) {
		return unknown, unknown
	}
	p := t.Phases
	if p == nil || !validPhases(p, elapsed) {
		outside := elapsed
		if q.quiet() {
			outside = unknown
		}
		s.timesByPhase[Delivery].add(elapsed, outside)
		return elapsed, outside
	}
	w := q.taskWaits(t)
	outside := adjusted(elapsed, w.deliveryCut)
	s.timesByPhase[Delivery].add(elapsed, outside)
	s.timesByPhase[HumanWait].add(w.human, adjusted(w.human, w.deliveryCut))
	s.timesByPhase[Coding].add(p.Coding, p.Coding)
	s.timesByPhase[Review].add(p.Review, p.Review)
	s.timesByPhase[Fix].add(p.Fix, p.Fix)
	s.timesByPhase[ConflictRepair].add(p.ConflictRepair, p.ConflictRepair)
	s.timesByPhase[Other].add(p.Other, p.Other)
	if !p.LimitPauseUnknown {
		s.timesByPhase[LimitPause].add(p.LimitPause, p.LimitPause)
	}
	if !p.AfterReadyUnknown {
		s.timesByPhase[AfterReady].add(p.AfterReady, adjusted(p.AfterReady, w.readyCut))
	}
	if split := p.FinalWait; split != nil && split.CI >= 0 && split.Merge >= 0 && split.Merge <= p.AfterReady-split.CI {
		s.timesByPhase[CI].add(split.CI, split.CI)
		s.timesByPhase[Merge].add(split.Merge, adjusted(split.Merge, w.mergeCut))
	}
	return elapsed, outside
}

func validPhases(p *store.TaskPhases, remaining time.Duration) bool {
	for _, d := range []time.Duration{p.Coding, p.Review, p.Fix, p.ConflictRepair, p.LimitPause, p.AfterReady, p.Other} {
		if d < 0 || d > remaining {
			return false
		}
		remaining -= d
	}
	return remaining == 0
}
