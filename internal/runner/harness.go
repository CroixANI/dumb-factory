package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/hostcmd"
)

// Canonical harness provider names shared by SubprocessCoder and
// SubprocessReviewer.
const (
	ProviderClaude      = config.ProviderClaude
	ProviderAntigravity = config.ProviderAntigravity
	ProviderCodex       = config.ProviderCodex
)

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
// --json streams progress and usage as JSONL on stdout; the final payload is
// always read from the -o file.
func codexExecArgs(sandbox, schemaPath, outPath, workDir, model, effort string) []string {
	args := []string{
		"exec",
		"--json",
		"-s", sandbox,
		"--ephemeral",
		"--output-schema", schemaPath,
		"-o", outPath,
		"-C", workDir,
	}
	if model != "" {
		args = append(args, "--model", model)
	}
	if effort != "" {
		// Codex parses -c values as TOML. Keep the override local to this invocation.
		args = append(args, "-c", fmt.Sprintf("model_reasoning_effort=%q", effort))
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

// harnessRun captures the bounded outcome of one harness subprocess. Raw
// output of any size lives only in the transcript on disk.
type harnessRun struct {
	stdout []byte // bounded stdout prefix
	stderr []byte // bounded stderr tail
	output []byte // payload to parse: codex output file when present, else stdout
	// outputErr is set when the payload to parse exceeded its size limit
	// or could not be read; parsing must then fail closed.
	outputErr  error
	outputFile []byte // codex output file content for the transcript
	// streamMetrics holds usage reported by progress records (codex).
	streamMetrics Metrics
	// quota holds machine-readable rate limit hints from the stream.
	quota  quotaSignal
	runErr error
	// drainIncomplete reports that an output pipe was closed by force before EOF
	// (a child held it past the wait delay), whatever the exit status says.
	drainIncomplete bool
	// notStarted reports that the process was never started (the executable is
	// missing or not runnable), so nothing of the call ever ran.
	notStarted bool
	startedAt  time.Time
	elapsed    time.Duration

	transcript *transcript
	role       string
	logger     *slog.Logger
}

// harnessOptions configures one harness run.
type harnessOptions struct {
	role           string // "coder" or "reviewer"
	label          string // run label for logs and transcript names
	logDir         string // transcript directory; empty disables transcripts
	suppressStderr bool   // when false, stderr is also streamed to os.Stderr
	logger         *slog.Logger
	progress       ProgressFunc // optional live progress callback
	execution      harnessExecution
}

// Each non-positive limit uses the production default for that buffer.
type harnessLimits struct {
	output     int // stdout prefix or Codex output file
	diagnostic int // stderr tail
	line       int // one streaming stdout record
}

type harnessCommandFactory func(context.Context, *harnessInvocation, string, string) *exec.Cmd

// The zero value uses the host command and production capture limits.
type harnessExecution struct {
	command harnessCommandFactory
	limits  harnessLimits
}

// parseHarnessOutput runs fn on the captured payload unless the payload was oversized or
// unreadable, in which case that error is returned instead.
func parseHarnessOutput[T any](run *harnessRun, fn func([]byte) (T, error)) (T, error) {
	if run.outputErr != nil {
		var zero T
		return zero, run.outputErr
	}
	return fn(run.output)
}

// finish writes the transcript footer, closes the transcript and returns its
// path. Storage failures are logged as warnings and never fail the run; the
// path of a partially written transcript is still returned.
func (r *harnessRun) finish(parseErr error) string {
	if r.transcript == nil {
		return ""
	}
	path := r.transcript.Path()
	if err := r.transcript.finish(r.elapsed, r.outputFile, r.runErr, parseErr); err != nil {
		warnTranscript(r.logger, r.role, path, err)
	} else {
		r.logger.Info("saved "+r.role+" run log", "log_file", path, "duration", r.elapsed.Round(time.Millisecond).String())
	}
	return path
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

// runHarness reserves a private transcript under opts.logDir (when set) and
// executes inv with the prompt in workDir. A transcript that cannot be
// reserved is reported as a warning and the run continues without one.
func runHarness(ctx context.Context, inv *harnessInvocation, prompt, workDir string, opts harnessOptions) *harnessRun {
	if opts.logger == nil {
		opts.logger = slog.Default()
	}
	var tr *transcript
	if opts.logDir != "" {
		var err error
		tr, err = reserveTranscript(opts.logDir, opts.label, time.Now())
		if err != nil {
			warnTranscript(opts.logger, opts.role, opts.logDir, err)
			tr = nil
		}
	}
	return runHarnessWith(ctx, inv, prompt, workDir, opts, tr)
}

// runHarnessWith executes inv, streaming stdout and stderr to tr as they
// arrive and emitting heartbeat logs labelled with opts.role. Memory use is
// bounded by the capture and record limits, and both pipes are drained even
// after transcript failures.
// The caller must call finish on the result to close tr.
func runHarnessWith(ctx context.Context, inv *harnessInvocation, prompt, workDir string, opts harnessOptions, tr *transcript) *harnessRun {
	logger := opts.logger
	role := opts.role
	label := opts.label
	if logger == nil {
		logger = slog.Default()
	}
	command := opts.execution.command
	if command == nil {
		command = harnessCommand
	}
	limits := opts.execution.limits
	if limits.output <= 0 {
		limits.output = harnessOutputLimit
	}
	if limits.diagnostic <= 0 {
		limits.diagnostic = harnessDiagnosticLimit
	}
	if limits.line <= 0 {
		limits.line = harnessLineLimit
	}
	cmd := command(ctx, inv, prompt, workDir)

	startedAt := time.Now()
	tr.writeHeader(startedAt, inv.binary, workDir, inv.args)

	stdoutBuf := &cappedBuffer{limit: limits.output}
	stderrBuf := &tailBuffer{limit: limits.diagnostic}
	dec := newStreamDecoder(inv, &progressEmitter{fn: opts.progress, role: role, provider: inv.provider})
	splitter := &lineSplitter{limit: limits.line, dec: dec}
	stdoutSink := &streamSink{section: transcriptStdout, tr: tr, capture: io.MultiWriter(stdoutBuf, splitter)}
	cmd.Stdout = stdoutSink
	stderrSink := &streamSink{section: transcriptStderr, tr: tr, capture: stderrBuf}
	if !opts.suppressStderr {
		stderrSink.terminal = os.Stderr // stream live as well as to the transcript
	}
	cmd.Stderr = stderrSink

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

	runErr := runHarnessCommand(ctx, cmd)
	close(done)
	drainIncomplete := stdoutSink.incomplete.Load() || stderrSink.incomplete.Load()
	// exec itself reports a forced pipe close only for a command that
	// otherwise succeeded, and a cancellation that raced with a successful exit
	// hides even that: a child may still hold the pipes and write in the working
	// directory, so such a run is never a success.
	if runErr == nil && drainIncomplete {
		runErr = fmt.Errorf("%s output pipes were closed by force before EOF, a child may still run: %w", role, exec.ErrWaitDelay)
	}

	res := &harnessRun{
		stdout:          stdoutBuf.Bytes(),
		stderr:          stderrBuf.Bytes(),
		runErr:          runErr,
		startedAt:       startedAt,
		drainIncomplete: drainIncomplete,
		notStarted:      runErr != nil && cmd.Process == nil,
		elapsed:         time.Since(startedAt),
		transcript:      tr,
		role:            role,
		logger:          logger,
	}
	splitter.flush()
	res.streamMetrics = dec.metrics()
	if qs, ok := dec.(quotaSignaler); ok {
		res.quota = qs.quotaSignal()
	}
	if inv.outPath != "" {
		res.selectOutputFile(inv.outPath, dec, limits.output)
	} else {
		res.selectStreamOutput(dec, stdoutBuf.truncated, limits.output)
	}
	return res
}

// runHarnessCommand keeps the context error when it interrupted the process.
func runHarnessCommand(ctx context.Context, cmd *exec.Cmd) error {
	var stopErr error
	kill := cmd.Cancel
	cmd.Cancel = func() error {
		err := kill()
		if err == nil {
			stopErr = ctx.Err()
		}
		return err
	}
	err := cmd.Run()
	// Run waits for the cancellation callback. On POSIX a successful kill
	// can race with a normal exit. Windows reports Exited even after a kill.
	if err == nil || stopErr == nil {
		return err
	}
	if runtime.GOOS != "windows" && cmd.ProcessState != nil && cmd.ProcessState.Exited() {
		if cmd.ProcessState.Success() && errors.Is(err, stopErr) {
			return nil
		}
		return err
	}
	return fmt.Errorf("%w: %w", stopErr, err)
}

// selectStreamOutput picks the payload of a Claude or agy stream: the
// terminal record, or the whole bounded stdout for legacy single-envelope
// output without stream records.
func (r *harnessRun) selectStreamOutput(dec streamDecoder, stdoutTruncated bool, limit int) {
	payload, legacy, err := dec.result()
	switch {
	case err != nil:
		r.outputErr = fmt.Errorf("%s: %w", r.role, err)
	case legacy:
		r.output = r.stdout
		if stdoutTruncated {
			r.outputErr = fmt.Errorf("%w: %s stdout is larger than %d bytes", errOutputTooLarge, r.role, limit)
		}
	default:
		r.output = payload
	}
}

// selectOutputFile reads the codex final payload from path. Progress records
// on stdout never stand in for a missing, empty or oversized output file.
func (r *harnessRun) selectOutputFile(path string, dec streamDecoder, limit int) {
	fileOut, readErr := readBoundedFile(path, limit)
	r.outputFile = fileOut
	_, _, streamErr := dec.result()
	switch {
	case errors.Is(readErr, errOutputTooLarge):
		r.outputErr = fmt.Errorf("%s: %w", r.role, readErr)
	case readErr != nil:
		r.outputErr = fmt.Errorf("%s: missing final output file: %w", r.role, readErr)
	case len(bytes.TrimSpace(fileOut)) == 0:
		r.outputErr = fmt.Errorf("%s: empty final output file", r.role)
	case streamErr != nil:
		r.outputErr = fmt.Errorf("%s: %w", r.role, streamErr)
	default:
		r.output = fileOut
	}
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
	SessionID        string          `json:"session_id"`
	Result           string          `json:"result"`
	Status           string          `json:"status"`
	StructuredOutput json.RawMessage `json:"structured_output"`
	// metrics holds presence-aware usage from the envelope.
	metrics Metrics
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
	_ = json.Unmarshal(top["session_id"], &env.SessionID)
	_ = json.Unmarshal(top["result"], &env.Result)
	env.StructuredOutput = top["structured_output"]
	env.metrics = envelopeMetrics(top)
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
