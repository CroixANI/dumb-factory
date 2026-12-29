package stats

import (
	"cmp"
	"math/big"
	"slices"
	"strconv"
	"time"

	"dumb-factory/internal/fleet"
	"dumb-factory/internal/store"
)

const (
	minSignalTasks   = 10
	minCostFactor    = 1.3
	minPhaseFactor   = 1.5
	minPhaseIncrease = 5 * time.Minute
	approvalFloor    = 0.75
	minRoundIncrease = 0.5
	maxReadingAge    = 30 * time.Minute
	minRunning       = 24 * time.Hour
	minNoTasks       = 0.30
	minBlocked       = 0.20
	minOutcomeShare  = 0.10
	minTestShare     = 0.40
	minCompleteShare = 0.50
)

type SignalKind string

const (
	CostPerTask         SignalKind = "cost"
	PhaseTime           SignalKind = "phase"
	FirstRoundApprovals SignalKind = "approvals"
	ReviewRounds        SignalKind = "rounds"
	WeeklyPace          SignalKind = "weekly"
	NoEligibleTasks     SignalKind = "no_tasks"
	BlockedByMerges     SignalKind = "blocked_by_merge"
	Conflicts           SignalKind = "conflicts"
	FailedCI            SignalKind = "failed_ci"
	Escalations         SignalKind = "escalations"
	TestTime            SignalKind = "tests"
)

type Signal struct {
	Kind              SignalKind
	Phase             Phase
	Current, Previous Figure
	Threshold         float64
	Steps             Coverage
	Repository        string
	Slots             SlotTime
	Forecast          *LimitForecast
}

type LimitForecast struct {
	Provider, Group               string
	UsedPercent                   float64
	ObservedAt, LimitAt, ResetsAt time.Time
}

func (r *Report) findSignals(repos []fleet.RepositoryStatistics, now time.Time) {
	c, p := &r.Current, &r.Previous
	r.comparison(CostPerTask, "", c.CostUSD.Median, p.CostUSD.Median)
	for _, phase := range []Phase{Coding, Review, Fix, ConflictRepair, LimitPause, AfterReady, CI, Merge} {
		r.comparison(PhaseTime, phase, c.Seconds[phase].MedianWhenElapsedPositive, p.Seconds[phase].MedianWhenElapsedPositive)
	}
	r.comparison(FirstRoundApprovals, "", c.FirstApproval, p.FirstApproval)
	r.comparison(ReviewRounds, "", c.ReviewRounds, p.ReviewRounds)
	r.weeklySignals(repos, now)
	for _, row := range r.Repositories {
		s := row.Current.Slots
		r.slotSignal(NoEligibleTasks, row.Name, s.FreeByReason["no_tasks"], s.Elapsed, minNoTasks)
		r.slotSignal(BlockedByMerges, row.Name, s.BlockedOutside, s.Outside, minBlocked)
	}
	r.taskShare(Conflicts, c.Conflicts, minOutcomeShare, Coverage{})
	r.taskShare(FailedCI, c.FailedCI, minOutcomeShare, Coverage{})
	r.taskShare(Escalations, c.Escalations, minOutcomeShare, Coverage{})
	if float64(c.TestTime.Counted) >= minCompleteShare*float64(c.TestTime.Total) {
		tests := c.TestTime
		tests.Coverage = c.TestTasks
		r.taskShare(TestTime, tests, minTestShare, c.TestTime.Coverage)
	}
}

func decimal(value float64) *big.Rat {
	r, _ := new(big.Rat).SetString(strconv.FormatFloat(value, 'g', -1, 64))
	return r
}

func (r *Report) comparison(kind SignalKind, phase Phase, current, previous Figure) {
	if current.Change == nil || current.Counted < minSignalTasks || previous.Counted < minSignalTasks {
		return
	}
	r.SignalsAvailable = true
	value, before := current.exact, previous.exact
	var threshold big.Rat
	var show bool
	switch kind {
	case CostPerTask:
		show = value.Cmp(threshold.Mul(before, decimal(minCostFactor))) >= 0
	case PhaseTime:
		show = value.Cmp(threshold.Mul(before, decimal(minPhaseFactor))) >= 0 &&
			value.Cmp(threshold.Add(before, decimal(minPhaseIncrease.Seconds()))) >= 0
	case FirstRoundApprovals:
		show = value.Cmp(decimal(approvalFloor)) < 0 && value.Cmp(before) < 0
	case ReviewRounds:
		show = value.Cmp(threshold.Add(before, decimal(minRoundIncrease))) >= 0
	}
	if show {
		r.Signals = append(r.Signals, Signal{Kind: kind, Phase: phase, Current: current, Previous: previous})
	}
}

func (r *Report) taskShare(kind SignalKind, current Figure, threshold float64, steps Coverage) {
	if current.Counted < minSignalTasks || current.Value == nil {
		return
	}
	r.SignalsAvailable = true
	if current.exact.Cmp(decimal(threshold)) >= 0 {
		r.Signals = append(r.Signals, Signal{Kind: kind, Current: current, Threshold: threshold, Steps: steps})
	}
}

func (r *Report) slotSignal(kind SignalKind, name string, share Figure, slots SlotTime, threshold float64) {
	if slots.Running == nil || *slots.Running < minRunning || share.Value == nil {
		return
	}
	r.SignalsAvailable = true
	if share.exact.Cmp(decimal(threshold)) >= 0 {
		r.Signals = append(r.Signals, Signal{Kind: kind, Repository: name, Current: share, Threshold: threshold, Slots: slots})
	}
}

func (r *Report) weeklySignals(repos []fleet.RepositoryStatistics, now time.Time) {
	type group struct{ provider, name string }
	newest := make(map[group]store.ProviderLimits)
	for _, repo := range repos {
		for _, reading := range repo.Limits {
			key := group{reading.Provider, reading.Group}
			if !reading.ObservedAt.After(now) && reading.ObservedAt.After(newest[key].ObservedAt) {
				newest[key] = reading
			}
		}
	}
	var forecasts []LimitForecast
	for _, reading := range newest {
		if now.Sub(reading.ObservedAt) > maxReadingAge {
			continue
		}
		for _, w := range reading.Windows {
			if w.Kind != store.LimitWindowWeekly || w.UsedPercent == nil {
				continue
			}
			pace := w.Pace(reading.ObservedAt, now)
			if pace.ElapsedPercent == nil || pace.OutOfDate {
				continue
			}
			r.SignalsAvailable = true
			if pace.AheadOfPace && pace.LimitAt != nil {
				forecasts = append(forecasts, LimitForecast{reading.Provider, reading.Group, *w.UsedPercent, reading.ObservedAt, *pace.LimitAt, *w.ResetsAt})
			}
		}
	}
	slices.SortFunc(forecasts, func(a, b LimitForecast) int {
		if a.Provider != b.Provider {
			return cmp.Compare(a.Provider, b.Provider)
		}
		return cmp.Compare(a.Group, b.Group)
	})
	for i := range forecasts {
		r.Signals = append(r.Signals, Signal{Kind: WeeklyPace, Forecast: &forecasts[i]})
	}
}
