// Package runner runs coder and reviewer subprocesses.
package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"dumb-factory/internal/config"
)

// CoderTimeout is the maximum wall-clock time a single coder run may take.
// Raise this constant if your tasks reliably need more time.
const CoderTimeout = 30 * time.Minute

// HeartbeatInterval controls how often a progress log is emitted while waiting
// for the coder subprocess to finish.
const HeartbeatInterval = 30 * time.Second

// DefaultAllowedTools is the tool permission list passed to the coder CLI.
// It permits file editing, search, git/gh operations, and Go verification checks.
const DefaultAllowedTools = "Read,Edit,Write,Glob,Grep,Bash(git *),Bash(gh *),Bash(go *),Bash(gofmt *),Bash(golangci-lint *)"

// coderJSONSchema is passed inline to the coder so it returns structured output.
const coderJSONSchema = `{"type":"object","properties":{"status":{"type":"string","enum":["success","failed"]},"prUrl":{"type":["string","null"]},"branch":{"type":["string","null"]},"prTitle":{"type":["string","null"]},"prBody":{"type":["string","null"]},"summary":{"type":"string"}},"required":["status","prUrl","summary"]}`

// coderStrictJSONSchema is the strict-mode variant of coderJSONSchema used
// with codex --output-schema: every key is required, optional values are
// nullable and no additional properties are allowed.
const coderStrictJSONSchema = `{"type":"object","additionalProperties":false,"properties":{"status":{"type":"string","enum":["success","failed"]},"prUrl":{"type":["string","null"]},"branch":{"type":["string","null"]},"prTitle":{"type":["string","null"]},"prBody":{"type":["string","null"]},"summary":{"type":"string"}},"required":["status","prUrl","branch","prTitle","prBody","summary"]}`

const editSchema = `{"type":"object","additionalProperties":false,"properties":{"files":{"type":"array","items":{"type":"string"}},"status":{"type":"string","enum":["success","failed"]},"prUrl":{"type":["string","null"]},"branch":{"type":["string","null"]},"prTitle":{"type":["string","null"]},"prBody":{"type":["string","null"]},"summary":{"type":"string"}},"required":["files","status","prUrl","branch","prTitle","prBody","summary"]}`

// CoderResult is what we expect back from the coder's JSON output, enriched
// with run metadata when available.
type CoderResult struct {
	Status     string  `json:"status"` // "success" | "failed"
	PRUrl      *string `json:"prUrl"`
	Branch     *string `json:"branch"`
	PRTitle    *string `json:"prTitle,omitempty"`
	PRBody     *string `json:"prBody,omitempty"`
	Summary    string  `json:"summary"`
	NumTurns   int     `json:"-"`
	CostUSD    float64 `json:"-"`
	SessionID  string  `json:"-"`
	DurationMS int64   `json:"-"`
	LogFile    string  `json:"-"`
	// Metrics holds presence-aware usage; nil fields were not reported.
	Metrics Metrics `json:"-"`
}

// Coder runs a task and returns a result. The default implementation spawns
// a subprocess (e.g. claude -p). Future implementations could call an API directly.
type Coder interface {
	Run(ctx context.Context, prompt string, workDir string) (*CoderResult, error)
}

// SubprocessCoder invokes a headless coding-agent CLI (claude, agy or codex)
// as a subprocess. It satisfies the Coder interface.
type SubprocessCoder struct {
	// BeginEdits enables the explicit local commit handoff for Codex.
	BeginEdits func(context.Context, string) (string, func(context.Context, []string) error, error)
	// Provider selects the harness: "claude", "antigravity"/"agy" or "codex".
	// When empty it is inferred from Binary for known harness names and
	// otherwise defaults to "claude".
	Provider string
	// Binary is the path or name of the coder executable. When empty the
	// provider's default binary is used ("claude", "agy" or "codex").
	Binary string
	// AllowedTools overrides DefaultAllowedTools when non-empty (claude only).
	AllowedTools string
	// Model, when non-empty, is forwarded to the coder CLI as --model.
	Model string
	// Effort, when non-empty, is forwarded as --effort or a Codex config override.
	Effort string
	// LogDir, when non-empty, receives a timestamped transcript file per run.
	LogDir string
	// RunLabel is an optional tag included in log filenames (e.g. "issue-5").
	RunLabel string
	// Logger receives structured run logs. Uses slog.Default() when nil.
	Logger *slog.Logger
	// SuppressStderr, when true, captures coder stderr only into the run log
	// buffer (saved under LogDir) instead of also streaming it to os.Stderr.
	// Multi-slot runs set this to avoid interleaved terminal output.
	SuppressStderr bool
	// OnProgress, when set, receives bounded live progress updates decoded
	// from the harness stream. It must return quickly.
	OnProgress ProgressFunc

	execution harnessExecution
}

func (s *SubprocessCoder) settings() config.AgentConfig {
	return config.AgentConfig{Provider: s.Provider, Binary: s.Binary}.ResolvedCoder()
}

// EffectiveProvider returns the canonical provider this coder runs ("claude",
// "antigravity" or "codex"), resolved exactly as Run resolves it. Unknown
// explicit providers are returned lower-cased; Run rejects them.
func (s *SubprocessCoder) EffectiveProvider() string {
	return s.settings().Provider
}

// buildInvocation prepares the command for the configured provider. For codex
// it creates a temporary directory containing the schema file; the caller must
// call inv.cleanup().
func (s *SubprocessCoder) buildInvocation(workDir string) (*harnessInvocation, error) {
	settings := s.settings()
	provider := settings.Provider
	if !config.IsSupportedProvider(provider) {
		return nil, fmt.Errorf("unsupported coder provider %q (expected claude, antigravity/agy or codex)", provider)
	}
	inv := &harnessInvocation{provider: provider, binary: settings.Binary}

	switch provider {
	case ProviderClaude:
		inv.args = s.buildArgs()
	case ProviderAntigravity:
		// Large prompts switch to stream-json input before execution.
		inv.args = appendModelEffort([]string{
			"--output-format", "stream-json",
			"--json-schema", coderJSONSchema,
			"--mode", "accept-edits",
			"--sandbox",
		}, s.Model, s.Effort)
	case ProviderCodex:
		schema := coderStrictJSONSchema
		if s.BeginEdits != nil {
			schema = editSchema
		}
		dir, schemaPath, outPath, err := writeTempSchema(schema)
		if err != nil {
			return nil, err
		}
		inv.tempDir = dir
		inv.outPath = outPath
		inv.args = codexExecArgs("workspace-write", schemaPath, outPath, workDir, s.Model, s.Effort)
	}
	return inv, nil
}

// Run invokes the coder harness with the supplied prompt and returns its
// parsed JSON response. It enforces CoderTimeout via a context deadline.
// Unsupported providers fail before any subprocess is spawned.
func (s *SubprocessCoder) Run(ctx context.Context, prompt string, workDir string) (*CoderResult, error) {
	logger := s.Logger
	if logger == nil {
		logger = slog.Default()
	}

	inv, err := s.buildInvocation(workDir)
	if err != nil {
		return nil, err
	}
	defer inv.cleanup()

	var branch string
	var commit func(context.Context, []string) error
	if inv.provider == ProviderCodex && s.BeginEdits != nil {
		branch, commit, err = s.BeginEdits(ctx, workDir)
		if err != nil {
			return nil, fmt.Errorf("prepare host commit: %w", err)
		}
		prompt = fmt.Sprintf(`Host commit mode supersedes all branch creation, staging and commit steps below.
The host owns Git metadata and has already checked out %s. Edit files only in this worktree.
Do not switch branches, stage, commit, push or request elevated permissions.
Run all required checks. Use writable temporary Go and lint caches if needed.
Report any sandbox-only test skips. CI must still exercise the full suite.
On success return status success, branch %s, prUrl null and files listing every intended
added, modified and deleted repository-relative file exactly once. Leave those edits unstaged.
The host checks the list and commits. On failure return status failed and files [].

`, branch, branch) + prompt
	}
	promptBytes := len(prompt)
	if inv.provider == ProviderAntigravity {
		if prompt, err = prepareAgyInput(inv, prompt); err != nil {
			return nil, err
		}
	}
	runCtx, cancel := context.WithTimeout(ctx, CoderTimeout)
	defer cancel()

	logger.Info("starting coder subprocess",
		"provider", inv.provider,
		"binary", inv.binary,
		"work_dir", workDir,
		"prompt_bytes", promptBytes,
		"agy_stream", inv.agyStream,
		"timeout", CoderTimeout.String(),
	)
	logger.Debug("coder subprocess arguments", "args", inv.args)

	run := runHarness(runCtx, inv, prompt, workDir, harnessOptions{
		role:           "coder",
		label:          s.RunLabel,
		logDir:         s.LogDir,
		suppressStderr: s.SuppressStderr,
		logger:         logger,
		progress:       s.OnProgress,
		execution:      s.execution,
	})

	resp, parseErr := parseHarnessOutput(run, ParseCoderOutput)
	logPath := run.finish(parseErr)

	switch {
	case errors.Is(run.runErr, context.Canceled):
		return nil, fmt.Errorf("%s canceled (log=%s): %w", inv.binary, logPath, run.runErr)
	case errors.Is(run.runErr, context.DeadlineExceeded):
		return nil, fmt.Errorf("%s timed out after %s (log=%s): %w", inv.binary, CoderTimeout, logPath, run.runErr)
	}

	// Verified quota failures take precedence over generic exit and parse
	// errors so callers can pause the provider instead of retrying.
	if qe := detectQuota(inv.provider, "coder", run, time.Now()); qe != nil {
		qe.LogFile = logPath
		logger.Warn("coder quota reached", "provider", qe.Provider, "reason", qe.Reason,
			"reset_known", qe.ResetKnown(), "reset_at", qe.ResetAt, "log_file", logPath)
		return nil, qe
	}

	if run.runErr != nil {
		if run.notStarted {
			return nil, &NotStartedError{Err: fmt.Errorf("%s could not be started (log=%s): %w", inv.binary, logPath, run.runErr)}
		}
		// If the process exited non-zero but still emitted output, surface
		// the snippet to aid diagnosis.
		snippet := truncate(strings.TrimSpace(string(run.stdout)), 400)
		return nil, fmt.Errorf("%s exited after %s (log=%s, stdout=%q): %w", inv.binary, run.elapsed.Round(time.Millisecond), logPath, snippet, run.runErr)
	}

	if parseErr != nil {
		return nil, fmt.Errorf("parse coder output (log=%s): %w", logPath, parseErr)
	}

	if commit != nil && resp.Status == "success" {
		var edit struct {
			Files []string `json:"files"`
		}
		if resp.PRUrl != nil || resp.Branch == nil || *resp.Branch != branch || json.Unmarshal(run.output, &edit) != nil || len(edit.Files) == 0 {
			return nil, errors.New("invalid Codex edit handoff")
		}
		if err := commit(ctx, edit.Files); err != nil {
			return nil, fmt.Errorf("commit Codex edits: %w", err)
		}
	}
	resp.LogFile = logPath
	resp.setMetrics(resp.Metrics.orElse(run.streamMetrics))
	if resp.DurationMS == 0 {
		resp.DurationMS = run.elapsed.Milliseconds()
	}
	return resp, nil
}

// buildArgs returns the Claude Code CLI arguments for a coder run. Output is
// streamed as stream-json (which requires --verbose) for live progress,
// forwarding
// optional Model and Effort settings only when configured.
func (s *SubprocessCoder) buildArgs() []string {
	allowedTools := s.AllowedTools
	if allowedTools == "" {
		allowedTools = DefaultAllowedTools
	}
	args := []string{
		"-p",
		"--output-format", "stream-json",
		"--verbose",
		"--json-schema", coderJSONSchema,
		"--permission-mode", "acceptEdits",
		"--allowedTools", allowedTools,
		"--max-turns", "200",
	}
	return appendModelEffort(args, s.Model, s.Effort)
}

// appendModelEffort appends --model and --effort flags when non-empty.
func appendModelEffort(args []string, model, effort string) []string {
	if model != "" {
		args = append(args, "--model", model)
	}
	if effort != "" {
		args = append(args, "--effort", effort)
	}
	return args
}

// ParseCoderOutput parses the selected coder payload into a CoderResult.
// It supports CLI result envelopes (extracting
// `structured_output` or JSON inside `result`) and a direct CoderResult
// object. Error envelopes are rejected before any success data is read, and
// the payload must contain a valid status, a present (possibly null) prUrl
// and a non-empty summary.
func ParseCoderOutput(raw []byte) (*CoderResult, error) {
	dec, err := decodeAgentOutput(raw, "coder", "status")
	if err != nil {
		return nil, err
	}
	res, err := validateCoderPayload(dec.payload)
	if err != nil {
		return nil, err
	}
	res.setMetrics(dec.env.metrics)
	res.SessionID = dec.env.SessionID
	res.DurationMS = dec.env.DurationMS
	return res, nil
}

// setMetrics stores m and mirrors known turn and cost values into the legacy
// NumTurns and CostUSD fields.
func (r *CoderResult) setMetrics(m Metrics) {
	r.Metrics = m
	r.NumTurns, r.CostUSD = legacyMetrics(m)
}

// legacyMetrics returns turn and cost values, using zero for missing data.
func legacyMetrics(m Metrics) (int, float64) {
	var turns int
	var cost float64
	if m.NumTurns != nil {
		turns = *m.NumTurns
	}
	if m.CostUSD != nil {
		cost = *m.CostUSD
	}
	return turns, cost
}

// validateCoderPayload checks presence, types and allowed values of coder
// result fields and builds the CoderResult.
func validateCoderPayload(obj map[string]json.RawMessage) (*CoderResult, error) {
	status, err := requireString(obj, "status")
	if err != nil {
		return nil, fmt.Errorf("invalid coder result: %w", err)
	}
	switch status {
	case "success", "failed":
	default:
		return nil, fmt.Errorf("invalid coder status %q (expected \"success\" or \"failed\")", status)
	}
	res := &CoderResult{Status: status}
	if res.PRUrl, err = nullableString(obj, "prUrl", true); err != nil {
		return nil, fmt.Errorf("invalid coder result: %w", err)
	}
	for _, f := range []struct {
		key string
		dst **string
	}{{"branch", &res.Branch}, {"prTitle", &res.PRTitle}, {"prBody", &res.PRBody}} {
		if *f.dst, err = nullableString(obj, f.key, false); err != nil {
			return nil, fmt.Errorf("invalid coder result: %w", err)
		}
	}
	if res.Summary, err = requireString(obj, "summary"); err != nil {
		return nil, fmt.Errorf("invalid coder result: %w", err)
	}
	if strings.TrimSpace(res.Summary) == "" {
		return nil, fmt.Errorf("invalid coder result: field %q must not be empty", "summary")
	}
	return res, nil
}

// sanitizeLabel maps a run label to a filename-safe component.
func sanitizeLabel(s string) string {
	if s == "" {
		return "run"
	}
	var sb strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			sb.WriteRune(r)
		} else {
			sb.WriteByte('-')
		}
	}
	return sb.String()
}

func truncate(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen] + "…"
}

// --- v2: Parallel workers ---
// To run multiple issues in parallel, replace the sequential loop in main.go
// with a worker pool. Each worker calls runner.RunCoder on its own issue.
// If using git worktrees, create one per slot: runner.PrepareWorktree(repoRoot, branchName)
// and pass the worktree path as the working directory to RunCoder.
// Config.Slots (default 1) controls the pool size.
// See SubprocessCoder.Run for the coder's signature.
