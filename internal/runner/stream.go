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

// harnessLineLimit is the default bound for one buffered stdout record.
// Longer records are drained and skipped: an oversized progress record cannot
// hide a later result, while an oversized terminal record fails validation.
const harnessLineLimit = 16 << 20

// progressLabelLimit bounds the length of a progress activity label.
const progressLabelLimit = 80

// Progress is a bounded activity update from a running coder or reviewer
// harness. It never contains prompts, tool arguments or raw model output.
type Progress struct {
	// Role is "coder" or "reviewer".
	Role string
	// Provider is the canonical harness provider.
	Provider string
	// Label is a short activity description such as "tool Bash".
	Label string
	// Turn is the provider's current turn, or 0 when unknown.
	Turn int
	// At is when the update was observed.
	At time.Time
}

// ProgressFunc receives progress updates. It is called sequentially from the
// goroutine draining the harness stdout, so it must return quickly. Progress
// is informational only and never substitutes for a valid final result.
type ProgressFunc func(Progress)

// Metrics holds optional usage reported by a harness. A nil field means the
// provider did not report the value, which is distinct from a measured zero.
type Metrics struct {
	NumTurns     *int
	InputTokens  *int64
	OutputTokens *int64
	CostUSD      *float64
}

// orElse returns m with every missing field taken from other.
func (m Metrics) orElse(other Metrics) Metrics {
	if m.NumTurns == nil {
		m.NumTurns = other.NumTurns
	}
	if m.InputTokens == nil {
		m.InputTokens = other.InputTokens
	}
	if m.OutputTokens == nil {
		m.OutputTokens = other.OutputTokens
	}
	if m.CostUSD == nil {
		m.CostUSD = other.CostUSD
	}
	return m
}

// optionalCount decodes a non-negative integer, returning nil when raw is
// missing, null, of another type or negative.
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

// optionalCost decodes a non-negative number, returning nil when raw is
// missing, null, of another type or negative.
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

// addCount adds an optional count to an optional total.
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

// usageMetrics decodes a usage object with input_tokens and output_tokens.
// Claude cache token counts are added to the input total when reported.
func usageMetrics(raw json.RawMessage) Metrics {
	var usage map[string]json.RawMessage
	if len(raw) == 0 || json.Unmarshal(raw, &usage) != nil {
		return Metrics{}
	}
	var m Metrics
	for _, key := range []string{"input_tokens", "cache_creation_input_tokens", "cache_read_input_tokens"} {
		m.InputTokens = addCount(m.InputTokens, optionalCount(usage[key]))
	}
	m.OutputTokens = optionalCount(usage["output_tokens"])
	return m
}

// envelopeMetrics extracts presence-aware usage from a harness result
// envelope (Claude terminal result or agy nested result).
func envelopeMetrics(top map[string]json.RawMessage) Metrics {
	m := usageMetrics(top["usage"])
	if n := optionalCount(top["num_turns"]); n != nil && *n <= int64(^uint32(0)>>1) {
		turns := int(*n)
		m.NumTurns = &turns
	}
	m.CostUSD = optionalCost(top["total_cost_usd"])
	return m
}

// sanitizeProgressLabel keeps printable characters only and bounds the label
// length so untrusted provider text cannot inject control sequences.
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

// progressEmitter forwards deduplicated progress updates to a callback.
type progressEmitter struct {
	fn       ProgressFunc
	role     string
	provider string
	label    string
	turn     int
	now      func() time.Time
}

// emit reports label and turn unless they repeat the previous update.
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

// streamDecoder consumes newline-delimited harness stdout records.
type streamDecoder interface {
	// line receives one complete record within the splitter's limit. The slice is
	// reused after the call returns.
	line(b []byte)
	// oversized reports that a record exceeding limit was skipped.
	oversized(limit int, record *oversizedRecord)
	// discriminator names the outer event field, or is empty for file-based results.
	discriminator() string
	// result returns the terminal payload to validate. legacy reports that
	// the output contained no stream records and must be parsed as a whole.
	result() (payload []byte, legacy bool, err error)
	// metrics returns usage observed in progress records.
	metrics() Metrics
}

// newStreamDecoder returns the decoder for inv's provider.
func newStreamDecoder(inv *harnessInvocation, progress *progressEmitter) streamDecoder {
	switch inv.provider {
	case ProviderAntigravity:
		return &agyDecoder{progress: progress, allowLegacy: !inv.agyStream}
	case ProviderCodex:
		return &codexDecoder{progress: progress}
	default:
		return &claudeDecoder{progress: progress}
	}
}

// lineSplitter is an io.Writer that splits a stream into records for a
// streamDecoder, keeping at most limit bytes of one record in memory. Writes
// always succeed so the pipe keeps draining.
type lineSplitter struct {
	limit    int
	dec      streamDecoder
	buf      []byte
	dropping bool
	record   oversizedRecord
}

// Write implements io.Writer.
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

// flush delivers a final record that lacks a trailing newline.
func (s *lineSplitter) flush() {
	if len(s.buf) > 0 || s.dropping {
		s.emit()
	}
}

// emit delivers the buffered record and resets the splitter.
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

// errNoTerminalResult reports a stream without a usable terminal record.
var errNoTerminalResult = errors.New("stream ended without a terminal result")

// missingResultErr describes a stream without a terminal record, noting
// skipped oversized records that may have held it.
func missingResultErr(provider string, exceededLimit int) error {
	if exceededLimit > 0 {
		return fmt.Errorf("%s %w (a record larger than %d bytes was skipped): %w", provider, errNoTerminalResult, exceededLimit, errOutputTooLarge)
	}
	return fmt.Errorf("%s %w", provider, errNoTerminalResult)
}

// claudeDecoder reads `claude -p --output-format stream-json --verbose`
// output. The terminal `type=result` envelope is the only result; assistant
// messages only report progress.
type claudeDecoder struct {
	progress      *progressEmitter
	payload       []byte
	results       int
	sawEvent      bool
	exceededLimit int
	ambiguous     bool
	turn          int
	lastMsgID     string
	rateLimit     quotaSignal
}

func (d *claudeDecoder) line(b []byte) {
	var ev struct {
		Type    string          `json:"type"`
		Subtype string          `json:"subtype"`
		Message json.RawMessage `json:"message"`
	}
	if json.Unmarshal(b, &ev) != nil || ev.Type == "" {
		return // unknown or non-JSON output is ignored but kept in the transcript
	}
	d.sawEvent = true
	switch ev.Type {
	case "result":
		d.results++
		d.payload = append(d.payload[:0], b...)
	case "rate_limit_event":
		if sig, ok := decodeClaudeRateLimit(b); ok {
			d.rateLimit = sig
		}
	case "system":
		if ev.Subtype == "init" {
			d.progress.emit("started", d.turn)
		}
	case "assistant":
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

func (*claudeDecoder) discriminator() string { return "type" }

func (d *claudeDecoder) oversized(limit int, record *oversizedRecord) {
	d.exceededLimit = limit
	if !record.plainText && !record.progress() {
		d.ambiguous = true
	}
}

func (d *claudeDecoder) result() ([]byte, bool, error) {
	switch {
	case d.results > 1:
		return nil, false, fmt.Errorf("contradictory claude stream: %d terminal results", d.results)
	case d.ambiguous && d.results != 0:
		return nil, false, fmt.Errorf("ambiguous claude terminal result: %w", errOutputTooLarge)
	case d.results == 1:
		return d.payload, false, nil
	case !d.sawEvent && d.exceededLimit == 0:
		return nil, true, nil
	default:
		return nil, false, missingResultErr("claude", d.exceededLimit)
	}
}

func (d *claudeDecoder) metrics() Metrics { return Metrics{} }

func (d *claudeDecoder) quotaSignal() quotaSignal { return d.rateLimit }

// codexDecoder reads `codex exec --json` progress and usage. The final
// payload always comes from the -o output file.
type codexDecoder struct {
	progress *progressEmitter
	turn     int
	usage    Metrics
	failed   bool
}

func (d *codexDecoder) line(b []byte) {
	var ev struct {
		Type string `json:"type"`
		Item *struct {
			Type string `json:"type"`
		} `json:"item"`
		Usage json.RawMessage `json:"usage"`
	}
	if json.Unmarshal(b, &ev) != nil {
		return
	}
	switch ev.Type {
	case "turn.started":
		d.turn++
		d.progress.emit("turn started", d.turn)
	case "item.started", "item.completed":
		if ev.Item != nil && ev.Item.Type != "" {
			d.progress.emit(strings.ReplaceAll(ev.Item.Type, "_", " "), d.turn)
		}
	case "turn.completed":
		u := usageMetrics(ev.Usage)
		d.usage.InputTokens = addCount(d.usage.InputTokens, u.InputTokens)
		d.usage.OutputTokens = addCount(d.usage.OutputTokens, u.OutputTokens)
	case "turn.failed":
		d.failed = true
	}
}

func (*codexDecoder) discriminator() string { return "" }

func (*codexDecoder) oversized(int, *oversizedRecord) {}

func (d *codexDecoder) result() ([]byte, bool, error) {
	if d.failed {
		return nil, false, errors.New("codex reported a failed turn")
	}
	return nil, false, nil
}

func (d *codexDecoder) metrics() Metrics { return d.usage }
