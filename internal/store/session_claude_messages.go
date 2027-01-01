package store

import (
	"encoding/json"
	"fmt"
	"time"
)

const claudeMessageEntryType = "assistant"

var errNoClaudeSessionUsage = fmt.Errorf("read Claude Code log: %w", ErrNoSessionUsage)

type claudeMessage struct {
	ID    string          `json:"id"`
	Model string          `json:"model"`
	Usage json.RawMessage `json:"usage"`
}

type claudeMessageUsage struct {
	InputTokens              *int64 `json:"input_tokens"`
	OutputTokens             *int64 `json:"output_tokens"`
	CacheReadInputTokens     int64  `json:"cache_read_input_tokens"`
	CacheCreationInputTokens int64  `json:"cache_creation_input_tokens"`
}

func (u *claudeMessageUsage) counts() (claudeCounts, bool) {
	if u.InputTokens == nil || u.OutputTokens == nil {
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

type claudeRequest struct {
	log int
	id  string
}

type claudeForkEvidence struct {
	references map[claudeRequest]bool
	models     map[string]bool
}

func (e claudeForkEvidence) inherited(requests map[claudeRequest]bool) bool {
	copied, local := false, false
	for ref, beforeFirstRequest := range e.references {
		if requests[ref] {
			local = true
		} else if beforeFirstRequest {
			copied = true
		}
	}
	return copied && local
}

type claudeMessageCount struct {
	day, model string
	requestRef claudeRequest
	counts     claudeCounts
}

type claudeMessages map[string]*claudeMessageCount

func (r *claudeTotalsReader) observeMessage(at time.Time, entry claudeLogEntry) {
	ref := claudeRequest{log: r.logIndex, id: entry.RequestRef}
	if r.logIndex == 0 && ref.id != "" {
		r.evidence.references[ref] = r.evidence.references[ref] || len(r.requests) == 0
	}
	var message claudeMessage
	if json.Unmarshal(entry.Message, &message) != nil || !sessionModelPattern.MatchString(message.Model) {
		return
	}
	if r.logIndex == 0 {
		r.evidence.models[message.Model] = true
	}
	if message.ID == "" {
		return
	}
	seen := r.messages[message.ID]
	if seen == nil {
		seen = &claudeMessageCount{}
		r.messages[message.ID] = seen
	}
	if seen.requestRef.id == "" {
		seen.requestRef = ref
	}
	seen.observeUsage(at, message)
}

func (seen *claudeMessageCount) observeUsage(at time.Time, message claudeMessage) {
	var usage claudeMessageUsage
	if at.IsZero() || json.Unmarshal(message.Usage, &usage) != nil {
		return
	}
	counts, ok := usage.counts()
	if !ok {
		return
	}
	if seen.day == "" {
		seen.day, seen.model = SessionDay(at), message.Model
	}
	seen.counts = claudeCounts{
		input:      max(seen.counts.input, counts.input),
		output:     max(seen.counts.output, counts.output),
		cacheRead:  max(seen.counts.cacheRead, counts.cacheRead),
		cacheWrite: max(seen.counts.cacheWrite, counts.cacheWrite),
	}
}

func (m claudeMessages) matchingRequests(requests map[claudeRequest]bool) claudeMessages {
	local := claudeMessages{}
	for id, message := range m {
		if requests[message.requestRef] {
			local[id] = message
		}
	}
	return local
}

func (m claudeMessages) addTo(buckets map[[2]string]*claudeBucket) {
	for _, message := range m {
		if message.counts.zero() {
			continue
		}
		bucket := claudeBucketFor(buckets, message.day, message.model)
		bucket.counts.add(message.counts)
		bucket.costUnknown = true
	}
}

func (m claudeMessages) usage() (SessionLogUsage, error) {
	buckets := map[[2]string]*claudeBucket{}
	m.addTo(buckets)
	if len(buckets) == 0 {
		return SessionLogUsage{}, errNoClaudeSessionUsage
	}
	return SessionLogUsage{Partial: true, Usage: claudeBucketUsage(buckets)}, nil
}
