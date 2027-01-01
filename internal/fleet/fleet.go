package fleet

import (
	"math"
	"slices"
	"strings"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/store"
)

const (
	SignalTimeout = 60 * time.Second
	MaxLimitAge   = 30 * time.Minute
)

type State string

const (
	StateActive   State = "active"
	StateStopping State = "stopping"
	StateStopped  State = "stopped"
	StateNoSignal State = "no signal"
	StateUnknown  State = "unknown"
)

func (s State) Live() bool { return s == StateActive || s == StateStopping }

type SlotStatus string

const (
	SlotWorking SlotStatus = "working"
	SlotWaiting SlotStatus = "waiting"
	SlotFree    SlotStatus = "free"
)

type Slots struct {
	Statuses []SlotStatus
	Working  int
	Waiting  int
	Free     int
}

func (s Slots) Busy() int { return s.Working + s.Waiting }

func (s Slots) Capacity() int { return len(s.Statuses) }

type OutsideWork struct {
	Kind         string
	WaitingMerge bool
}

type Pause struct {
	Provider    string
	Groups      []string
	NextAttempt *time.Time
}

type Repository struct {
	Name           string
	Folder         string
	State          State
	HeartbeatAt    time.Time
	StartedAt      *time.Time
	StoppingSince  *time.Time
	DashboardAddr  string
	ReportPath     string
	Slots          Slots
	Outside        []OutsideWork
	WaitingPRs     int
	OwnerPRs       int
	Pauses         []Pause
	LimitAlerts    []LimitAlert
	Today          *store.DaySummary
	AllTimeCostUSD *store.Metric[float64]
	NeedsAttention bool
}

type LimitAlert struct {
	Provider    string
	Group       string
	Window      string
	UsedPercent float64
	LimitAt     *time.Time
}

type Summary struct {
	Repositories   int
	Active         int
	BusySlots      int
	WorkingSlots   int
	WaitingSlots   int
	Capacity       int
	Outside        []OutsideWork
	NeedsAttention int
	Cost           CostSummary
}

type CostSummary struct {
	Steps                  store.Metric[float64]
	MeasuredRepositories   int
	UnmeasuredRepositories int
}

type Snapshot struct {
	GeneratedAt  time.Time
	Day          string
	Repositories []Repository
	Summary      Summary
	Limits       []store.ProviderLimits
}

func buildSnapshot(records map[string]*record, now time.Time) *Snapshot {
	now = now.UTC()
	snap := &Snapshot{GeneratedAt: now, Day: now.Format(store.DayLayout), Repositories: make([]Repository, 0, len(records))}
	for name, rec := range records {
		if !rec.foreign {
			snap.Repositories = append(snap.Repositories, buildRepository(name, rec, now))
		}
	}
	slices.SortFunc(snap.Repositories, func(a, b Repository) int {
		if aStopped, bStopped := a.State == StateStopped, b.State == StateStopped; aStopped != bStopped {
			if aStopped {
				return 1
			}
			return -1
		}
		return strings.Compare(a.Name, b.Name)
	})
	snap.Summary = summarize(snap.Repositories)
	snap.Limits = newestLimits(records, now)
	return snap
}

func buildRepository(name string, rec *record, now time.Time) Repository {
	repo := Repository{Name: name, State: StateUnknown, ReportPath: rec.reportPath}
	if !rec.readable {
		return repo
	}
	st := rec.state
	repo.Folder = st.Folder
	repo.State = factoryState(st, now)
	repo.HeartbeatAt = st.HeartbeatAt.UTC()
	if !st.StartedAt.IsZero() && representable(st.StartedAt) && !st.StartedAt.After(now) {
		started := st.StartedAt.UTC()
		repo.StartedAt = &started
	}
	if repo.State == StateStopping && st.DrainingSince != nil && representable(*st.DrainingSince) && !st.DrainingSince.After(st.HeartbeatAt) {
		since := st.DrainingSince.UTC()
		repo.StoppingSince = &since
	}
	repo.DashboardAddr = st.DashboardAddr
	repo.Slots = countSlots(st)
	repo.Outside = outsideWork(st)
	repo.WaitingPRs = mergeWaits(st)
	if st.OwnerPRs != nil {
		repo.OwnerPRs = len(st.OwnerPRs.PRs)
	}
	if repo.State != StateStopped {
		repo.Pauses = pausedProviders(st.Providers)
	}
	if repo.State.Live() {
		repo.LimitAlerts = limitAlerts(rec.limits, repo.Pauses, now)
	}
	repo.Today = currentDay(st.Today, repo.State, now)
	repo.AllTimeCostUSD = st.AllTimeCostUSD.Clone()
	repo.NeedsAttention = repo.State == StateNoSignal || repo.Slots.Waiting > 0 || repo.WaitingPRs > 0 || repo.OwnerPRs > 0 || len(repo.Pauses) > 0 || len(repo.LimitAlerts) > 0
	return repo
}

func factoryState(st store.FactoryState, now time.Time) State {
	switch st.Status {
	case store.ProcessStopped:
		return StateStopped
	case store.ProcessRunning, store.ProcessDraining:
		if age := now.Sub(st.HeartbeatAt); age < 0 || age > SignalTimeout {
			return StateNoSignal
		}
		if st.Status == store.ProcessDraining {
			return StateStopping
		}
		return StateActive
	default:
		return StateUnknown
	}
}

func countSlots(st store.FactoryState) Slots {
	slots := Slots{Statuses: make([]SlotStatus, min(max(st.Slots, 0), config.MaxSlots))}
	for i := range slots.Statuses {
		slots.Statuses[i] = SlotFree
	}
	for _, slot := range st.SlotActivity {
		if slot.Slot >= 1 && slot.Slot <= len(slots.Statuses) {
			slots.Statuses[slot.Slot-1] = slotStatus(slot, st.Status)
		}
	}
	for _, status := range slots.Statuses {
		switch status {
		case SlotWorking:
			slots.Working++
		case SlotWaiting:
			slots.Waiting++
		case SlotFree:
			slots.Free++
		}
	}
	return slots
}

func mergeWaits(st store.FactoryState) int {
	waits := 0
	for _, pr := range st.Waiting {
		if !st.OwnerPRs.Includes(pr.PRURL) {
			waits++
		}
	}
	return waits
}

func outsideWork(st store.FactoryState) []OutsideWork {
	var work []OutsideWork
	for _, slot := range st.SlotActivity {
		if slot.Busy && slot.Slot < 1 {
			work = append(work, OutsideWork{Kind: slot.Kind, WaitingMerge: slot.Stage == store.StageWaitingMerge})
		}
	}
	return work
}

func slotStatus(slot store.SlotState, process store.ProcessStatus) SlotStatus {
	paused := slot.PausedBy != "" && process != store.ProcessStopped
	switch {
	case !slot.Busy:
		return SlotFree
	case paused || slot.Stage == store.StageWaitingMerge:
		return SlotWaiting
	default:
		return SlotWorking
	}
}

func pausedProviders(providers []store.ProviderAvailability) []Pause {
	var pauses []Pause
	for _, p := range providers {
		if p.Status == store.ProviderPaused || p.Status == store.ProviderProbing {
			pause := Pause{Provider: p.Provider, Groups: distinct(p.Groups)}
			if p.NextAttempt != nil {
				next := p.NextAttempt.UTC()
				pause.NextAttempt = &next
			}
			pauses = append(pauses, pause)
		}
	}
	return pauses
}

func limitAlerts(limits []store.ProviderLimits, pauses []Pause, now time.Time) []LimitAlert {
	var alerts []LimitAlert
	for _, reading := range limits {
		if age := now.Sub(reading.ObservedAt); age < 0 || age > MaxLimitAge || pausedGroup(pauses, reading) {
			continue
		}
		for _, w := range reading.Windows {
			pace := w.Pace(reading.ObservedAt, now)
			if w.UsedPercent == nil || pace.OutOfDate || *w.UsedPercent < 100 && !pace.AheadOfPace {
				continue
			}
			alerts = append(alerts, LimitAlert{Provider: reading.Provider, Group: reading.Group, Window: w.Kind, UsedPercent: *w.UsedPercent, LimitAt: pace.LimitAt})
		}
	}
	slices.SortStableFunc(alerts, func(a, b LimitAlert) int {
		if a.Provider != b.Provider {
			return strings.Compare(a.Provider, b.Provider)
		}
		return strings.Compare(a.Group, b.Group)
	})
	return alerts
}

func pausedGroup(pauses []Pause, reading store.ProviderLimits) bool {
	return slices.ContainsFunc(pauses, func(p Pause) bool {
		return p.Provider == reading.Provider && (len(p.Groups) == 0 || slices.Contains(p.Groups, reading.Group))
	})
}

func distinct(values []string) []string {
	var kept []string
	seen := map[string]bool{}
	for _, value := range values {
		if !seen[value] {
			seen[value] = true
			kept = append(kept, value)
		}
	}
	return kept
}

func currentDay(day *store.DaySummary, state State, now time.Time) *store.DaySummary {
	if day == nil {
		return nil
	}
	today := now.Format(store.DayLayout)
	if day.Day == today {
		current := *day
		current.CostUSD.Total = cloneValue(day.CostUSD.Total)
		return &current
	}
	recorded, err := time.Parse(store.DayLayout, day.Day)
	if err != nil || recorded.After(now) || !state.Live() && state != StateStopped {
		return nil
	}
	return &store.DaySummary{Day: today}
}

func summarize(repositories []Repository) Summary {
	sum := Summary{Repositories: len(repositories)}
	for _, repo := range repositories {
		if repo.State.Live() {
			sum.Active++
			sum.BusySlots += repo.Slots.Busy()
			sum.WorkingSlots += repo.Slots.Working
			sum.WaitingSlots += repo.Slots.Waiting
			sum.Capacity += repo.Slots.Capacity()
			sum.Outside = append(sum.Outside, repo.Outside...)
		}
		if repo.NeedsAttention {
			sum.NeedsAttention++
		}
		sum.Cost.add(repo.Today)
	}
	return sum
}

func (c *CostSummary) add(day *store.DaySummary) {
	if day == nil {
		c.UnmeasuredRepositories++
		return
	}
	cost := day.CostUSD
	c.Steps.Eligible += cost.Eligible
	total, measured := c.totalWith(cost)
	switch {
	case measured:
		c.MeasuredRepositories++
		c.Steps.Measured += cost.Measured
		c.Steps.Total = &total
	case cost.Eligible > 0:
		c.UnmeasuredRepositories++
	}
}

func (c *CostSummary) totalWith(cost store.Metric[float64]) (float64, bool) {
	if !cost.Known() {
		return 0, false
	}
	total := *cost.Total
	if c.Steps.Known() {
		total += *c.Steps.Total
	}
	return total, !math.IsInf(total, 0)
}

func newestLimits(records map[string]*record, now time.Time) []store.ProviderLimits {
	newest := map[string][]store.ProviderLimits{}
	for _, name := range sortedKeys(records) {
		for provider, reading := range limitsByProvider(records[name].limits, now) {
			if current, seen := newest[provider]; !seen || observedAt(reading).After(observedAt(current)) {
				newest[provider] = reading
			}
		}
	}
	limits := []store.ProviderLimits{}
	for _, provider := range sortedKeys(newest) {
		limits = append(limits, store.CloneProviderLimits(newest[provider])...)
	}
	return limits
}

func limitsByProvider(limits []store.ProviderLimits, now time.Time) map[string][]store.ProviderLimits {
	readings := map[string][]store.ProviderLimits{}
	for _, limit := range limits {
		if !limit.ObservedAt.After(now) {
			readings[limit.Provider] = append(readings[limit.Provider], limit)
		}
	}
	return readings
}

func observedAt(reading []store.ProviderLimits) time.Time {
	var newest time.Time
	for _, limit := range reading {
		if limit.ObservedAt.After(newest) {
			newest = limit.ObservedAt
		}
	}
	return newest
}
