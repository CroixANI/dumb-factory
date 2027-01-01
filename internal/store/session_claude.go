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

const (
	claudeTotalsEntryType  = "cost-state"
	claudeRequestEntryType = "api-request"
)

type SessionLogUsage struct {
	Usage           []SessionUsage
	Partial         bool
	ApproximateDays bool
}

type claudeLogEntry struct {
	Type       string          `json:"type"`
	ID         string          `json:"id"`
	RequestRef string          `json:"requestRef"`
	Timestamp  json.RawMessage `json:"timestamp"`
	ModelUsage json.RawMessage `json:"modelUsage"`
	Message    json.RawMessage `json:"message"`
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

func (c *claudeCounts) add(other claudeCounts) {
	c.input += other.input
	c.output += other.output
	c.cacheRead += other.cacheRead
	c.cacheWrite += other.cacheWrite
}

type claudeModelMark struct {
	counts            claudeCounts
	cost              float64
	costMissing       bool
	costMissingDays   []string
	costUnrecoverable bool
	unresolvedFrom    string
	inheritedBaseline bool
}

func (m *claudeModelMark) noteCostMissingDay(day string) {
	if day == "" {
		m.costUnrecoverable = true
		return
	}
	if !slices.Contains(m.costMissingDays, day) {
		m.costMissingDays = append(m.costMissingDays, day)
	}
}

func (m *claudeModelMark) closeCostGap() []string {
	var unknownDays []string
	if m.costUnrecoverable || len(m.costMissingDays) > 1 {
		unknownDays = m.costMissingDays
	}
	m.costMissing = false
	m.costMissingDays = nil
	m.costUnrecoverable = false
	return unknownDays
}

func (m *claudeModelMark) leaveUnresolved(day string) {
	m.unresolvedFrom = earlierDay(m.unresolvedFrom, day)
}

func (m *claudeModelMark) resolve(day string) string {
	from := earlierDay(m.unresolvedFrom, day)
	m.unresolvedFrom = ""
	return from
}

func earlierDay(a, b string) string {
	if a == "" || (b != "" && b < a) {
		return b
	}
	return a
}

type claudeContribution struct {
	model     string
	counts    claudeCounts
	cost      float64
	closesGap bool
	since     string
}

func (c claudeContribution) zero() bool {
	return c.counts.zero() && c.cost == 0
}

type claudeBucket struct {
	counts      claudeCounts
	cost        float64
	costUnknown bool
}

type claudeTotalsReader struct {
	marks         map[string]*claudeModelMark
	buckets       map[[2]string]*claudeBucket
	lastTime      time.Time
	earliestDay   string
	totals        int
	messages      claudeMessages
	requests      map[string]bool
	localRequests bool
	child         bool
	rootInherited bool
	result        SessionLogUsage
}

func ReadClaudeSessionUsage(r io.Reader) (SessionLogUsage, error) {
	reader := newClaudeTotalsReader()
	if err := reader.read(r); err != nil {
		return SessionLogUsage{}, err
	}
	return reader.usage()
}

func newClaudeTotalsReader() *claudeTotalsReader {
	return &claudeTotalsReader{
		marks:    map[string]*claudeModelMark{},
		buckets:  map[[2]string]*claudeBucket{},
		messages: claudeMessages{},
		requests: map[string]bool{},
	}
}

func (r *claudeTotalsReader) read(in io.Reader) error {
	lines := bufio.NewReader(in)
	for {
		line, err := lines.ReadBytes('\n')
		if len(line) > 0 {
			r.observe(line)
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read Claude Code log: %w", err)
		}
	}
}

func (r *claudeTotalsReader) usage() (SessionLogUsage, error) {
	if r.totals == 0 {
		if r.forkedRoot() {
			return r.messages.matchingRequests(r.requests).usage()
		}
		return r.messages.usage()
	}
	for model, mark := range r.marks {
		if mark.costMissing {
			r.forgetCosts(model, mark.costMissingDays)
		}
	}
	r.result.Usage = claudeBucketUsage(r.buckets)
	if len(r.result.Usage) == 0 {
		return SessionLogUsage{}, errNoClaudeSessionUsage
	}
	return r.result, nil
}

func (r *claudeTotalsReader) startChildren() {
	if !r.child {
		r.rootInherited = r.messages.inherited(r.requests)
		r.child = true
	}
}

func (r *claudeTotalsReader) forkedRoot() bool {
	if r.child {
		return r.rootInherited
	}
	return r.messages.inherited(r.requests)
}

func (r *claudeTotalsReader) observe(line []byte) {
	var entry claudeLogEntry
	if json.Unmarshal(line, &entry) != nil {
		return
	}
	if entry.Type == claudeRequestEntryType && entry.ID != "" {
		r.requests[entry.ID] = true
		r.localRequests = r.localRequests || !r.child
	}
	if entry.Type == claudeTotalsEntryType {
		if r.child {
			return
		}
		var models map[string]json.RawMessage
		if json.Unmarshal(entry.ModelUsage, &models) != nil || models == nil {
			r.result.Partial = true
			return
		}
		r.total(models)
		return
	}
	var at time.Time
	if json.Unmarshal(entry.Timestamp, &at) != nil || at.IsZero() {
		return
	}
	r.lastTime = at
	r.earliestDay = earlierDay(r.earliestDay, SessionDay(at))
	if r.totals == 0 && entry.Type == claudeMessageEntryType {
		r.messages.observe(at, entry.Message, claudeMessageSource{
			requestRef:          entry.RequestRef,
			beforeLocalRequests: !r.child && !r.localRequests,
		})
	}
}

func (r *claudeTotalsReader) total(models map[string]json.RawMessage) {
	read := map[string]claudeModelTotal{}
	var unreadable []string
	for model, raw := range models {
		if !sessionModelPattern.MatchString(model) {
			r.result.Partial = true
			continue
		}
		total, ok := decodeClaudeModelTotal(raw)
		if !ok {
			r.result.Partial = true
			unreadable = append(unreadable, model)
			continue
		}
		read[model] = total
	}
	for _, model := range unreadable {
		r.mark(model).leaveUnresolved(r.earliestDay)
	}
	if len(read) == 0 {
		r.result.Partial = true
		return
	}
	inherited := r.totals == 0 && r.messages.inherited(r.requests)
	before := r.messages
	if inherited {
		for _, message := range before {
			r.mark(message.model)
		}
	}
	r.totals++
	r.messages = nil
	intervalDay := r.earliestDay
	r.earliestDay = ""
	var contributions []claudeContribution
	for model, total := range read {
		mark := r.mark(model)
		baseline := inherited || mark.inheritedBaseline
		mark.inheritedBaseline = false
		contribution, fell := advanceClaudeMark(mark, model, total)
		if fell {
			r.result.Partial = true
		}
		contribution.since = mark.resolve(intervalDay)
		if baseline {
			r.result.Partial = true
			if mark.costMissing {
				mark.noteCostMissingDay("")
			}
		}
		if !baseline && (!contribution.zero() || contribution.closesGap) {
			contributions = append(contributions, contribution)
		}
	}
	for model, mark := range r.marks {
		if _, ok := read[model]; !ok {
			r.result.Partial = true
			mark.leaveUnresolved(intervalDay)
			mark.inheritedBaseline = mark.inheritedBaseline || inherited
		}
	}
	if inherited {
		r.result.Partial = true
		before.matchingRequests(r.requests).addTo(r.buckets)
		return
	}
	r.assign(contributions)
}

func (r *claudeTotalsReader) mark(model string) *claudeModelMark {
	mark := r.marks[model]
	if mark == nil {
		mark = &claudeModelMark{}
		r.marks[model] = mark
	}
	return mark
}

func advanceClaudeMark(mark *claudeModelMark, model string, total claudeModelTotal) (claudeContribution, bool) {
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
	if total.CostUSD == nil {
		mark.costMissing = true
		return contribution, fell
	}
	contribution.closesGap = mark.costMissing
	if cost := *total.CostUSD; cost < mark.cost {
		fell = true
		if mark.costMissing {
			mark.costUnrecoverable = true
		}
	} else {
		contribution.cost = cost - mark.cost
		mark.cost = cost
	}
	return contribution, fell
}

func (r *claudeTotalsReader) assign(contributions []claudeContribution) {
	if len(contributions) == 0 {
		return
	}
	if r.lastTime.IsZero() {
		r.result.Partial = true
		for _, c := range contributions {
			r.settleCost(c, "")
		}
		return
	}
	day := SessionDay(r.lastTime)
	for _, c := range contributions {
		if !c.zero() {
			if c.since != "" && c.since < day {
				r.result.ApproximateDays = true
			}
			r.add(day, c)
		}
		r.settleCost(c, day)
	}
}

func (r *claudeTotalsReader) add(day string, c claudeContribution) {
	bucket := claudeBucketFor(r.buckets, day, c.model)
	bucket.counts.add(c.counts)
	bucket.cost += c.cost
}

func claudeBucketFor(buckets map[[2]string]*claudeBucket, day, model string) *claudeBucket {
	key := [2]string{day, model}
	bucket := buckets[key]
	if bucket == nil {
		bucket = &claudeBucket{}
		buckets[key] = bucket
	}
	return bucket
}

func (r *claudeTotalsReader) settleCost(c claudeContribution, day string) {
	mark := r.marks[c.model]
	if !mark.costMissing || c.zero() && !c.closesGap {
		return
	}
	mark.noteCostMissingDay(day)
	if c.closesGap {
		r.forgetCosts(c.model, mark.closeCostGap())
	}
}

func (r *claudeTotalsReader) forgetCosts(model string, days []string) {
	for _, day := range days {
		if bucket := r.buckets[[2]string{day, model}]; bucket != nil {
			bucket.costUnknown = true
		}
	}
}

func claudeBucketUsage(buckets map[[2]string]*claudeBucket) []SessionUsage {
	usage := make([]SessionUsage, 0, len(buckets))
	for key, bucket := range buckets {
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
		if !bucket.costUnknown {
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

func decodeClaudeModelTotal(raw json.RawMessage) (claudeModelTotal, bool) {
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
