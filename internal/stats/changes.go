package stats

import (
	"math"

	"dumb-factory/internal/store"
)

type ChangeMix struct {
	Code, Tests, TestData, Documentation, Other Figure
}

type lineTotals struct {
	groups   [5]uint64
	total    uint64
	tasks    int
	overflow bool
}

func (l *lineTotals) add(size *store.ChangeSize) {
	if size == nil || size.TestData == nil {
		return
	}
	groups := [...]store.LineCounts{size.Code, size.Tests, *size.TestData, size.Documentation, size.Other}
	var total uint64
	for _, g := range groups {
		if g.Added > math.MaxUint64-g.Deleted || total > math.MaxUint64-(g.Added+g.Deleted) {
			return
		}
		total += g.Added + g.Deleted
	}
	if l.total > math.MaxUint64-total {
		l.overflow = true
		return
	}
	l.total += total
	l.tasks++
	for i, g := range groups {
		l.groups[i] += g.Added + g.Deleted
	}
}

func (l *lineTotals) shares(tasks int) ChangeMix {
	coverage := Coverage{l.tasks, tasks}
	share := func(i int) Figure {
		if l.overflow {
			return Figure{Coverage: coverage}
		}
		return ratio(float64(l.groups[i]), float64(l.total), coverage)
	}
	return ChangeMix{share(0), share(1), share(2), share(3), share(4)}
}

type commandTotals struct {
	steps           Coverage
	tasks           int
	tests, duration int64
}

func (c *commandTotals) add(commands []store.TaskCommandStep) {
	before := c.steps.Counted
	for _, step := range commands {
		if step.StageID != "implementation" && step.StageID != "fix" {
			continue
		}
		c.steps.Total++
		times := step.CommandTime
		if times == nil || times.Partial || step.DurationMS == nil || *step.DurationMS < 0 || times.TestCommands < 0 {
			continue
		}
		measured := addCount(addCount(times.TestsMS, times.ChecksMS), times.OtherMS)
		if measured < 0 || measured > *step.DurationMS {
			continue
		}
		c.steps.Counted++
		c.tests = addCount(c.tests, times.TestsMS)
		c.duration = addCount(c.duration, *step.DurationMS)
	}
	if c.steps.Counted > before {
		c.tasks++
	}
}

func (c *commandTotals) share() Figure {
	return signalRatio(c.tests, c.duration, c.steps)
}
