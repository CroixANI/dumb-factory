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
	"dumb-factory/internal/prompts"
	"dumb-factory/internal/shutdown"
)

const HeartbeatInterval = 30 * time.Second

const DefaultAllowedTools = "Read,Edit,Write,Glob,Grep,Bash(git *),Bash(gh *)"

const editTools = "Read,Edit,Write,Glob,Grep,Bash(git status *),Bash(git diff *),Bash(git log *),Bash(git show *),Bash(git rev-parse *),Bash(git branch --show-current)"

const deniedEditTools = deniedSchedulingTools + ",Bash(git add *),Bash(git mv *),Bash(git rm *),Bash(git commit *),Bash(git push *),Bash(git checkout *),Bash(git switch *),Bash(git reset *),Bash(git merge *)"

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

	Files []string `json:"-"`
}

type Coder interface {
	Run(ctx context.Context, prompt string, workDir string) (*CoderResult, error)
}

type BeginEdits func(context.Context, string) (string, func(context.Context, []string, string) error, error)

type SubprocessCoder struct {
	EditOnly       bool
	BeginEdits     BeginEdits
	Provider       string
	Binary         string
	AllowedTools   string
	CheckPrograms  []string
	HostChecks     bool
	Model          string
	Effort         string
	LogDir         string
	RunLabel       string
	Logger         *slog.Logger
	SuppressStderr bool
	Timeout        time.Duration
	WaitDelay      time.Duration
	OnProgress     ProgressFunc
	OnLimits       LimitsFunc

	execution harnessExecution
}

func (s *SubprocessCoder) settings() config.AgentConfig {
	return config.AgentConfig{Provider: s.Provider, Binary: s.Binary}.ResolvedCoder()
}

func (s *SubprocessCoder) effectiveTimeout() time.Duration {
	if s.Timeout <= 0 {
		return config.DefaultCoderTimeout
	}
	return s.Timeout
}

func (s *SubprocessCoder) EffectiveProvider() string {
	return s.settings().Provider
}

func (s *SubprocessCoder) resultSchema(strict bool) string {
	if s.BeginEdits != nil {
		return editSchema
	}
	if strict {
		return coderStrictJSONSchema
	}
	return coderJSONSchema
}

func (s *SubprocessCoder) buildInvocation(workDir string) (*harnessInvocation, error) {
	settings := s.settings()
	provider := settings.Provider
	if !config.IsSupportedProvider(provider) {
		return nil, fmt.Errorf("unsupported coder provider %q (expected claude, antigravity/agy or codex)", provider)
	}
	inv := &harnessInvocation{provider: provider, binary: settings.Binary, waitDelay: s.WaitDelay}

	switch provider {
	case ProviderClaude:
		inv.args = s.buildArgs()
	case ProviderAntigravity:
		inv.args = appendModelEffort([]string{
			"--output-format", "stream-json",
			"--json-schema", s.resultSchema(false),
			"--mode", "accept-edits",
			"--sandbox",
		}, s.Model, s.Effort)
	case ProviderCodex:
		schema := s.resultSchema(true)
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

func admitSubprocess(ctx context.Context, logger *slog.Logger, role, provider string) error {
	if err := shutdown.Admit(ctx); err != nil {
		logger.Info("subprocess not started: stopped by shutdown", "role", role, "provider", provider)
		return err
	}
	return nil
}

func (s *SubprocessCoder) Run(ctx context.Context, prompt string, workDir string) (*CoderResult, error) {
	logger := s.Logger
	if logger == nil {
		logger = slog.Default()
	}

	if err := admitSubprocess(ctx, logger, "coder", s.EffectiveProvider()); err != nil {
		return nil, err
	}
	inv, err := s.buildInvocation(workDir)
	if err != nil {
		return nil, err
	}
	defer inv.cleanup()

	var branch string
	var commit func(context.Context, []string, string) error
	if s.BeginEdits != nil {
		branch, commit, err = s.BeginEdits(ctx, workDir)
		if err != nil {
			return nil, fmt.Errorf("prepare host commit: %w", err)
		}
		if commit == nil || branch == "" {
			return nil, errors.New("missing host commit target")
		}
		prompt = prompts.HostCommit(branch, prompt, s.HostChecks)
	}
	promptBytes := len(prompt)
	if inv.provider == ProviderAntigravity {
		if prompt, err = prepareAgyInput(inv, prompt); err != nil {
			return nil, err
		}
	}
	if err := admitSubprocess(ctx, logger, "coder", inv.provider); err != nil {
		return nil, err
	}
	timeout := s.effectiveTimeout()
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	logger.Info("starting coder subprocess",
		"provider", inv.provider,
		"binary", inv.binary,
		"work_dir", workDir,
		"prompt_bytes", promptBytes,
		"agy_stream", inv.agyStream,
		"timeout", timeout.String(),
	)
	logger.Debug("coder subprocess arguments", "args", inv.args)

	run := runHarness(runCtx, inv, prompt, workDir, harnessOptions{
		role:           "coder",
		label:          s.RunLabel,
		logDir:         s.LogDir,
		suppressStderr: s.SuppressStderr,
		logger:         logger,
		progress:       s.OnProgress,
		onLimits:       s.OnLimits,
		execution:      s.execution,
	})

	resp, parseErr := parseHarnessOutput(run, func(raw []byte) (*CoderResult, error) {
		return parseCoderOutput(raw, commit != nil)
	})
	logPath := run.finish(parseErr)
	failed := func(err error) (*CoderResult, error) {
		return failedCoderResult(run, logPath), err
	}

	switch {
	case errors.Is(run.runErr, context.Canceled):
		return failed(fmt.Errorf("%s canceled (log=%s): %w", inv.binary, logPath, run.runErr))
	case errors.Is(run.runErr, context.DeadlineExceeded):
		return failed(fmt.Errorf("%s timed out after %s (log=%s): %w", inv.binary, timeout, logPath, run.runErr))
	}

	if qe := detectQuota(inv.provider, "coder", run, time.Now()); qe != nil {
		qe.LogFile = logPath
		logger.Warn("coder quota reached", "provider", qe.Provider, "reason", qe.Reason,
			"reset_known", qe.ResetKnown(), "reset_at", qe.ResetAt, "log_file", logPath)
		return failed(qe)
	}

	if run.runErr != nil {
		if run.notStarted {
			return nil, &NotStartedError{Err: fmt.Errorf("%s could not be started (log=%s): %w", inv.binary, logPath, run.runErr)}
		}
		snippet := truncate(strings.TrimSpace(string(run.stdout)), 400)
		return failed(fmt.Errorf("%s exited after %s (log=%s, stdout=%q): %w", inv.binary, run.elapsed.Round(time.Millisecond), logPath, snippet, run.runErr))
	}

	if parseErr != nil {
		return failed(fmt.Errorf("parse coder output (log=%s): %w", logPath, parseErr))
	}

	if commit != nil {
		if err := resp.CommitEdits(ctx, branch, commit); err != nil {
			return failed(err)
		}
	}
	resp.LogFile = logPath
	metrics, durationMS := run.measurements(resp.Metrics, resp.DurationMS)
	resp.setMetrics(metrics)
	resp.DurationMS = durationMS
	return resp, nil
}

func failedCoderResult(run *harnessRun, logPath string) *CoderResult {
	if run.notStarted {
		return nil
	}
	metrics, durationMS := run.reportedMeasurements()
	res := &CoderResult{LogFile: logPath, DurationMS: durationMS}
	res.setMetrics(metrics)
	return res
}

func (r *CoderResult) CommitEdits(ctx context.Context, branch string, commit func(context.Context, []string, string) error) error {
	if r.Status == "failed" {
		return nil
	}
	if r.Status != "success" || r.PRUrl != nil || r.Branch == nil || *r.Branch != branch || len(r.Files) == 0 {
		return errors.New("invalid coder edit handoff")
	}
	var title string
	if r.PRTitle != nil {
		title = *r.PRTitle
	}
	if err := commit(ctx, r.Files, title); err != nil {
		return fmt.Errorf("commit coder edits: %w", err)
	}
	return nil
}

func (s *SubprocessCoder) buildArgs() []string {
	editOnly := s.BeginEdits != nil || s.EditOnly
	allowedTools := s.AllowedTools
	if allowedTools == "" {
		builtIn := DefaultAllowedTools
		if editOnly {
			builtIn = editTools
		}
		allowedTools = withCheckPrograms(builtIn, s.CheckPrograms)
	}
	deniedTools := deniedSchedulingTools
	if editOnly {
		deniedTools = deniedEditTools
	}
	args := []string{
		"-p",
		"--output-format", "stream-json",
		"--verbose",
		"--json-schema", s.resultSchema(false),
		"--permission-mode", "acceptEdits",
		"--allowedTools", allowedTools,
		"--disallowedTools", deniedTools,
		"--max-turns", "200",
		"--settings", claudeSessionSettings,
	}
	return appendModelEffort(args, s.Model, s.Effort)
}

func withCheckPrograms(builtIn string, programs []string) string {
	rules := []string{builtIn}
	for _, program := range programs {
		rules = append(rules, fmt.Sprintf("Bash(%s *)", program))
	}
	return strings.Join(rules, ",")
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
	return parseCoderOutput(raw, false)
}

func parseCoderOutput(raw []byte, edits bool) (*CoderResult, error) {
	dec, err := decodeAgentOutput(raw, "coder", "status", edits)
	if err != nil {
		return nil, err
	}
	res, err := validateCoderPayload(dec.payload)
	if err != nil {
		return nil, err
	}
	if edits && res.Status == "success" {
		if err := json.Unmarshal(dec.payload["files"], &res.Files); err != nil {
			return nil, fmt.Errorf("invalid edit file list: %w", err)
		}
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
