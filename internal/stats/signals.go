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
	MinSignalTasks   = 10
	MinCostFactor    = 1.3
	MinPhaseFactor   = 1.5
	MinPhaseIncrease = 5 * time.Minute
	ApprovalFloor    = 0.75
	MinRoundIncrease = 0.5
	maxReadingAge    = fleet.MaxLimitAge
	MinRunning       = 24 * time.Hour
	MinNoTasks       = 0.30
	MinBlocked       = 0.20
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
	State             SignalState
}

type SignalState string

const (
	SignalFired        SignalState = "fired"
	SignalWithin       SignalState = "within"
	SignalInsufficient SignalState = "insufficient"
)

type LimitForecast struct {
	Provider, Group               string
	UsedPercent, ElapsedPercent   float64
	ObservedAt, LimitAt, ResetsAt time.Time
}

func (f LimitForecast) UsedUp() bool { return f.UsedPercent >= 100 }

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
		r.slotSignal(NoEligibleTasks, row.Name, s.FreeByReason["no_tasks"], s.Elapsed, MinNoTasks)
		r.slotSignal(BlockedByMerges, row.Name, s.BlockedOutside, s.Outside, MinBlocked)
	}
	r.taskShare(Signal{Kind: Conflicts, Current: c.Conflicts, Threshold: minOutcomeShare}, true)
	r.taskShare(Signal{Kind: FailedCI, Current: c.FailedCI, Threshold: minOutcomeShare}, true)
	r.taskShare(Signal{Kind: Escalations, Current: c.Escalations, Threshold: minOutcomeShare}, true)
	tests := c.TestTime
	tests.Coverage = c.TestTasks
	complete := float64(c.TestTime.Counted) >= minCompleteShare*float64(c.TestTime.Total)
	r.taskShare(Signal{Kind: TestTime, Current: tests, Threshold: minTestShare, Steps: c.TestTime.Coverage}, complete)
}

func (r *Report) check(s Signal, enough, fired bool) {
	switch {
	case !enough:
		s.State = SignalInsufficient
	case fired:
		s.State = SignalFired
		r.Signals = append(r.Signals, s)
	default:
		s.State = SignalWithin
	}
	r.SignalsAvailable = r.SignalsAvailable || enough
	r.Checks = append(r.Checks, s)
}

func decimal(value float64) *big.Rat {
	r, _ := new(big.Rat).SetString(strconv.FormatFloat(value, 'g', -1, 64))
	return r
}

func (r *Report) comparison(kind SignalKind, phase Phase, current, previous Figure) {
	s := Signal{Kind: kind, Phase: phase, Current: current, Previous: previous}
	enough := current.Change != nil && current.Counted >= MinSignalTasks && previous.Counted >= MinSignalTasks
	fired := false
	if previous.exact != nil {
		threshold := comparisonThreshold(kind, previous.exact)
		s.Threshold, _ = threshold.Float64()
		if enough {
			order := current.exact.Cmp(threshold)
			fired = order >= 0
			if kind == FirstRoundApprovals {
				fired = order < 0
			}
		}
	}
	r.check(s, enough, fired)
}

func comparisonThreshold(kind SignalKind, before *big.Rat) *big.Rat {
	threshold := new(big.Rat)
	switch kind {
	case CostPerTask:
		return threshold.Mul(before, decimal(MinCostFactor))
	case FirstRoundApprovals:
		if floor := decimal(ApprovalFloor); before.Cmp(floor) > 0 {
			return floor
		}
		return threshold.Set(before)
	case ReviewRounds:
		return threshold.Add(before, decimal(MinRoundIncrease))
	default:
		threshold.Mul(before, decimal(MinPhaseFactor))
		if raised := new(big.Rat).Add(before, decimal(MinPhaseIncrease.Seconds())); raised.Cmp(threshold) > 0 {
			return raised
		}
		return threshold
	}
}

func (r *Report) taskShare(s Signal, complete bool) {
	enough := complete && s.Current.Counted >= MinSignalTasks && s.Current.Value != nil
	r.check(s, enough, enough && s.Current.exact.Cmp(decimal(s.Threshold)) >= 0)
}

func (r *Report) slotSignal(kind SignalKind, name string, share Figure, slots SlotTime, threshold float64) {
	enough := slots.Running != nil && *slots.Running >= MinRunning && share.Value != nil
	r.check(Signal{Kind: kind, Repository: name, Current: share, Threshold: threshold, Slots: slots}, enough, enough && share.exact.Cmp(decimal(threshold)) >= 0)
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
	groups := make([]group, 0, len(newest))
	for key := range newest {
		groups = append(groups, key)
	}
	slices.SortFunc(groups, func(a, b group) int {
		if a.provider != b.provider {
			return cmp.Compare(a.provider, b.provider)
		}
		return cmp.Compare(a.name, b.name)
	})
	for _, key := range groups {
		reading := newest[key]
		for _, w := range reading.Windows {
			if w.Kind != store.LimitWindowWeekly || w.UsedPercent == nil {
				continue
			}
			forecast := &LimitForecast{Provider: reading.Provider, Group: reading.Group, UsedPercent: *w.UsedPercent, ObservedAt: reading.ObservedAt}
			pace := w.Pace(reading.ObservedAt, now)
			enough := now.Sub(reading.ObservedAt) <= maxReadingAge && pace.ElapsedPercent != nil && !pace.OutOfDate
			if w.ResetsAt != nil {
				forecast.ResetsAt = *w.ResetsAt
			}
			if pace.ElapsedPercent != nil {
				forecast.ElapsedPercent = *pace.ElapsedPercent
			}
			if pace.LimitAt != nil {
				forecast.LimitAt = *pace.LimitAt
			}
			r.check(Signal{Kind: WeeklyPace, Forecast: forecast}, enough, forecast.UsedUp() || pace.LimitAt != nil)
		}
	}
}
