package stats

import (
	"cmp"
	"math"
	"math/big"
	"slices"
	"strconv"
	"time"

	"dumb-factory/internal/store"
)

type TaskTotals struct {
	Count          int
	CostUSD        store.Metric[float64]
	PartialCostUSD store.Metric[float64]
	Tokens         store.Metric[int64]
}

type Task struct {
	Repository, CycleID, Title, PRURL string
	IssueNumber                       int
	Listed                            bool
	CostUSD                           *float64
	Elapsed, Adjusted                 *time.Duration
}

type taskSamples struct {
	costs, partialCosts, tokens                        []float64
	timesByPhase                                       map[Phase]*timeSample
	rounds                                             int64
	reviewed, verdicts, approvals                      int
	conflicts, ci, failed, escalated, knownEscalations int
	tests                                              commandTotals
	lines                                              lineTotals
}

func (s *taskSamples) add(p *Period, repo string, t *store.TaskRecord, q Query) {
	if t.Escalations >= 0 {
		s.knownEscalations++
		if t.Escalations > 0 {
			s.escalated++
		}
	}
	if t.Reason != store.DeliveryMerged {
		p.Unmerged.add(t.Usage)
		return
	}
	cost, tokens := p.Delivered.add(t.Usage)
	elapsed, outside := s.times(t, q)
	task := Task{Repository: repo, CycleID: t.CycleID, Title: t.Title, PRURL: t.PRURL, IssueNumber: t.IssueNumber, Listed: t.Listed, CostUSD: cost}
	if elapsed >= 0 {
		task.Elapsed = &elapsed
	}
	if outside >= 0 {
		task.Adjusted = &outside
	}
	if cost != nil {
		s.costs = append(s.costs, *cost)
		p.MostExpensive = append(p.MostExpensive, task)
	}
	if reported := partialCost(t.Usage.CostUSD); reported != nil {
		s.partialCosts = append(s.partialCosts, *reported)
	}
	if elapsed >= 0 {
		p.Slowest = append(p.Slowest, task)
	}
	if tokens != nil {
		s.tokens = append(s.tokens, float64(*tokens))
	}
	if t.ReviewRounds > 0 {
		s.reviewed++
		s.rounds = addCount(s.rounds, int64(t.ReviewRounds))
		switch t.FirstVerdict {
		case store.ReviewVerdictApprove:
			s.approvals++
			s.verdicts++
		case store.ReviewVerdictRequestChanges:
			s.verdicts++
		}
	}
	if t.ConflictRepair {
		s.conflicts++
	}
	if slices.Contains(t.CIAfterReady, store.CIFailed) {
		s.ci++
		s.failed++
	} else if slices.Contains(t.CIAfterReady, store.CIPassed) {
		s.ci++
	}
	s.tests.add(t.Commands)
	s.lines.add(t.ChangeSize)
}

func (t *TaskTotals) add(u store.Usage) (*float64, *int64) {
	t.Count++
	cost := complete(u.CostUSD)
	in, out := complete(u.InputTokens), complete(u.OutputTokens)
	var tokens *int64
	if in != nil && out != nil && u.InputTokens.Eligible == u.OutputTokens.Eligible && *in <= math.MaxInt64-*out {
		tokens = ptr(*in + *out)
	}
	addMetric(&t.CostUSD, cost, 1, 1)
	addMetric(&t.PartialCostUSD, partialCost(u.CostUSD), 1, 1)
	addMetric(&t.Tokens, tokens, 1, 1)
	return cost, tokens
}

func complete[T int64 | float64](m store.Metric[T]) *T {
	if m.Total == nil || m.Measured <= 0 || m.Measured != m.Eligible || !valid(float64(*m.Total)) {
		return nil
	}
	return ptr(*m.Total)
}

func partialCost(m store.Metric[float64]) *float64 {
	if m.Total == nil || !m.Partial() || !valid(*m.Total) {
		return nil
	}
	return ptr(*m.Total)
}

func addCount(a, b int64) int64 {
	if a < 0 || b < 0 || a > math.MaxInt64-b {
		return -1
	}
	return a + b
}

func addMetric[T int64 | float64](m *store.Metric[T], v *T, measured, eligible int) {
	m.Eligible += eligible
	if v == nil || measured < 1 || measured > eligible || !valid(float64(*v)) {
		return
	}
	sum := *v
	if m.Total != nil {
		sum += *m.Total
	}
	overflow := m.Measured > 0 && m.Total == nil || !valid(float64(sum))
	m.Measured += measured
	if overflow {
		m.Total = nil
	} else {
		m.Total = &sum
	}
}

func signalCost(usd float64) *big.Rat {
	cost, _ := new(big.Rat).SetString(strconv.FormatFloat(usd, 'f', 9, 64))
	return cost
}

func (s *taskSamples) finish(p *Period) {
	n := p.Delivered.Count
	p.CostUSD = distribution(s.costs, n)
	if count := len(s.costs); count > 0 {
		a, b := s.costs[(count-1)/2], s.costs[count/2]
		sum := new(big.Rat).Add(signalCost(a), signalCost(b))
		p.CostUSD.Median.exact = sum.Quo(sum, big.NewRat(2, 1))
	}
	p.PartialCostUSD = distribution(s.partialCosts, n).Median
	p.Tokens = distribution(s.tokens, n)
	p.Seconds = make(map[Phase]TimeStats)
	for phase, sample := range s.timesByPhase {
		p.Seconds[phase] = TimeStats{
			Elapsed:                   distribution(sample.elapsed, n),
			Adjusted:                  distribution(sample.adjusted, n),
			MedianWhenElapsedPositive: sample.positiveMedian(n),
		}
	}
	p.ReviewRounds = signalRatio(s.rounds, int64(s.reviewed), Coverage{s.reviewed, s.reviewed})
	p.FirstApproval = signalRatio(int64(s.approvals), int64(s.verdicts), Coverage{s.verdicts, s.reviewed})
	p.Conflicts = signalRatio(int64(s.conflicts), int64(n), Coverage{n, n})
	p.FailedCI = signalRatio(int64(s.failed), int64(s.ci), Coverage{s.ci, n})
	p.Escalations = signalRatio(int64(s.escalated), int64(s.knownEscalations), Coverage{s.knownEscalations, n + p.Unmerged.Count})
	p.TestTime = s.tests.share()
	p.TestTasks = Coverage{s.tests.tasks, n}
	p.Changes = s.lines.shares(n)
	p.MostExpensive = topFive(p.MostExpensive, func(a, b Task) int { return cmp.Compare(*b.CostUSD, *a.CostUSD) })
	p.Slowest = topFive(p.Slowest, func(a, b Task) int { return cmp.Compare(*b.Elapsed, *a.Elapsed) })
}

func topFive(tasks []Task, compare func(Task, Task) int) []Task {
	slices.SortFunc(tasks, func(a, b Task) int {
		if c := compare(a, b); c != 0 {
			return c
		}
		if c := cmp.Compare(a.Repository, b.Repository); c != 0 {
			return c
		}
		return cmp.Compare(a.CycleID, b.CycleID)
	})
	return slices.Clone(tasks[:min(5, len(tasks))])
}
