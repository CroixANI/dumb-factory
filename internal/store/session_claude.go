package store

import (
	"bufio"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"time"
)

const claudeTotalsEntryType = "cost-state"

var ErrNoClaudeSessionTotals = errors.New("no usage totals in the Claude Code log")

type SessionLogUsage struct {
	Usage           []SessionUsage
	Partial         bool
	ApproximateDays bool
}

type claudeLogEntry struct {
	Type       string                     `json:"type"`
	Timestamp  string                     `json:"timestamp"`
	ModelUsage map[string]json.RawMessage `json:"modelUsage"`
}

type claudeModelTotal struct {
	InputTokens              *int64   `json:"inputTokens"`
	OutputTokens             *int64   `json:"outputTokens"`
	CacheReadInputTokens     *int64   `json:"cacheReadInputTokens"`
	CacheCreationInputTokens *int64   `json:"cacheCreationInputTokens"`
	CostUSD                  *float64 `json:"costUSD"`
}

type claudeCounts struct {
	input, output, cacheRead, cacheWrite int64
}

func (c claudeCounts) zero() bool {
	return c == claudeCounts{}
}

type claudeModelMark struct {
	counts claudeCounts
	cost   float64
}

type claudeContribution struct {
	model     string
	counts    claudeCounts
	cost      float64
	costKnown bool
}

func (c claudeContribution) zero() bool {
	return c.counts.zero() && (!c.costKnown || c.cost == 0)
}

type claudeBucket struct {
	counts    claudeCounts
	cost      float64
	costKnown bool
}

type claudeTotalsReader struct {
	marks       map[string]*claudeModelMark
	buckets     map[[2]string]*claudeBucket
	lastTime    time.Time
	earliestDay string
	totals      int
	result      SessionLogUsage
}

func ReadClaudeSessionTotals(r io.Reader) (SessionLogUsage, error) {
	reader := &claudeTotalsReader{
		marks:   map[string]*claudeModelMark{},
		buckets: map[[2]string]*claudeBucket{},
	}
	lines := bufio.NewReader(r)
	for {
		line, err := lines.ReadBytes('\n')
		if len(line) > 0 {
			reader.observe(line)
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return SessionLogUsage{}, fmt.Errorf("read Claude Code log: %w", err)
		}
	}
	if reader.totals == 0 {
		return SessionLogUsage{}, ErrNoClaudeSessionTotals
	}
	reader.result.Usage = reader.usage()
	if len(reader.result.Usage) == 0 {
		return SessionLogUsage{}, fmt.Errorf("read Claude Code log: %w", ErrNoSessionUsage)
	}
	return reader.result, nil
}

func (r *claudeTotalsReader) observe(line []byte) {
	var entry claudeLogEntry
	if json.Unmarshal(line, &entry) != nil {
		return
	}
	if entry.Type == claudeTotalsEntryType {
		r.total(entry.ModelUsage)
		return
	}
	at, err := time.Parse(time.RFC3339Nano, entry.Timestamp)
	if err != nil {
		return
	}
	r.lastTime = at
	if day := SessionDay(at); r.earliestDay == "" || day < r.earliestDay {
		r.earliestDay = day
	}
}

func (r *claudeTotalsReader) total(models map[string]json.RawMessage) {
	if models == nil {
		r.result.Partial = true
		return
	}
	r.totals++
	var contributions []claudeContribution
	for model, raw := range models {
		total, ok := decodeClaudeModelTotal(model, raw)
		if !ok {
			r.result.Partial = true
			continue
		}
		contribution, fell := r.advance(model, total)
		if fell {
			r.result.Partial = true
		}
		if !contribution.zero() {
			contributions = append(contributions, contribution)
		}
	}
	for model := range r.marks {
		if _, ok := models[model]; !ok {
			r.result.Partial = true
		}
	}
	r.assign(contributions)
}

func (r *claudeTotalsReader) advance(model string, total claudeModelTotal) (claudeContribution, bool) {
	mark := r.marks[model]
	if mark == nil {
		mark = &claudeModelMark{}
		r.marks[model] = mark
	}
	fell := false
	advanceCount := func(high *int64, value *int64) int64 {
		if *value < *high {
			fell = true
			return 0
		}
		delta := *value - *high
		*high = *value
		return delta
	}
	contribution := claudeContribution{model: model}
	contribution.counts = claudeCounts{
		input:      advanceCount(&mark.counts.input, total.InputTokens),
		output:     advanceCount(&mark.counts.output, total.OutputTokens),
		cacheRead:  advanceCount(&mark.counts.cacheRead, total.CacheReadInputTokens),
		cacheWrite: advanceCount(&mark.counts.cacheWrite, total.CacheCreationInputTokens),
	}
	if total.CostUSD != nil {
		contribution.costKnown = true
		if cost := *total.CostUSD; cost < mark.cost {
			fell = true
		} else {
			contribution.cost = cost - mark.cost
			mark.cost = cost
		}
	}
	return contribution, fell
}

func (r *claudeTotalsReader) assign(contributions []claudeContribution) {
	earliestDay := r.earliestDay
	r.earliestDay = ""
	if len(contributions) == 0 {
		return
	}
	if r.lastTime.IsZero() {
		r.result.Partial = true
		return
	}
	day := SessionDay(r.lastTime)
	if earliestDay != "" && earliestDay < day {
		r.result.ApproximateDays = true
	}
	for _, c := range contributions {
		key := [2]string{day, c.model}
		bucket := r.buckets[key]
		if bucket == nil {
			bucket = &claudeBucket{costKnown: true}
			r.buckets[key] = bucket
		}
		bucket.counts.input += c.counts.input
		bucket.counts.output += c.counts.output
		bucket.counts.cacheRead += c.counts.cacheRead
		bucket.counts.cacheWrite += c.counts.cacheWrite
		bucket.cost += c.cost
		bucket.costKnown = bucket.costKnown && c.costKnown
	}
}

func (r *claudeTotalsReader) usage() []SessionUsage {
	usage := make([]SessionUsage, 0, len(r.buckets))
	for key, bucket := range r.buckets {
		input := bucket.counts.input + bucket.counts.cacheRead + bucket.counts.cacheWrite
		entry := SessionUsage{
			Day:   key[0],
			Model: key[1],
			SessionTokens: SessionTokens{
				InputTokens:      &input,
				OutputTokens:     &bucket.counts.output,
				CacheReadTokens:  &bucket.counts.cacheRead,
				CacheWriteTokens: &bucket.counts.cacheWrite,
			},
		}
		if bucket.costKnown {
			entry.CostUSD = &bucket.cost
		}
		usage = append(usage, entry)
	}
	slices.SortFunc(usage, func(a, b SessionUsage) int {
		if a.Day != b.Day {
			return cmp.Compare(a.Day, b.Day)
		}
		return cmp.Compare(a.Model, b.Model)
	})
	return usage
}

func decodeClaudeModelTotal(model string, raw json.RawMessage) (claudeModelTotal, bool) {
	if !sessionModelPattern.MatchString(model) {
		return claudeModelTotal{}, false
	}
	var total claudeModelTotal
	if json.Unmarshal(raw, &total) != nil {
		return claudeModelTotal{}, false
	}
	for _, count := range []*int64{total.InputTokens, total.OutputTokens, total.CacheReadInputTokens, total.CacheCreationInputTokens} {
		if count == nil || *count < 0 {
			return claudeModelTotal{}, false
		}
	}
	if total.CostUSD != nil && *total.CostUSD < 0 {
		return claudeModelTotal{}, false
	}
	return total, true
}
