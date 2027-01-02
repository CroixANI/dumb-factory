package codex

import (
	"encoding/json"

	"dumb-factory/internal/runner"
)

const tokenUsageMethod = "thread/tokenUsage/updated"

const (
	inputCounter = iota
	cachedInputCounter
	outputCounter
	reasoningCounter
	totalCounter
	usageCounters
)

var counterFields = [usageCounters]string{
	inputCounter:       "inputTokens",
	cachedInputCounter: "cachedInputTokens",
	outputCounter:      "outputTokens",
	reasoningCounter:   "reasoningOutputTokens",
	totalCounter:       "totalTokens",
}

type tokenUsageEvent struct {
	ThreadID   string `json:"threadId"`
	TurnID     string `json:"turnId"`
	TokenUsage *struct {
		Total map[string]json.RawMessage `json:"total"`
	} `json:"tokenUsage"`
}

type counter struct {
	latest   int64
	reported bool
	invalid  bool
}

func (c *counter) observe(raw json.RawMessage) bool {
	if c.invalid || len(raw) == 0 || string(raw) == "null" {
		return false
	}
	var n int64
	if json.Unmarshal(raw, &n) != nil || n < c.latest {
		c.invalid = true
		return false
	}
	c.latest, c.reported = n, true
	return true
}

func (c counter) value() *int64 {
	if c.invalid || !c.reported {
		return nil
	}
	n := c.latest
	return &n
}

type usageMeter struct {
	counters [usageCounters]counter
}

func newUsageMeter(zeroBaseline bool) *usageMeter {
	u := &usageMeter{}
	if !zeroBaseline {
		for i := range u.counters {
			u.counters[i].invalid = true
		}
	}
	return u
}

func (u *usageMeter) observe(params json.RawMessage, thread, turn string) bool {
	var e tokenUsageEvent
	if json.Unmarshal(params, &e) != nil || e.ThreadID != thread || e.TurnID != turn || e.TokenUsage == nil {
		return false
	}
	before := *u
	var observed [usageCounters]bool
	for i, field := range counterFields {
		observed[i] = u.counters[i].observe(e.TokenUsage.Total[field])
	}
	u.checkSubset(cachedInputCounter, inputCounter, observed[inputCounter])
	u.checkSubset(reasoningCounter, outputCounter, observed[outputCounter])
	return before != *u && before.measurements() != u.measurements()
}

func (u *usageMeter) measurements() [usageCounters]int64 {
	m := u.metrics()
	var values [usageCounters]int64
	for i, value := range [usageCounters]*int64{m.InputTokens, m.CacheReadTokens, m.OutputTokens, m.ReasoningTokens, u.totalTokens()} {
		values[i] = -1
		if value != nil {
			values[i] = *value
		}
	}
	return values
}

func (u *usageMeter) checkSubset(part, whole int, wholeObserved bool) {
	if !wholeObserved {
		return
	}
	if u.subsetExceedsWhole(part, whole) {
		u.counters[part].invalid = true
	}
}

func (u *usageMeter) subsetExceedsWhole(part, whole int) bool {
	p, w := u.counters[part].value(), u.counters[whole].value()
	return p != nil && w != nil && *p > *w
}

func (u *usageMeter) subsetValue(part, whole int) *int64 {
	if u.subsetExceedsWhole(part, whole) {
		return nil
	}
	return u.counters[part].value()
}

func (u *usageMeter) metrics() runner.Metrics {
	return runner.Metrics{
		InputTokens:     u.counters[inputCounter].value(),
		CacheReadTokens: u.subsetValue(cachedInputCounter, inputCounter),
		OutputTokens:    u.counters[outputCounter].value(),
		ReasoningTokens: u.subsetValue(reasoningCounter, outputCounter),
	}
}

func (u *usageMeter) totalTokens() *int64 {
	return u.counters[totalCounter].value()
}
