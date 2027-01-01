package runner

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const harnessLineLimit = 16 << 20

const progressLabelLimit = 80

type Progress struct {
	Role     string
	Provider string
	Label    string
	Turn     int
	At       time.Time
}

type ProgressFunc func(Progress)

type Metrics struct {
	NumTurns         *int
	InputTokens      *int64
	OutputTokens     *int64
	CacheReadTokens  *int64
	CacheWriteTokens *int64
	ReasoningTokens  *int64
	CostUSD          *float64
	CommandTime      *CommandTime
}

func (m Metrics) orElse(other Metrics) Metrics {
	if m.NumTurns == nil {
		m.NumTurns = other.NumTurns
	}
	for _, pair := range []struct{ dst, src **int64 }{
		{&m.InputTokens, &other.InputTokens},
		{&m.OutputTokens, &other.OutputTokens},
		{&m.CacheReadTokens, &other.CacheReadTokens},
		{&m.CacheWriteTokens, &other.CacheWriteTokens},
		{&m.ReasoningTokens, &other.ReasoningTokens},
	} {
		if *pair.dst == nil {
			*pair.dst = *pair.src
		}
	}
	if m.CostUSD == nil {
		m.CostUSD = other.CostUSD
	}
	if m.CommandTime == nil {
		m.CommandTime = other.CommandTime
	}
	return m
}

func optionalCount(raw json.RawMessage) *int64 {
	if len(raw) == 0 || isJSONNull(raw) {
		return nil
	}
	var n int64
	if err := json.Unmarshal(raw, &n); err != nil || n < 0 {
		return nil
	}
	return &n
}

func optionalCost(raw json.RawMessage) *float64 {
	if len(raw) == 0 || isJSONNull(raw) {
		return nil
	}
	var f float64
	if err := json.Unmarshal(raw, &f); err != nil || f < 0 {
		return nil
	}
	return &f
}

func addCount(total, n *int64) *int64 {
	switch {
	case n == nil:
		return total
	case total == nil:
		v := *n
		return &v
	default:
		v := *total + *n
		return &v
	}
}

func decodeUsage(raw json.RawMessage) map[string]json.RawMessage {
	var usage map[string]json.RawMessage
	if len(raw) == 0 || json.Unmarshal(raw, &usage) != nil {
		return nil
	}
	return usage
}

func includedCount(subset, total *int64) *int64 {
	if subset == nil || (total != nil && *subset > *total) {
		return nil
	}
	return subset
}

func usageMetrics(raw json.RawMessage) Metrics {
	usage := decodeUsage(raw)
	if usage == nil {
		return Metrics{}
	}
	m := Metrics{
		CacheWriteTokens: optionalCount(usage["cache_creation_input_tokens"]),
		CacheReadTokens:  optionalCount(usage["cache_read_input_tokens"]),
		OutputTokens:     optionalCount(usage["output_tokens"]),
	}
	if base := optionalCount(usage["input_tokens"]); base != nil {
		m.InputTokens = addCount(addCount(base, m.CacheWriteTokens), m.CacheReadTokens)
	}
	return m
}

func codexUsageMetrics(raw json.RawMessage) Metrics {
	usage := decodeUsage(raw)
	if usage == nil {
		return Metrics{}
	}
	m := Metrics{InputTokens: optionalCount(usage["input_tokens"]), OutputTokens: optionalCount(usage["output_tokens"])}
	m.CacheReadTokens = includedCount(optionalCount(usage["cached_input_tokens"]), m.InputTokens)
	m.ReasoningTokens = includedCount(optionalCount(usage["reasoning_output_tokens"]), m.OutputTokens)
	return m
}

type cumulativeCount struct {
	latest *int64
	reset  bool
}

func (c *cumulativeCount) observe(n *int64) {
	if n == nil {
		return
	}
	if c.latest != nil && *n < *c.latest {
		c.reset = true
	}
	c.latest = n
}

func (c *cumulativeCount) value() *int64 {
	if c.reset {
		return nil
	}
	return c.latest
}

type cumulativeUsage struct {
	input, output, cacheRead, reasoning cumulativeCount
}

func (u *cumulativeUsage) observe(m Metrics) {
	u.input.observe(m.InputTokens)
	u.output.observe(m.OutputTokens)
	u.cacheRead.observe(m.CacheReadTokens)
	u.reasoning.observe(m.ReasoningTokens)
}

func (u *cumulativeUsage) metrics() Metrics {
	return Metrics{
		InputTokens:     u.input.value(),
		OutputTokens:    u.output.value(),
		CacheReadTokens: u.cacheRead.value(),
		ReasoningTokens: u.reasoning.value(),
	}
}

func envelopeMetrics(top map[string]json.RawMessage) Metrics {
	m := usageMetrics(top["usage"])
	if n := optionalCount(top["num_turns"]); n != nil && *n <= int64(^uint32(0)>>1) {
		turns := int(*n)
		m.NumTurns = &turns
	}
	m.CostUSD = optionalCost(top["total_cost_usd"])
	return m
}

type resultTotals struct {
	results    int
	metrics    Metrics
	durationMS int64
}

type resultTotaler interface {
	resultTotals() resultTotals
}

type usageAdapter interface {
	outputUsage(output []byte) Metrics
}

func (m Metrics) withTokens(tokens Metrics) Metrics {
	m.InputTokens = tokens.InputTokens
	m.OutputTokens = tokens.OutputTokens
	m.CacheReadTokens = tokens.CacheReadTokens
	m.CacheWriteTokens = tokens.CacheWriteTokens
	m.ReasoningTokens = tokens.ReasoningTokens
	return m
}

func (t *resultTotals) add(env agentEnvelope) {
	t.results++
	t.durationMS += env.DurationMS
	next := env.metrics
	if t.results == 1 {
		t.metrics = next
		return
	}
	total := &t.metrics
	if total.NumTurns != nil && next.NumTurns != nil {
		turns := *total.NumTurns + *next.NumTurns
		total.NumTurns = &turns
	} else {
		total.NumTurns = nil
	}
	for _, pair := range []struct{ total, next **int64 }{
		{&total.InputTokens, &next.InputTokens},
		{&total.OutputTokens, &next.OutputTokens},
		{&total.CacheReadTokens, &next.CacheReadTokens},
		{&total.CacheWriteTokens, &next.CacheWriteTokens},
		{&total.ReasoningTokens, &next.ReasoningTokens},
	} {
		if *pair.total == nil || *pair.next == nil {
			*pair.total = nil
		} else {
			*pair.total = addCount(*pair.total, *pair.next)
		}
	}
	if next.CostUSD == nil || *next.CostUSD > 0 || total.CostUSD == nil {
		total.CostUSD = next.CostUSD
	}
}

func sanitizeProgressLabel(s string) string {
	var sb strings.Builder
	space := false
	for _, r := range s {
		if r == utf8.RuneError || !unicode.IsPrint(r) || unicode.IsSpace(r) {
			space = sb.Len() > 0
			continue
		}
		need := utf8.RuneLen(r)
		if space {
			need++
		}
		if sb.Len()+need > progressLabelLimit {
			break
		}
		if space {
			sb.WriteByte(' ')
			space = false
		}
		sb.WriteRune(r)
	}
	return sb.String()
}

type progressEmitter struct {
	fn       ProgressFunc
	role     string
	provider string
	label    string
	turn     int
	now      func() time.Time
}

func (e *progressEmitter) emit(label string, turn int) {
	if e == nil || e.fn == nil {
		return
	}
	label = sanitizeProgressLabel(label)
	if label == "" || (label == e.label && turn == e.turn) {
		return
	}
	e.label, e.turn = label, turn
	now := time.Now
	if e.now != nil {
		now = e.now
	}
	e.fn(Progress{Role: e.role, Provider: e.provider, Label: label, Turn: turn, At: now()})
}

type streamDecoder interface {
	line(b []byte)
	oversized(limit int, record *oversizedRecord)
	discriminator() string
	result() (payload []byte, legacy bool, err error)
	metrics() Metrics
}

func newStreamDecoder(inv *harnessInvocation, progress *progressEmitter, onLimits LimitsFunc, now func() time.Time) streamDecoder {
	switch inv.provider {
	case ProviderAntigravity:
		return &agyDecoder{progress: progress, allowLegacy: !inv.agyStream}
	case ProviderCodex:
		return &codexDecoder{progress: progress, commands: newCommandTracker(now)}
	default:
		d := &claudeDecoder{progress: progress, onLimits: onLimits}
		if inv.provider == ProviderClaude {
			d.commands = newCommandTracker(now)
		}
		return d
	}
}

type lineSplitter struct {
	limit    int
	dec      streamDecoder
	buf      []byte
	dropping bool
	record   oversizedRecord
}

func (s *lineSplitter) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) > 0 {
		i := bytes.IndexByte(p, '\n')
		chunk := p
		if i >= 0 {
			chunk = p[:i]
			p = p[i+1:]
		} else {
			p = nil
		}
		if !s.dropping && len(chunk) > s.limit-len(s.buf) {
			s.dropping = true
			s.record = oversizedRecord{}
			s.record.write(s.buf, s.dec.discriminator())
			s.buf = s.buf[:0]
		}
		if s.dropping {
			s.record.write(chunk, s.dec.discriminator())
		} else {
			s.buf = append(s.buf, chunk...)
		}
		if i >= 0 {
			s.emit()
		}
	}
	return n, nil
}

func (s *lineSplitter) flush() {
	if len(s.buf) > 0 || s.dropping {
		s.emit()
	}
}

func (s *lineSplitter) emit() {
	if s.dropping {
		s.dec.oversized(s.limit, &s.record)
	} else {
		line := bytes.TrimSpace(s.buf)
		if len(line) > 0 {
			s.dec.line(line)
		}
	}
	s.buf = s.buf[:0]
	s.dropping = false
}

var (
	errNoTerminalResult   = errors.New("stream ended without a terminal result")
	errNoStructuredOutput = errors.New("no structured output")
)

func missingResultErr(provider string, exceededLimit int) error {
	if exceededLimit > 0 {
		return fmt.Errorf("%s %w (a record larger than %d bytes was skipped): %w", provider, errNoTerminalResult, exceededLimit, errOutputTooLarge)
	}
	return fmt.Errorf("%s %w", provider, errNoTerminalResult)
}

type claudeDecoder struct {
	progress      *progressEmitter
	commands      *commandTracker
	payload       []byte
	totals        resultTotals
	sessionID     string
	contradiction string
	failed        bool
	structured    bool
	unfinished    bool
	sawEvent      bool
	untypedObject bool
	exceededLimit int
	ambiguous     bool
	turn          int
	lastMsgID     string
	rateLimit     quotaSignal
	onLimits      LimitsFunc
}

func (d *claudeDecoder) line(b []byte) {
	arrived := d.commands.arrival()
	var ev struct {
		Type    string          `json:"type"`
		Subtype string          `json:"subtype"`
		Message json.RawMessage `json:"message"`
		Parent  json.RawMessage `json:"parent_tool_use_id"`
		Replay  json.RawMessage `json:"isReplay"`
	}
	if json.Unmarshal(b, &ev) != nil {
		d.commands.markPartial()
		d.unfinished = d.unfinished || b[0] == '{'
		return
	}
	if ev.Type == "" {
		d.untypedObject = d.untypedObject || b[0] == '{'
		return
	}
	d.sawEvent = true
	switch ev.Type {
	case "result":
		d.terminalResult(b)
	case "rate_limit_event":
		if sig, ok := decodeClaudeRateLimit(b); ok {
			d.rateLimit = sig
		}
		d.reportLimits(b)
	case "system":
		if ev.Subtype == "init" {
			d.unfinished = true
			d.progress.emit("started", d.turn)
		}
	case "user":
		if !bytes.Equal(ev.Replay, []byte("true")) {
			d.commands.claudeMessage(arrived, ev.Type, ev.Message)
		}
	case "assistant":
		if !bytes.Equal(ev.Replay, []byte("true")) {
			d.commands.claudeMessage(arrived, ev.Type, ev.Message)
		}
		if len(ev.Parent) == 0 || isJSONNull(ev.Parent) {
			d.unfinished = true
		}
		var msg struct {
			ID      string `json:"id"`
			Content []struct {
				Type string `json:"type"`
				Name string `json:"name"`
			} `json:"content"`
		}
		if len(ev.Message) == 0 || isJSONNull(ev.Message) || json.Unmarshal(ev.Message, &msg) != nil {
			return
		}
		if msg.ID == "" || msg.ID != d.lastMsgID {
			d.turn++
			d.lastMsgID = msg.ID
		}
		label := "responding"
		for _, c := range msg.Content {
			switch {
			case c.Type == "tool_use" && c.Name != "":
				label = "tool " + c.Name
			case c.Type == "thinking":
				label = "thinking"
			}
		}
		d.progress.emit(label, d.turn)
	}
}

func (d *claudeDecoder) reportLimits(b []byte) {
	if d.onLimits == nil {
		return
	}
	if windows, ok := decodeClaudeLimits(b); ok {
		d.onLimits(LimitReading{Provider: ProviderClaude, Source: LimitSourceClaudeStream, ObservedAt: time.Now(), Windows: windows})
	}
}

func (d *claudeDecoder) terminalResult(b []byte) {
	var top map[string]json.RawMessage
	_ = json.Unmarshal(b, &top)
	var env agentEnvelope
	envelopeErr := decodeEnvelope(top, &env)

	first := d.totals.results == 0
	if first {
		d.sessionID = env.SessionID
	}
	switch {
	case !resultInSequence(top["result_index"], d.totals.results):
		d.contradict("a result is missing or out of order")
	case first && !promptOrigin(top["origin"]):
		d.contradict("the first result does not answer the factory prompt")
	case !first && !followUpOrigin(top["origin"]):
		d.contradict("a further result is not from a follow-up turn")
	case !first && (env.SessionID == "" || env.SessionID != d.sessionID):
		d.contradict("a further result is not from the same session")
	}
	d.totals.add(env)
	d.unfinished = false
	failed := envelopeErr != nil || env.IsError || hasErrorPrefix(env.Subtype)
	if failed || !d.failed {
		d.payload = append(d.payload[:0], b...)
	}
	d.failed = d.failed || failed
	d.structured = len(env.StructuredOutput) > 0 && !isJSONNull(env.StructuredOutput)
	if !d.failed && env.NumTurns > 0 {
		d.rateLimit = quotaSignal{}
	}
}

func (d *claudeDecoder) contradict(reason string) {
	if d.contradiction == "" {
		d.contradiction = reason
	}
}

func resultInSequence(raw json.RawMessage, position int) bool {
	if len(raw) == 0 || isJSONNull(raw) {
		return true
	}
	index := optionalCount(raw)
	return index != nil && *index == int64(position)
}

type resultOrigin struct {
	Kind         string          `json:"kind"`
	Subkind      json.RawMessage `json:"subkind"`
	SenderTaskID string          `json:"senderTaskId"`
	FromSession  json.RawMessage `json:"fromSession"`
	PeerPID      json.RawMessage `json:"verifiedPeerPid"`
}

func promptOrigin(raw json.RawMessage) bool {
	if len(raw) == 0 || isJSONNull(raw) {
		return true
	}
	var origin resultOrigin
	return json.Unmarshal(raw, &origin) == nil && origin.Kind == "human"
}

func followUpOrigin(raw json.RawMessage) bool {
	var origin resultOrigin
	if len(raw) == 0 || json.Unmarshal(raw, &origin) != nil {
		return false
	}
	switch origin.Kind {
	case "task-notification":
		return origin.Subkind == nil
	case "auto-continuation":
		return true
	case "peer":
		return origin.SenderTaskID != "" && origin.FromSession == nil && origin.PeerPID == nil
	default:
		return false
	}
}

func (*claudeDecoder) discriminator() string { return "type" }

func (d *claudeDecoder) oversized(limit int, record *oversizedRecord) {
	d.commands.markPartial()
	d.exceededLimit = limit
	if !record.plainText && !record.progress() {
		d.ambiguous = true
	}
	if record.kind == "assistant" {
		d.unfinished = true
	}
}

func (d *claudeDecoder) result() ([]byte, bool, error) {
	switch {
	case d.ambiguous && d.totals.results > 0:
		return nil, false, fmt.Errorf("ambiguous claude terminal result: %w", errOutputTooLarge)
	case d.failed:
		return d.payload, false, nil
	case d.unfinished && d.totals.results > 0:
		return nil, false, fmt.Errorf("claude started another turn after result %d: %w", d.totals.results, errNoTerminalResult)
	case d.contradiction != "":
		return nil, false, fmt.Errorf("contradictory claude stream with %d terminal results: %s", d.totals.results, d.contradiction)
	case d.totals.results > 1 && !d.structured:
		return nil, false, fmt.Errorf("the last of %d claude terminal results has %w", d.totals.results, errNoStructuredOutput)
	case d.totals.results > 0:
		return d.payload, false, nil
	case !d.sawEvent && d.exceededLimit == 0:
		return nil, true, nil
	default:
		return nil, false, missingResultErr("claude", d.exceededLimit)
	}
}

func (d *claudeDecoder) metrics() Metrics {
	m := d.commands.measured()
	if m == nil || !d.untypedObject {
		return Metrics{CommandTime: m}
	}
	if d.sawEvent {
		m.Partial = true
	} else if !m.Partial {
		return Metrics{}
	}
	return Metrics{CommandTime: m}
}

func (d *claudeDecoder) quotaSignal() quotaSignal { return d.rateLimit }

func (d *claudeDecoder) resultTotals() resultTotals { return d.totals }

type codexDecoder struct {
	progress *progressEmitter
	commands *commandTracker
	turn     int
	usage    cumulativeUsage
	failed   bool
	unread   int
}

func (d *codexDecoder) line(b []byte) {
	arrived := d.commands.arrival()
	var ev struct {
		Type  string          `json:"type"`
		Item  *codexItem      `json:"item"`
		Usage json.RawMessage `json:"usage"`
	}
	if json.Unmarshal(b, &ev) != nil || ev.Type == "" {
		d.commands.markPartial()
		return
	}
	switch ev.Type {
	case "turn.started":
		d.turn++
		d.progress.emit("turn started", d.turn)
	case "item.started", "item.completed":
		d.commands.codexItem(arrived, ev.Type, ev.Item)
		if ev.Item != nil && ev.Item.Type != "" {
			d.progress.emit(strings.ReplaceAll(ev.Item.Type, "_", " "), d.turn)
		}
	case "turn.completed":
		d.usage.observe(codexUsageMetrics(ev.Usage))
	case "turn.failed":
		d.failed = true
	}
}

func (*codexDecoder) discriminator() string { return "type" }

func (d *codexDecoder) oversized(limit int, record *oversizedRecord) {
	d.commands.markPartial()
	switch {
	case record.plainText:
	case !record.verified():
		d.unread = limit
	case record.kind == "turn.failed":
		d.failed = true
	}
}

func (d *codexDecoder) result() ([]byte, bool, error) {
	switch {
	case d.failed:
		return nil, false, errors.New("codex reported a failed turn")
	case d.unread > 0:
		return nil, false, fmt.Errorf("codex stream has an unreadable record larger than %d bytes: %w", d.unread, errOutputTooLarge)
	}
	return nil, false, nil
}

func (d *codexDecoder) metrics() Metrics {
	m := d.usage.metrics()
	m.CommandTime = d.commands.measured()
	return m
}
