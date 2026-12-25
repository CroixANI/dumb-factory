package runner

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
)

func agyInlineLimit() int {
	if runtime.GOOS == "windows" {
		return 12 << 10
	}
	return 120 << 10
}

func prepareAgyInput(inv *harnessInvocation, prompt string) (string, error) {
	if len(prompt) <= agyInlineLimit() {
		return prompt, nil
	}
	var input bytes.Buffer
	err := json.NewEncoder(&input).Encode(map[string]any{
		"event": "user", "message": map[string]string{"content": prompt},
	})
	if err != nil {
		return "", err
	}
	inv.args = append(inv.args, "--input-format", "stream-json", "-p=")
	inv.agyStream = true
	return input.String(), nil
}

type agyDecoder struct {
	progress      *progressEmitter
	allowLegacy   bool
	final         json.RawMessage
	sawEvent      bool
	exceededLimit int
	err           error
}

func (d *agyDecoder) fail(err error) {
	if d.err == nil {
		d.err = err
	}
}

func (d *agyDecoder) line(b []byte) {
	if d.final != nil {
		d.fail(errors.New("unexpected event after agy result"))
		return
	}
	var event struct {
		Event  string          `json:"event"`
		Result json.RawMessage `json:"result"`
		Name   json.RawMessage `json:"name"`
		Tool   json.RawMessage `json:"tool"`
	}
	if err := json.Unmarshal(b, &event); err != nil {
		d.fail(fmt.Errorf("decode agy stream: %w", err))
		return
	}
	if event.Event != "" {
		d.sawEvent = true
	}
	switch event.Event {
	case "", "error":
		d.fail(errors.New("invalid or failed agy stream event"))
	case "result":
		if len(event.Result) == 0 || isJSONNull(event.Result) {
			d.fail(errors.New("empty agy result event"))
			return
		}
		d.final = append(json.RawMessage(nil), event.Result...)
	default:
		label := event.Event
		if tool := firstJSONString(event.Name, event.Tool); tool != "" {
			label += " " + tool
		}
		d.progress.emit(label, 0)
	}
}

func firstJSONString(values ...json.RawMessage) string {
	for _, v := range values {
		var s string
		if len(v) > 0 && json.Unmarshal(v, &s) == nil && s != "" {
			return s
		}
	}
	return ""
}

func (*agyDecoder) discriminator() string { return "event" }

func (d *agyDecoder) oversized(limit int, record *oversizedRecord) {
	if record.progress() {
		d.sawEvent = true
	} else {
		d.exceededLimit = limit
	}
	if d.final != nil {
		d.fail(errors.New("unexpected event after agy result"))
	}
}

func (d *agyDecoder) result() ([]byte, bool, error) {
	if !d.sawEvent && d.exceededLimit == 0 && d.allowLegacy {
		return nil, true, nil
	}
	if d.err != nil {
		return nil, false, d.err
	}
	if d.final == nil {
		return nil, false, missingResultErr("agy", d.exceededLimit)
	}
	if d.exceededLimit != 0 {
		return nil, false, fmt.Errorf("ambiguous agy terminal result: %w", errOutputTooLarge)
	}
	var meta struct {
		Status string            `json:"status"`
		Denied []json.RawMessage `json:"denied_actions"`
	}
	if err := json.Unmarshal(d.final, &meta); err != nil || !isSuccessEnvelopeStatus(meta.Status) || len(meta.Denied) > 0 {
		return nil, false, errors.New("agy stream failed or required denied actions")
	}
	return d.final, false, nil
}

func (d *agyDecoder) metrics() Metrics { return Metrics{} }

func (*agyDecoder) outputUsage(output []byte) Metrics {
	trimmed := bytes.TrimSpace(output)
	idx := bytes.IndexByte(trimmed, '{')
	if idx < 0 {
		return Metrics{}
	}
	var top map[string]json.RawMessage
	if err := json.NewDecoder(bytes.NewReader(trimmed[idx:])).Decode(&top); err != nil {
		return Metrics{}
	}
	return agyUsageMetrics(top["usage"])
}

func agyUsageMetrics(raw json.RawMessage) Metrics {
	usage := decodeUsage(raw)
	if usage == nil {
		return Metrics{}
	}
	m := Metrics{
		CacheReadTokens: optionalCount(usage["cache_read_tokens"]),
		OutputTokens:    optionalCount(usage["output_tokens"]),
	}
	m.ReasoningTokens = includedCount(optionalCount(usage["thinking_tokens"]), m.OutputTokens)
	if base := optionalCount(usage["input_tokens"]); base != nil {
		m.InputTokens = addCount(base, m.CacheReadTokens)
	}
	return m
}
