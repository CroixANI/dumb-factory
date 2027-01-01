package store

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"time"

	"dumb-factory/internal/runner"
)

const maxCodexLogLine = 4 << 20

const codexUsageRecordType = "token_usage_record"

var ErrNoCodexCallRecords = errors.New("codex log has no token_usage_record entries")

var codexUsageMarker = []byte(codexUsageRecordType)

type codexUsageKey struct {
	day, model string
}

type CodexUsageCounter struct {
	responses map[string]bool
	usage     map[codexUsageKey]SessionTokens
	partial   bool
}

func NewCodexUsageCounter() *CodexUsageCounter {
	return &CodexUsageCounter{responses: map[string]bool{}, usage: map[codexUsageKey]SessionTokens{}}
}

func (c *CodexUsageCounter) Partial() bool { return c.partial }

func (c *CodexUsageCounter) Usage() []SessionUsage {
	usage := make([]SessionUsage, 0, len(c.usage))
	for key, tokens := range c.usage {
		usage = append(usage, SessionUsage{Day: key.day, Model: key.model, SessionTokens: tokens})
	}
	slices.SortFunc(usage, func(a, b SessionUsage) int {
		if a.Day != b.Day {
			return cmp.Compare(a.Day, b.Day)
		}
		return cmp.Compare(a.Model, b.Model)
	})
	return usage
}

func (c *CodexUsageCounter) AddLog(r io.Reader, log SessionLogMeta) error {
	if !ValidSessionID(log.ID) {
		return fmt.Errorf("invalid codex thread ID %q", log.ID)
	}
	scan := &codexLogScan{
		counter:   c,
		log:       log,
		responses: map[string]bool{},
		usage:     map[codexUsageKey]SessionTokens{},
	}
	if err := eachSessionLogLine(r, maxCodexLogLine, scan.line); err != nil {
		return fmt.Errorf("read codex log of %s: %w", log.ID, err)
	}
	if scan.records == 0 {
		return fmt.Errorf("%w: %s", ErrNoCodexCallRecords, log.ID)
	}
	for id := range scan.responses {
		c.responses[id] = true
	}
	for key, tokens := range scan.usage {
		c.usage[key] = addSessionTokens(c.usage[key], tokens)
	}
	c.partial = c.partial || scan.partial
	return nil
}

type codexLogScan struct {
	counter   *CodexUsageCounter
	log       SessionLogMeta
	responses map[string]bool
	usage     map[codexUsageKey]SessionTokens
	records   int
	partial   bool

	highTotal        *int64
	tokensSinceTotal int64
	baselineLost     bool
}

type codexLogEntry struct {
	Timestamp string          `json:"timestamp"`
	Type      string          `json:"type"`
	Payload   json.RawMessage `json:"payload"`
}

type codexUsageRecord struct {
	Type        string          `json:"type"`
	ThreadID    string          `json:"thread_id"`
	ResponseID  string          `json:"response_id"`
	Model       string          `json:"model"`
	Usage       json.RawMessage `json:"usage"`
	ThreadTotal json.RawMessage `json:"thread_total_usage"`
}

func (s *codexLogScan) line(line []byte, terminated bool) {
	if !bytes.Contains(line, codexUsageMarker) {
		return
	}
	var entry codexLogEntry
	var record codexUsageRecord
	if json.Unmarshal(line, &entry) != nil || (len(entry.Payload) > 0 && json.Unmarshal(entry.Payload, &record) != nil) {
		s.partial = s.partial || terminated
		return
	}
	if entry.Type != codexUsageRecordType && (entry.Type != "event_msg" || record.Type != codexUsageRecordType) {
		return
	}
	s.records++
	if record.ThreadID != s.log.ID {
		s.partial = s.partial || record.ThreadID == ""
		return
	}
	if record.ResponseID == "" {
		s.partial = true
		return
	}
	call, callTokens, ok := codexCallTokens(record.Usage)
	if s.responses[record.ResponseID] || s.counter.responses[record.ResponseID] {
		s.raiseThreadTotal(record.ThreadTotal, callTokens, ok)
		return
	}
	s.checkThreadTotal(record.ThreadTotal, callTokens, ok)
	at, err := time.Parse(time.RFC3339Nano, entry.Timestamp)
	if !ok || err != nil || !sessionModelPattern.MatchString(record.Model) {
		s.partial = true
		return
	}
	s.responses[record.ResponseID] = true
	key := codexUsageKey{day: SessionDay(at), model: record.Model}
	s.usage[key] = addSessionTokens(s.usage[key], call)
}

func (s *codexLogScan) checkThreadTotal(raw json.RawMessage, call int64, callKnown bool) {
	_, total, totalKnown := codexCallTokens(raw)
	if !totalKnown {
		s.tokensSinceTotal += call
		return
	}
	base, baseKnown := s.baselineTotal()
	switch {
	case s.highTotal != nil && total < *s.highTotal:
		s.partial = true
	case callKnown && baseKnown && total-base > s.tokensSinceTotal+call:
		s.partial = true
	}
	s.recordThreadTotal(total)
}

func (s *codexLogScan) raiseThreadTotal(raw json.RawMessage, call int64, callKnown bool) {
	_, total, known := codexCallTokens(raw)
	switch {
	case !known && callKnown:
		s.tokensSinceTotal += call
	case !known:
		s.baselineLost = true
	case s.highTotal == nil || total > *s.highTotal:
		s.recordThreadTotal(total)
	}
}

func (s *codexLogScan) recordThreadTotal(total int64) {
	s.tokensSinceTotal = 0
	s.baselineLost = false
	if s.highTotal == nil || total > *s.highTotal {
		s.highTotal = &total
	}
}

func (s *codexLogScan) baselineTotal() (int64, bool) {
	switch {
	case s.baselineLost:
		return 0, false
	case s.highTotal != nil:
		return *s.highTotal, true
	case s.log.ParentID != "" || s.log.ForkedFrom != "":
		return 0, false
	}
	return 0, true
}

func codexCallTokens(raw json.RawMessage) (SessionTokens, int64, bool) {
	m := runner.CodexUsageMetrics(raw)
	if m.InputTokens == nil || m.OutputTokens == nil {
		return SessionTokens{}, 0, false
	}
	tokens := SessionTokens{
		InputTokens:     m.InputTokens,
		OutputTokens:    m.OutputTokens,
		CacheReadTokens: m.CacheReadTokens,
		ReasoningTokens: m.ReasoningTokens,
	}
	return tokens, *m.InputTokens + *m.OutputTokens, true
}

func addSessionTokens(total, next SessionTokens) SessionTokens {
	return SessionTokens{
		InputTokens:      sumSessionCount(total.InputTokens, next.InputTokens),
		OutputTokens:     sumSessionCount(total.OutputTokens, next.OutputTokens),
		CacheReadTokens:  sumSessionCount(total.CacheReadTokens, next.CacheReadTokens),
		CacheWriteTokens: sumSessionCount(total.CacheWriteTokens, next.CacheWriteTokens),
		ReasoningTokens:  sumSessionCount(total.ReasoningTokens, next.ReasoningTokens),
	}
}

func sumSessionCount(a, b *int64) *int64 {
	if a == nil && b == nil {
		return nil
	}
	sum := knownCount(a) + knownCount(b)
	return &sum
}

func eachSessionLogLine(r io.Reader, limit int, fn func(line []byte, terminated bool)) error {
	br := bufio.NewReaderSize(r, sessionLogHeadBuffer)
	var line []byte
	oversized := false
	for {
		chunk, err := br.ReadSlice('\n')
		if !oversized && len(line)+len(chunk) > limit {
			oversized, line = true, line[:0]
		}
		if !oversized {
			line = append(line, chunk...)
		}
		switch {
		case err == nil:
			if !oversized {
				fn(bytes.TrimRight(line, "\r\n"), true)
			}
			line, oversized = line[:0], false
		case errors.Is(err, bufio.ErrBufferFull):
		case errors.Is(err, io.EOF):
			if !oversized && len(bytes.TrimSpace(line)) > 0 {
				fn(line, false)
			}
			return nil
		default:
			return err
		}
	}
}
