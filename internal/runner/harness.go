package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"dumb-factory/internal/hostcmd"
)

// Canonical harness provider names shared by SubprocessCoder and
// SubprocessReviewer.
const (
	ProviderClaude      = "claude"
	ProviderAntigravity = "antigravity"
	ProviderCodex       = "codex"
)

// normalizeProvider maps provider aliases to canonical names
// ("agy" -> "antigravity"). When provider is empty it is inferred from the
// binary base name, defaulting to "claude". Unknown names are returned
// lower-cased so callers can report them.
func normalizeProvider(provider, binary string) string {
	p := strings.ToLower(strings.TrimSpace(provider))
	if p == "" && binary != "" {
		p = strings.TrimSuffix(strings.ToLower(filepath.Base(binary)), ".exe")
	}
	switch p {
	case "agy", ProviderAntigravity:
		return ProviderAntigravity
	case ProviderCodex:
		return ProviderCodex
	case "", ProviderClaude:
		return ProviderClaude
	default:
		return p
	}
}

// isKnownProvider reports whether p is a canonical supported provider.
func isKnownProvider(p string) bool {
	switch p {
	case ProviderClaude, ProviderAntigravity, ProviderCodex:
		return true
	}
	return false
}

// defaultProviderBinary returns the default executable for a canonical provider.
func defaultProviderBinary(provider string) string {
	if provider == ProviderAntigravity {
		return "agy"
	}
	return provider
}

// writeTempSchema creates a private temporary directory holding schema.json
// with the given content. It returns the directory (which the caller must
// remove), the schema path and the path codex should write its final
// message to.
func writeTempSchema(schema string) (dir, schemaPath, outPath string, err error) {
	dir, err = os.MkdirTemp("", "dumb-factory-codex-*")
	if err != nil {
		return "", "", "", fmt.Errorf("create codex temp dir: %w", err)
	}
	schemaPath = filepath.Join(dir, "schema.json")
	if err := os.WriteFile(schemaPath, []byte(schema), 0o600); err != nil {
		_ = os.RemoveAll(dir)
		return "", "", "", fmt.Errorf("write codex schema file: %w", err)
	}
	return dir, schemaPath, filepath.Join(dir, "output.json"), nil
}

// codexExecArgs builds `codex exec` arguments for the given sandbox mode.
func codexExecArgs(sandbox, schemaPath, outPath, workDir, model string) []string {
	args := []string{
		"exec",
		"-s", sandbox,
		"--ephemeral",
		"--output-schema", schemaPath,
		"-o", outPath,
		"-C", workDir,
	}
	if model != "" {
		args = append(args, "--model", model)
	}
	return append(args, "-")
}

// harnessInvocation is a fully prepared harness command.
type harnessInvocation struct {
	provider  string
	binary    string
	args      []string
	agyStream bool
	// outPath is the file the harness writes its final message to (codex only).
	outPath string
	// tempDir holds temporary schema/output files and must be removed by the caller.
	tempDir string
}

// cleanup removes the invocation's temporary files, if any.
func (inv *harnessInvocation) cleanup() {
	if inv != nil && inv.tempDir != "" {
		_ = os.RemoveAll(inv.tempDir)
	}
}

// harnessRun captures the raw outcome of one harness subprocess.
type harnessRun struct {
	stdout    []byte
	stderr    []byte
	output    []byte // payload to parse: codex output file when present, else stdout
	logStdout []byte // stdout plus output file content for the transcript
	runErr    error
	startedAt time.Time
	elapsed   time.Duration
}

// harnessCommand builds the subprocess for inv. Claude and Codex read the
// prompt from stdin. Inline agy requires a value for -p, so it receives the whole
// prompt as one "-p=<prompt>" argument and an empty stdin. The prompt is
// appended to cmd.Args only, never to inv.args, so it stays out of debug logs
// and run transcripts.
func harnessCommand(ctx context.Context, inv *harnessInvocation, prompt, workDir string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, inv.binary, inv.args...)
	if inv.provider == ProviderAntigravity && !inv.agyStream {
		cmd.Args = append(cmd.Args, "-p="+prompt)
	} else {
		cmd.Stdin = strings.NewReader(prompt)
	}
	cmd.Dir = workDir
	// Bound the wait for output pipes once the harness exits or is killed on
	// cancellation, even if a child process still holds them.
	cmd.WaitDelay = hostcmd.DefaultWaitDelay
	return cmd
}

// runHarness executes inv with the prompt in workDir, emitting heartbeat
// logs labelled with role, and returns the captured output.
func runHarness(ctx context.Context, inv *harnessInvocation, prompt, workDir, role, label string, suppressStderr bool, logger *slog.Logger) *harnessRun {
	cmd := harnessCommand(ctx, inv, prompt, workDir)

	var stdoutBuf, stderrBuf bytes.Buffer
	cmd.Stdout = &stdoutBuf
	if suppressStderr {
		cmd.Stderr = &stderrBuf // capture only for run log
	} else {
		cmd.Stderr = io.MultiWriter(os.Stderr, &stderrBuf) // stream live and capture for run log
	}

	startedAt := time.Now()
	done := make(chan struct{})
	go func() {
		ticker := time.NewTicker(HeartbeatInterval)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case <-ticker.C:
				logger.Info(role+" still running",
					"provider", inv.provider,
					"binary", inv.binary,
					"label", label,
					"elapsed", time.Since(startedAt).Round(time.Second).String(),
				)
			}
		}
	}()

	runErr := cmd.Run()
	close(done)

	res := &harnessRun{
		stdout:    stdoutBuf.Bytes(),
		stderr:    stderrBuf.Bytes(),
		runErr:    runErr,
		startedAt: startedAt,
		elapsed:   time.Since(startedAt),
	}
	res.output = res.stdout
	res.logStdout = res.stdout
	if inv.outPath != "" {
		fileOut, readErr := os.ReadFile(inv.outPath)
		if readErr == nil && len(bytes.TrimSpace(fileOut)) > 0 {
			res.output = fileOut
			res.logStdout = append(append(append([]byte{}, res.stdout...), "\n--- OUTPUT FILE ---\n"...), fileOut...)
		}
	}
	return res
}

// agentEnvelope mirrors the JSON envelope produced by `claude -p
// --output-format json` and `agy --output-format json -p=<prompt>`. Status is
// optional outer metadata (agy) and is distinct from a payload status.
type agentEnvelope struct {
	Type             string          `json:"type"`
	Subtype          string          `json:"subtype"`
	IsError          bool            `json:"is_error"`
	DurationMS       int64           `json:"duration_ms"`
	NumTurns         int             `json:"num_turns"`
	TotalCostUSD     float64         `json:"total_cost_usd"`
	SessionID        string          `json:"session_id"`
	Result           string          `json:"result"`
	Status           string          `json:"status"`
	StructuredOutput json.RawMessage `json:"structured_output"`
}

// decodedOutput is the result of splitting raw agent output into an optional
// envelope and the candidate payload object.
type decodedOutput struct {
	env     agentEnvelope
	payload map[string]json.RawMessage
}

// decodeAgentOutput locates the first JSON object in raw output, rejects error
// envelopes before looking at any success data, and returns the payload
// object to validate. role names the agent in error messages and payloadKey
// is the key identifying a direct payload object ("status" or "verdict").
func decodeAgentOutput(raw []byte, role, payloadKey string) (*decodedOutput, error) {
	trimmed := strings.TrimSpace(string(raw))
	idx := strings.Index(trimmed, "{")
	if idx < 0 {
		return nil, fmt.Errorf("no JSON object in %s output: %s", role, truncate(trimmed, 400))
	}

	var top map[string]json.RawMessage
	if err := json.NewDecoder(strings.NewReader(trimmed[idx:])).Decode(&top); err != nil {
		return nil, fmt.Errorf("decode %s JSON: %w (raw: %s)", role, err, truncate(trimmed, 400))
	}

	out := &decodedOutput{}
	if err := decodeEnvelope(top, &out.env); err != nil {
		return nil, fmt.Errorf("decode %s envelope: %w", role, err)
	}
	env := &out.env

	// Error envelopes are rejected before any success payload is considered,
	// even when they also carry structured output or direct result fields.
	if env.IsError || hasErrorPrefix(env.Subtype) || hasErrorPrefix(env.Type) {
		return nil, fmt.Errorf("%s returned error envelope (type=%q, subtype=%q, turns=%d): %s",
			role, env.Type, env.Subtype, env.NumTurns, truncate(env.Result, 400))
	}

	hasStructured := len(env.StructuredOutput) > 0 && !isJSONNull(env.StructuredOutput)

	// With structured_output (or for payloads not keyed by "status") a
	// top-level status is envelope metadata, not payload data: it must
	// report success, otherwise the envelope failed. The same holds for an
	// envelope whose payload is emitted inside `result` and which carries no
	// other top-level payload fields (agy coder envelopes).
	statusIsEnvelope := hasStructured || payloadKey != "status" ||
		(strings.TrimSpace(env.Result) != "" && !hasAnyKey(top, coderPayloadFieldKeys))
	if raw, ok := top["status"]; ok && statusIsEnvelope && !isJSONNull(raw) {
		if err := json.Unmarshal(raw, &env.Status); err != nil {
			return nil, fmt.Errorf("decode %s envelope: status must be a string: %w", role, err)
		}
		if !isSuccessEnvelopeStatus(env.Status) {
			return nil, fmt.Errorf("%s returned failed envelope (status=%q, subtype=%q): %s",
				role, env.Status, env.Subtype, truncate(env.Result, 400))
		}
	}

	hasDirect := false
	for _, k := range directPayloadKeys(payloadKey) {
		if _, ok := top[k]; ok && (k != "status" || !statusIsEnvelope) {
			hasDirect = true
		}
	}

	switch {
	case hasStructured && hasDirect:
		return nil, fmt.Errorf("contradictory %s output: both structured_output and top-level payload fields present", role)
	case hasStructured:
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(env.StructuredOutput, &obj); err != nil {
			return nil, fmt.Errorf("decode structured_output: expected JSON object: %w", err)
		}
		if obj == nil {
			return nil, fmt.Errorf("decode structured_output: expected JSON object")
		}
		out.payload = obj
		return out, nil
	case hasDirect:
		out.payload = top
		return out, nil
	}

	// Envelope with JSON emitted inside the `result` text.
	if rIdx := strings.Index(env.Result, "{"); rIdx >= 0 {
		var obj map[string]json.RawMessage
		if err := json.NewDecoder(strings.NewReader(env.Result[rIdx:])).Decode(&obj); err == nil && obj != nil {
			if _, ok := obj[payloadKey]; ok {
				out.payload = obj
				return out, nil
			}
		}
	}

	return nil, fmt.Errorf("%s JSON missing %s/structured_output (type=%q, subtype=%q, is_error=%v, result=%q)",
		role, payloadKey, env.Type, env.Subtype, env.IsError, truncate(env.Result, 200))
}

// isSuccessEnvelopeStatus reports whether an outer envelope status denotes a
// successful run.
func isSuccessEnvelopeStatus(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "success", "succeeded", "ok", "completed", "complete":
		return true
	}
	return false
}

// hasErrorPrefix reports whether an envelope type or subtype denotes an error
// ("error", "error_max_turns", ...), ignoring case and surrounding space.
func hasErrorPrefix(s string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(s)), "error")
}

// coderPayloadFieldKeys are the direct coder payload keys other than status.
var coderPayloadFieldKeys = []string{"prUrl", "branch", "prTitle", "prBody", "summary"}

// hasAnyKey reports whether obj contains at least one of keys.
func hasAnyKey(obj map[string]json.RawMessage, keys []string) bool {
	for _, k := range keys {
		if _, ok := obj[k]; ok {
			return true
		}
	}
	return false
}

// directPayloadKeys lists the top-level keys that identify a direct payload
// object for the role keyed by payloadKey.
func directPayloadKeys(payloadKey string) []string {
	if payloadKey == "status" {
		return []string{"status", "prUrl", "branch", "prTitle", "prBody"}
	}
	return []string{payloadKey, "comments"}
}

// decodeEnvelope extracts known envelope fields from top, ignoring fields
// whose JSON types do not match so that direct payloads are not rejected
// merely for lacking an envelope. is_error must be a boolean when present.
func decodeEnvelope(top map[string]json.RawMessage, env *agentEnvelope) error {
	if raw, ok := top["is_error"]; ok && !isJSONNull(raw) {
		if err := json.Unmarshal(raw, &env.IsError); err != nil {
			return fmt.Errorf("is_error must be a boolean: %w", err)
		}
	}
	_ = json.Unmarshal(top["type"], &env.Type)
	_ = json.Unmarshal(top["subtype"], &env.Subtype)
	_ = json.Unmarshal(top["duration_ms"], &env.DurationMS)
	_ = json.Unmarshal(top["num_turns"], &env.NumTurns)
	_ = json.Unmarshal(top["total_cost_usd"], &env.TotalCostUSD)
	_ = json.Unmarshal(top["session_id"], &env.SessionID)
	_ = json.Unmarshal(top["result"], &env.Result)
	env.StructuredOutput = top["structured_output"]
	return nil
}

// isJSONNull reports whether raw is the JSON literal null.
func isJSONNull(raw json.RawMessage) bool {
	return strings.TrimSpace(string(raw)) == "null"
}

// requireString decodes a required, non-null string field.
func requireString(obj map[string]json.RawMessage, key string) (string, error) {
	raw, ok := obj[key]
	if !ok {
		return "", fmt.Errorf("missing required field %q", key)
	}
	if isJSONNull(raw) {
		return "", fmt.Errorf("field %q must be a string, got null", key)
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return "", fmt.Errorf("field %q must be a string: %w", key, err)
	}
	return s, nil
}

// nullableString decodes a string-or-null field. When required is true the
// key must be present (explicit null is accepted).
func nullableString(obj map[string]json.RawMessage, key string, required bool) (*string, error) {
	raw, ok := obj[key]
	if !ok {
		if required {
			return nil, fmt.Errorf("missing required field %q (use null when not applicable)", key)
		}
		return nil, nil
	}
	if isJSONNull(raw) {
		return nil, nil
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return nil, fmt.Errorf("field %q must be a string or null: %w", key, err)
	}
	return &s, nil
}
