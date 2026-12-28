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
	"dumb-factory/internal/jsonwire"
)

const (
	ProviderClaude      = config.ProviderClaude
	ProviderAntigravity = config.ProviderAntigravity
	ProviderCodex       = config.ProviderCodex
)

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
		args = append(args, "-c", fmt.Sprintf("model_reasoning_effort=%q", effort))
	}
	return append(args, "-")
}

type harnessInvocation struct {
	provider  string
	binary    string
	args      []string
	agyStream bool
	outPath   string
	tempDir   string
}

func (inv *harnessInvocation) cleanup() {
	if inv != nil && inv.tempDir != "" {
		_ = os.RemoveAll(inv.tempDir)
	}
}

type harnessRun struct {
	stdout          []byte
	stderr          []byte
	output          []byte
	outputErr       error
	outputFile      []byte
	streamMetrics   Metrics
	adapterTokens   *Metrics
	totals          resultTotals
	quota           quotaSignal
	runErr          error
	drainIncomplete bool
	notStarted      bool
	startedAt       time.Time
	elapsed         time.Duration

	transcript *transcript
	role       string
	logger     *slog.Logger
}

type harnessOptions struct {
	role           string
	label          string
	logDir         string
	suppressStderr bool
	logger         *slog.Logger
	progress       ProgressFunc
	onLimits       LimitsFunc
	execution      harnessExecution
}

type harnessLimits struct {
	output     int
	diagnostic int
	line       int
}

type harnessCommandFactory func(context.Context, *harnessInvocation, string, string) *hostcmd.ProcessTree

type harnessExecution struct {
	command harnessCommandFactory
	limits  harnessLimits
	now     func() time.Time
}

func parseHarnessOutput[T any](run *harnessRun, fn func([]byte) (T, error)) (T, error) {
	if run.outputErr != nil {
		var zero T
		return zero, run.outputErr
	}
	return fn(run.output)
}

func (r *harnessRun) logSeveralResults(parseErr error) {
	switch {
	case r.totals.results < 2:
	case r.runErr != nil || parseErr != nil:
		r.logger.Warn(r.role+" returned several results and none was accepted", "results", r.totals.results)
	default:
		r.logger.Info(r.role+" returned several results, the last one was accepted", "results", r.totals.results)
	}
}

func (r *harnessRun) measurements(metrics Metrics, durationMS int64) (Metrics, int64) {
	if r.totals.results > 1 {
		metrics, durationMS = r.totals.metrics, r.totals.durationMS
	}
	if durationMS == 0 {
		durationMS = r.elapsed.Milliseconds()
	}
	if r.adapterTokens != nil {
		metrics = metrics.withTokens(*r.adapterTokens)
	}
	return metrics.orElse(r.streamMetrics), durationMS
}

func (r *harnessRun) reportedMeasurements() (Metrics, int64) {
	if r.totals.results > 0 {
		return r.measurements(r.totals.metrics, r.totals.durationMS)
	}
	return r.measurements(outputEnvelopeMeasurements(r.output))
}

func outputEnvelopeMeasurements(raw []byte) (Metrics, int64) {
	trimmed := bytes.TrimSpace(raw)
	idx := bytes.IndexByte(trimmed, '{')
	if idx < 0 {
		return Metrics{}, 0
	}
	var top map[string]json.RawMessage
	if json.NewDecoder(bytes.NewReader(trimmed[idx:])).Decode(&top) != nil {
		return Metrics{}, 0
	}
	var durationMS int64
	if d := optionalCount(top["duration_ms"]); d != nil {
		durationMS = *d
	}
	return envelopeMetrics(top), durationMS
}

func (r *harnessRun) finish(parseErr error) string {
	r.logSeveralResults(parseErr)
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

func (r *harnessRun) exitError(label, logPath string) error {
	if r.streamMetrics.CommandTime != nil {
		return fmt.Errorf("%s exited after %s (log=%s): %w", label, r.elapsed.Round(time.Millisecond), logPath, r.runErr)
	}
	snippet := truncate(strings.TrimSpace(string(r.stdout)), 400)
	return fmt.Errorf("%s exited after %s (log=%s, stdout=%q): %w", label, r.elapsed.Round(time.Millisecond), logPath, snippet, r.runErr)
}

const claudeSessionSettings = `{"crossSessionInbound":"refuse"}`

const deniedSchedulingTools = "ScheduleWakeup,CronCreate"

func harnessCommand(ctx context.Context, inv *harnessInvocation, prompt, workDir string) *hostcmd.ProcessTree {
	cmd := exec.CommandContext(ctx, inv.binary, inv.args...)
	if inv.provider == ProviderAntigravity && !inv.agyStream {
		cmd.Args = append(cmd.Args, "-p="+prompt)
	} else {
		cmd.Stdin = strings.NewReader(prompt)
	}
	cmd.Dir = workDir
	cmd.WaitDelay = hostcmd.DefaultWaitDelay
	return hostcmd.NewProcessTree(cmd)
}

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
	tree := command(ctx, inv, prompt, workDir)
	cmd := tree.Command()

	startedAt := time.Now()
	tr.writeHeader(startedAt, inv.binary, workDir, inv.args)

	stdoutBuf := &cappedBuffer{limit: limits.output}
	stderrBuf := &tailBuffer{limit: limits.diagnostic}
	dec := newStreamDecoder(inv, &progressEmitter{fn: opts.progress, role: role, provider: inv.provider}, opts.onLimits, opts.execution.now)
	splitter := &lineSplitter{limit: limits.line, dec: dec}
	stdoutSink := &streamSink{section: transcriptStdout, tr: tr, capture: io.MultiWriter(stdoutBuf, splitter)}
	cmd.Stdout = stdoutSink
	stderrSink := &streamSink{section: transcriptStderr, tr: tr, capture: stderrBuf}
	if !opts.suppressStderr {
		stderrSink.terminal = os.Stderr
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

	runErr := runHarnessCommand(ctx, tree)
	close(done)
	drainIncomplete := stdoutSink.incomplete.Load() || stderrSink.incomplete.Load()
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
	if m := res.streamMetrics.CommandTime; m != nil && (stdoutSink.incomplete.Load() || errors.Is(runErr, exec.ErrWaitDelay)) {
		m.Partial = true
	}
	if qs, ok := dec.(quotaSignaler); ok {
		res.quota = qs.quotaSignal()
	}
	if rt, ok := dec.(resultTotaler); ok {
		res.totals = rt.resultTotals()
	}
	if inv.outPath != "" {
		res.selectOutputFile(inv.outPath, dec, limits.output)
	} else {
		res.selectStreamOutput(dec, stdoutBuf.truncated, limits.output)
	}
	if adapter, ok := dec.(usageAdapter); ok && res.outputErr == nil {
		tokens := adapter.outputUsage(res.output)
		res.adapterTokens = &tokens
	}
	return res
}

func runHarnessCommand(ctx context.Context, tree *hostcmd.ProcessTree) error {
	cmd := tree.Command()
	var stopErr error
	kill := cmd.Cancel
	cmd.Cancel = func() error {
		err := kill()
		if err == nil {
			stopErr = ctx.Err()
		}
		return err
	}
	err := tree.Run()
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

func (r *harnessRun) selectStreamOutput(dec streamDecoder, stdoutTruncated bool, limit int) {
	payload, legacy, err := dec.result()
	switch {
	case err != nil:
		r.outputErr = fmt.Errorf("%s: %w", r.role, err)
	case legacy:
		r.output = r.stdout
		if stdoutTruncated {
			r.outputErr = fmt.Errorf("%w: %s stdout is larger than %d bytes", errOutputTooLarge, r.role, limit)
		} else if r.streamMetrics.CommandTime != nil {
			if i := bytes.IndexByte(r.output, '{'); i >= 0 && json.Valid(r.output[i:]) {
				r.streamMetrics.CommandTime = nil
			}
		}
	default:
		r.output = payload
	}
}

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
	metrics          Metrics
}

type decodedOutput struct {
	env     agentEnvelope
	payload map[string]json.RawMessage
}

func uniqueResult(raw string) bool {
	if !strings.HasPrefix(raw, "{") {
		return false
	}
	d := json.NewDecoder(strings.NewReader(raw))
	if !jsonwire.UniqueKeys(d, true) {
		return false
	}
	_, err := d.Token()
	return err == io.EOF
}

func decodeAgentOutput(raw []byte, role, payloadKey string, edits bool) (*decodedOutput, error) {
	trimmed := strings.TrimSpace(string(raw))
	if edits && !uniqueResult(trimmed) {
		return nil, errors.New("invalid or ambiguous edit result")
	}
	idx := strings.Index(trimmed, "{")
	if idx < 0 {
		return nil, fmt.Errorf("no JSON object in %s output", role)
	}

	var top map[string]json.RawMessage
	if err := json.NewDecoder(strings.NewReader(trimmed[idx:])).Decode(&top); err != nil {
		return nil, fmt.Errorf("decode %s JSON: %w", role, err)
	}

	out := &decodedOutput{}
	if err := decodeEnvelope(top, &out.env); err != nil {
		return nil, fmt.Errorf("decode %s envelope: %w", role, err)
	}
	env := &out.env

	if env.IsError || hasErrorPrefix(env.Subtype) || hasErrorPrefix(env.Type) {
		return nil, fmt.Errorf("%s returned error envelope (type=%q, subtype=%q, turns=%d): %s",
			role, env.Type, env.Subtype, env.NumTurns, truncate(env.Result, 400))
	}

	hasStructured := len(env.StructuredOutput) > 0 && !isJSONNull(env.StructuredOutput)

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

	if rIdx := strings.Index(env.Result, "{"); rIdx >= 0 {
		end := strings.LastIndexByte(env.Result, '}') + 1
		if edits && (end <= rIdx || !uniqueResult(env.Result[rIdx:end])) {
			return nil, errors.New("ambiguous nested edit result")
		}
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

func isSuccessEnvelopeStatus(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "success", "succeeded", "ok", "completed", "complete":
		return true
	}
	return false
}

func hasErrorPrefix(s string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(s)), "error")
}

var coderPayloadFieldKeys = []string{"prUrl", "branch", "prTitle", "prBody", "summary", "files"}

func hasAnyKey(obj map[string]json.RawMessage, keys []string) bool {
	for _, k := range keys {
		if _, ok := obj[k]; ok {
			return true
		}
	}
	return false
}

func directPayloadKeys(payloadKey string) []string {
	if payloadKey == "status" {
		return []string{"status", "prUrl", "branch", "prTitle", "prBody", "files"}
	}
	return []string{payloadKey, "comments"}
}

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

func isJSONNull(raw json.RawMessage) bool {
	return strings.TrimSpace(string(raw)) == "null"
}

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
