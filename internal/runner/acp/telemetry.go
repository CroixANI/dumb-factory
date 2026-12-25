package acp

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"regexp"

	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
)

type Report struct {
	Attempt  store.ACPAttempt
	Metrics  runner.Metrics
	Model    string
	reported reading
	observed reading
}

var label = regexp.MustCompile(`^[a-zA-Z0-9._:+-]{1,128}$`)

func metricLabel(s string) string {
	if label.MatchString(s) {
		return s
	}
	return ""
}

func correlationID(s string) string {
	if s == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

type usage struct {
	InputTokens, OutputTokens, CachedReadTokens, CachedWriteTokens, ThoughtTokens, TotalTokens json.RawMessage
}

const (
	inputMetric = iota
	outputMetric
	cacheReadMetric
	cacheWriteMetric
	reasoningMetric
	totalMetric
	tokenMetrics
)

type reading struct {
	tokens [tokenMetrics]*int64
	cost   *float64
}

func count(raw json.RawMessage) *int64 {
	var n *int64
	if len(raw) == 0 || json.Unmarshal(raw, &n) != nil || n == nil || *n < 0 {
		return nil
	}
	return n
}

func (c cost) amount() *float64 {
	if c.Currency == "USD" && c.Amount != nil && *c.Amount >= 0 {
		return c.Amount
	}
	return nil
}

func newReading(u usage, c cost) reading {
	return reading{
		tokens: [tokenMetrics]*int64{
			inputMetric:      count(u.InputTokens),
			outputMetric:     count(u.OutputTokens),
			cacheReadMetric:  count(u.CachedReadTokens),
			cacheWriteMetric: count(u.CachedWriteTokens),
			reasoningMetric:  count(u.ThoughtTokens),
			totalMetric:      count(u.TotalTokens),
		},
		cost: c.amount(),
	}
}

func (r reading) orElse(other reading) reading {
	for i, n := range r.tokens {
		if n == nil {
			r.tokens[i] = other.tokens[i]
		}
	}
	if r.cost == nil {
		r.cost = other.cost
	}
	return r
}

func (r *Report) usage(u usage, c cost) {
	r.reported = newReading(u, c).orElse(r.reported)
	r.apply()
}

func (r *Report) observe(delta reading) {
	r.observed = delta
	r.apply()
}

func (r *Report) apply() {
	m := r.reported.orElse(r.observed)
	r.Metrics.InputTokens = m.tokens[inputMetric]
	r.Metrics.OutputTokens = m.tokens[outputMetric]
	r.Metrics.CacheReadTokens = m.tokens[cacheReadMetric]
	r.Metrics.CacheWriteTokens = m.tokens[cacheWriteMetric]
	r.Metrics.ReasoningTokens = m.tokens[reasoningMetric]
	r.Metrics.CostUSD = m.cost
	r.Attempt.TotalTokens = m.tokens[totalMetric]
}

type cost struct {
	Amount   *float64
	Currency string
}

type cumulative[T int64 | float64] struct {
	baseline, latest *T
	started, reset   bool
}

func (c *cumulative[T]) startTurn() {
	if c.started {
		c.baseline = c.latest
	} else {
		var zero T
		c.baseline, c.started = &zero, true
	}
	c.latest, c.reset = nil, false
}

func (c *cumulative[T]) observe(v *T) {
	if v == nil {
		return
	}
	floor := c.latest
	if floor == nil {
		floor = c.baseline
	}
	if floor != nil && *v < *floor {
		c.reset = true
	}
	c.latest = v
}

func (c *cumulative[T]) delta() *T {
	if c.reset || c.baseline == nil || c.latest == nil {
		return nil
	}
	d := *c.latest - *c.baseline
	return &d
}

type sessionUsage struct {
	tokens [tokenMetrics]cumulative[int64]
	cost   cumulative[float64]
}

func (s *sessionUsage) startTurn() {
	for i := range s.tokens {
		s.tokens[i].startTurn()
	}
	s.cost.startTurn()
}

func (s *sessionUsage) observe(r reading) reading {
	var delta reading
	for i := range s.tokens {
		s.tokens[i].observe(r.tokens[i])
		delta.tokens[i] = s.tokens[i].delta()
	}
	s.cost.observe(r.cost)
	delta.cost = s.cost.delta()
	return delta
}
