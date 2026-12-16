package runner

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
)

func agyInlineLimit() int {
	// Leave space for quoting and other flags on Windows.
	if runtime.GOOS == "windows" {
		return 12 << 10
	}
	return 120 << 10
}

// prepareAgyStream sends one complete user turn. In stream mode -p= selects
// noninteractive input without consuming the next flag as a prompt.
func prepareAgyStream(inv *harnessInvocation, prompt string) (string, error) {
	var input bytes.Buffer
	err := json.NewEncoder(&input).Encode(map[string]any{
		"event": "user", "message": map[string]string{"content": prompt},
	})
	if err != nil {
		return "", err
	}
	for i, arg := range inv.args {
		if arg == "--output-format" && i+1 < len(inv.args) {
			inv.args[i+1] = "stream-json"
			inv.args = append(inv.args, "--input-format", "stream-json", "-p=")
			inv.agyStream = true
			return input.String(), nil
		}
	}
	return "", errors.New("missing agy output format")
}

// parseAgyStream ignores intermediate events, including plausible verdicts
// in model text. Require one terminal result for our single user turn.
func parseAgyStream(raw []byte) (*ReviewResult, error) {
	var result json.RawMessage
	for len(raw) > 0 {
		var line []byte
		line, raw, _ = bytes.Cut(raw, []byte("\n"))
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		if result != nil {
			return nil, errors.New("unexpected event after agy result")
		}
		var event struct {
			Event  string          `json:"event"`
			Result json.RawMessage `json:"result"`
		}
		if err := json.Unmarshal(line, &event); err != nil {
			return nil, fmt.Errorf("decode agy stream: %w", err)
		}
		if event.Event == "" || event.Event == "error" {
			return nil, errors.New("invalid or failed agy stream event")
		}
		if event.Event == "result" {
			if len(event.Result) == 0 {
				return nil, errors.New("empty agy result event")
			}
			result = event.Result
		}
	}
	if result == nil {
		return nil, errors.New("agy stream ended without a result")
	}
	var meta struct {
		Status string            `json:"status"`
		Denied []json.RawMessage `json:"denied_actions"`
	}
	if err := json.Unmarshal(result, &meta); err != nil || !isSuccessEnvelopeStatus(meta.Status) || len(meta.Denied) > 0 {
		return nil, errors.New("agy stream failed or required denied actions")
	}
	return ParseReviewOutput(result)
}
