package store

import (
	"encoding/json"
	"fmt"
	"time"
)

const claudeMessageEntryType = "assistant"

var errNoClaudeSessionUsage = fmt.Errorf("read Claude Code log: %w", ErrNoSessionUsage)

type claudeMessage struct {
	ID    string              `json:"id"`
	Model string              `json:"model"`
	Usage *claudeMessageUsage `json:"usage"`
}

type claudeMessageUsage struct {
	InputTokens              *int64 `json:"input_tokens"`
	OutputTokens             *int64 `json:"output_tokens"`
	CacheReadInputTokens     int64  `json:"cache_read_input_tokens"`
	CacheCreationInputTokens int64  `json:"cache_creation_input_tokens"`
}

func (u *claudeMessageUsage) counts() (claudeCounts, bool) {
	if u == nil || u.InputTokens == nil || u.OutputTokens == nil {
		return claudeCounts{}, false
	}
	counts := claudeCounts{
		input:      *u.InputTokens,
		output:     *u.OutputTokens,
		cacheRead:  u.CacheReadInputTokens,
		cacheWrite: u.CacheCreationInputTokens,
	}
	if min(counts.input, counts.output, counts.cacheRead, counts.cacheWrite) < 0 {
		return claudeCounts{}, false
	}
	return counts, true
}

type claudeMessageCount struct {
	day    string
	model  string
	counts claudeCounts
}

type claudeMessages map[string]*claudeMessageCount

func (m claudeMessages) observe(at time.Time, raw json.RawMessage) {
	var message claudeMessage
	if json.Unmarshal(raw, &message) != nil || message.ID == "" || !sessionModelPattern.MatchString(message.Model) {
		return
	}
	counts, ok := message.Usage.counts()
	if !ok {
		return
	}
	seen := m[message.ID]
	if seen == nil {
		m[message.ID] = &claudeMessageCount{day: SessionDay(at), model: message.Model, counts: counts}
		return
	}
	seen.counts = claudeCounts{
		input:      max(seen.counts.input, counts.input),
		output:     max(seen.counts.output, counts.output),
		cacheRead:  max(seen.counts.cacheRead, counts.cacheRead),
		cacheWrite: max(seen.counts.cacheWrite, counts.cacheWrite),
	}
}

func (m claudeMessages) usage() (SessionLogUsage, error) {
	buckets := map[[2]string]*claudeBucket{}
	for _, message := range m {
		if message.counts.zero() {
			continue
		}
		bucket := claudeBucketFor(buckets, message.day, message.model)
		bucket.counts.add(message.counts)
		bucket.costUnknown = true
	}
	if len(buckets) == 0 {
		return SessionLogUsage{}, errNoClaudeSessionUsage
	}
	return SessionLogUsage{Partial: true, Usage: claudeBucketUsage(buckets)}, nil
}
