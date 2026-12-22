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

const CoderTimeout = 30 * time.Minute

const HeartbeatInterval = 30 * time.Second

const DefaultAllowedTools = "Read,Edit,Write,Glob,Grep,Bash(git *),Bash(gh *),Bash(go *),Bash(gofmt *),Bash(golangci-lint *)"

const coderProperties = `"properties":{"status":{"type":"string","enum":["success","failed"]},"prUrl":{"type":["string","null"]},"branch":{"type":["string","null"]},"prTitle":{"type":["string","null"]},"prBody":{"type":["string","null"]},"summary":{"type":"string"}}`

const coderJSONSchema = `{"type":"object",` + coderProperties + `,"required":["status","prUrl","summary"]}`

const coderStrictJSONSchema = `{"type":"object","additionalProperties":false,` + coderProperties + `,"required":["status","prUrl","branch","prTitle","prBody","summary"]}`

const editSchema = `{"type":"object","additionalProperties":false,"properties":{"files":{"type":"array","items":{"type":"string"}},"status":{"type":"string","enum":["success","failed"]},"prUrl":{"type":["string","null"]},"branch":{"type":["string","null"]},"prTitle":{"type":["string","null"]},"prBody":{"type":["string","null"]},"summary":{"type":"string"}},"required":["files","status","prUrl","branch","prTitle","prBody","summary"]}`

type CoderResult struct {
	Status     string  `json:"status"`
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
	Metrics    Metrics `json:"-"`
}

type Coder interface {
	Run(ctx context.Context, prompt string, workDir string) (*CoderResult, error)
}

type SubprocessCoder struct {
	BeginEdits     func(context.Context, string) (string, func(context.Context, []string) error, error)
	Provider       string
	Binary         string
	AllowedTools   string
	Model          string
	Effort         string
	LogDir         string
	RunLabel       string
	Logger         *slog.Logger
	SuppressStderr bool
	OnProgress     ProgressFunc

	execution harnessExecution
}

func (s *SubprocessCoder) settings() config.AgentConfig {
	return config.AgentConfig{Provider: s.Provider, Binary: s.Binary}.ResolvedCoder()
}

func (s *SubprocessCoder) EffectiveProvider() string {
	return s.settings().Provider
}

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
Run all required checks. Use writable temporary caches if the project tools need them.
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

func appendModelEffort(args []string, model, effort string) []string {
	if model != "" {
		args = append(args, "--model", model)
	}
	if effort != "" {
		args = append(args, "--effort", effort)
	}
	return args
}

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

func (r *CoderResult) setMetrics(m Metrics) {
	r.Metrics = m
	r.NumTurns, r.CostUSD = legacyMetrics(m)
}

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
