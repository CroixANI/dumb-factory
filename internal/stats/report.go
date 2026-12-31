package stats

import (
	"math"
	"math/big"
	"slices"
	"time"

	"dumb-factory/internal/fleet"
)

type Query struct {
	Now                  time.Time
	Days                 int
	Repository           string
	Location             *time.Location
	QuietStart, QuietEnd time.Duration
}

type Report struct {
	Coverage
	Results
	Repositories     []Repository
	Checks, Signals  []Signal
	SignalsAvailable bool
}

type Repository struct {
	Name          string
	Excluded      fleet.StatisticsExclusion
	File          string
	RecordedUntil time.Time
	Results
}

type Results struct {
	Current, Previous Period
}

type Period struct {
	Start, End                       time.Time
	Delivered, Unmerged              TaskTotals
	CostUSD, Tokens                  Distribution
	PartialCostUSD                   Figure
	Seconds                          map[Phase]TimeStats
	ReviewRounds, FirstApproval      Figure
	Conflicts, FailedCI, Escalations Figure
	TestTime                         Figure
	TestTasks                        Coverage
	Changes                          ChangeMix
	Slots                            SlotUse
	Work                             []AgentWork
	Limits                           []WeeklyLimit
	MostExpensive, Slowest           []Task
}

type Coverage struct {
	Counted, Total int
}

type Figure struct {
	Coverage
	Value  *float64
	Change *Change
	exact  *big.Rat
}

type Change struct {
	Percent, Points *float64
}

type Distribution struct {
	Median Figure
	P90    *float64
}

func Calculate(repositories []fleet.RepositoryStatistics, q Query) Report {
	if q.Days != 30 {
		q.Days = 7
	}
	if q.Location == nil {
		q.Location = time.UTC
	}
	end := q.Now.UTC().Truncate(24*time.Hour).AddDate(0, 0, 1)
	start := end.AddDate(0, 0, -q.Days)
	previous := start.AddDate(0, 0, -q.Days)
	var report Report
	var counted []fleet.RepositoryStatistics
	for _, r := range repositories {
		if q.Repository != "" && q.Repository != r.Name {
			continue
		}
		row := Repository{Name: r.Name, Excluded: r.Excluded, File: r.File, RecordedUntil: r.RecordedUntil}
		if r.Excluded == "" {
			counted = append(counted, r)
			row.Results = calculate([]fleet.RepositoryStatistics{r}, q, previous, start, end)
		}
		report.Repositories = append(report.Repositories, row)
	}
	report.Coverage = Coverage{len(counted), len(report.Repositories)}
	if len(counted) == 1 && len(report.Repositories) == 1 {
		report.Results = report.Repositories[0].Results
	} else {
		report.Results = calculate(counted, q, previous, start, end)
	}
	report.findSignals(counted, q.Now)
	return report
}

func calculate(repos []fleet.RepositoryStatistics, q Query, previous, start, end time.Time) Results {
	result := Results{Current: period(repos, q, start, end), Previous: period(repos, q, previous, start)}
	result.compare(recordingStarts(repos, previous, start, end), q.quiet())
	return result
}

func period(repos []fleet.RepositoryStatistics, q Query, start, end time.Time) Period {
	p := Period{Start: start, End: end}
	tasks := taskSamples{timesByPhase: make(map[Phase]*timeSample)}
	for _, phase := range []Phase{Delivery, Coding, Review, Fix, ConflictRepair, LimitPause, AfterReady, Other, CI, Merge, HumanWait} {
		tasks.timesByPhase[phase] = &timeSample{}
	}
	var daily dailySamples
	for _, r := range repos {
		for i := range r.Tasks.Tasks {
			t := &r.Tasks.Tasks[i]
			if within(t.EndedAt, start, end) {
				tasks.add(&p, r.Name, t, q)
			}
		}
		daily.add(&p, r.Daily, q)
	}
	tasks.finish(&p)
	daily.finish(&p, q.Days)
	return p
}

func within(t, start, end time.Time) bool {
	return !t.Before(start) && t.Before(end)
}

func ptr[T any](v T) *T { return &v }

func valid(v float64) bool { return v >= 0 && v <= math.MaxFloat64 }

func ratio(n, d float64, coverage Coverage) Figure {
	f := Figure{Coverage: coverage}
	if d > 0 && valid(n/d) {
		f.Value = ptr(n / d)
	}
	return f
}

func signalRatio(n, d int64, coverage Coverage) Figure {
	f := ratio(float64(n), float64(d), coverage)
	if f.Value != nil {
		f.exact = big.NewRat(n, d)
	}
	return f
}

func distribution(values []float64, total int) Distribution {
	d := Distribution{Median: Figure{Coverage: Coverage{len(values), total}}}
	if n := len(values); n > 0 {
		slices.Sort(values)
		a, b := values[(n-1)/2], values[n/2]
		d.Median.Value = ptr(a + (b-a)/2)
		d.P90 = ptr(values[n-1-n/10])
	}
	return d
}
