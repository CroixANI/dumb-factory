package stats

import (
	"math"
	"time"

	"dumb-factory/internal/fleet"
	"dumb-factory/internal/store"
)

type recording struct {
	slots, commands, changes, phases bool
}

func recordingStarts(repos []fleet.RepositoryStatistics, previous, start, end time.Time) recording {
	ok := recording{true, true, true, true}
	for _, r := range repos {
		first := r.Tasks.FirstRunAt
		worked := first != nil && within(*first, previous, start)
		for _, day := range r.Daily.Days {
			at, err := time.Parse(store.DayLayout, day.Day)
			if err != nil || !within(at, previous, end) {
				continue
			}
			if day.Incomplete {
				return recording{}
			}
			worked = worked || first != nil && at.Before(start)
		}
		for i := range r.Tasks.Tasks {
			t := &r.Tasks.Tasks[i]
			worked = worked || within(t.StartedAt, previous, start) || within(t.EndedAt, previous, start)
		}
		if !worked {
			continue
		}
		since := previous
		if first != nil && first.After(previous) {
			since = *first
		}
		began := func(at *time.Time) bool { return at != nil && !at.IsZero() && !at.After(since) }
		ok.slots = ok.slots && began(r.Daily.SlotTimeStartedAt)
		ok.commands = ok.commands && began(&r.Tasks.CommandTimeStartedAt)
		ok.changes = ok.changes && began(r.Tasks.TestDataStartedAt)
		ok.phases = ok.phases && began(r.Tasks.PhasesStartedAt)
	}
	return ok
}

func (f *Figure) compare(old Figure, share bool) {
	if f.Value == nil || old.Value == nil {
		return
	}
	f.Change = &Change{}
	if *old.Value == 0 {
		return
	}
	diff := *f.Value - *old.Value
	if share {
		f.Change.Points = ptr(diff * 100)
	} else if percent := diff / *old.Value * 100; !math.IsInf(percent, 0) {
		f.Change.Percent = &percent
	}
}

func (r *Results) compare(ok recording, quiet bool) {
	c, b := &r.Current, &r.Previous
	c.CostUSD.Median.compare(b.CostUSD.Median, false)
	c.Tokens.Median.compare(b.Tokens.Median, false)
	c.ReviewRounds.compare(b.ReviewRounds, false)
	c.FirstApproval.compare(b.FirstApproval, true)
	c.Conflicts.compare(b.Conflicts, true)
	c.FailedCI.compare(b.FailedCI, true)
	c.Escalations.compare(b.Escalations, true)
	for phase, sample := range c.Seconds {
		old := b.Seconds[phase]
		switch phase {
		case Delivery, Coding, Review, Fix, ConflictRepair:
		default:
			if !ok.phases {
				continue
			}
		}
		sample.Elapsed.Median.compare(old.Elapsed.Median, false)
		if !quiet || phase != Delivery || ok.phases {
			sample.Adjusted.Median.compare(old.Adjusted.Median, false)
			sample.MedianWhenElapsedPositive.compare(old.MedianWhenElapsedPositive, false)
		}
		c.Seconds[phase] = sample
	}
	if ok.commands {
		c.TestTime.compare(b.TestTime, true)
	}
	if ok.changes {
		c.Changes.Code.compare(b.Changes.Code, true)
		c.Changes.Tests.compare(b.Changes.Tests, true)
		c.Changes.TestData.compare(b.Changes.TestData, true)
		c.Changes.Documentation.compare(b.Changes.Documentation, true)
		c.Changes.Other.compare(b.Changes.Other, true)
	}
	if ok.slots {
		c.Slots.Working.compare(b.Slots.Working, true)
		c.Slots.Waiting.compare(b.Slots.Waiting, true)
		c.Slots.Paused.compare(b.Slots.Paused, true)
		c.Slots.Free.compare(b.Slots.Free, true)
		c.Slots.BlockedOutside.compare(b.Slots.BlockedOutside, true)
		for reason, share := range c.Slots.FreeByReason {
			share.compare(b.Slots.FreeByReason[reason], true)
			c.Slots.FreeByReason[reason] = share
		}
	}
}
