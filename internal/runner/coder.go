// Package runner contains the logic for running the coder subprocess and
// watching a pull request until it merges or closes.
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
	"strings"
	"time"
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
}

// Coder runs a task and returns a result. The default implementation spawns
// a subprocess (e.g. claude -p). Future implementations could call an API directly.
type Coder interface {
	Run(ctx context.Context, prompt string, workDir string) (*CoderResult, error)
}

// SubprocessCoder invokes an external binary (e.g. "claude") as a subprocess.
// It satisfies the Coder interface.
type SubprocessCoder struct {
	// Binary is the path or name of the coder executable (e.g. "claude").
	Binary string
	// AllowedTools overrides DefaultAllowedTools when non-empty.
	AllowedTools string
	// Model, when non-empty, is forwarded to the coder CLI as --model.
	Model string
	// Effort, when non-empty, is forwarded to the coder CLI as --effort.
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
}

// Run invokes the coder binary with the prompt on stdin and returns its parsed
// JSON response. It enforces CoderTimeout via a context deadline.
func (s *SubprocessCoder) Run(ctx context.Context, prompt string, workDir string) (*CoderResult, error) {
	logger := s.Logger
	if logger == nil {
		logger = slog.Default()
	}

	runCtx, cancel := context.WithTimeout(ctx, CoderTimeout)
	defer cancel()

	args := s.buildArgs()

	startedAt := time.Now()
	logger.Info("starting coder subprocess",
		"binary", s.Binary,
		"work_dir", workDir,
		"prompt_bytes", len(prompt),
		"timeout", CoderTimeout.String(),
	)
	logger.Debug("coder subprocess arguments", "args", args)

	cmd := exec.CommandContext(runCtx, s.Binary, args...)
	cmd.Stdin = strings.NewReader(prompt)
	cmd.Dir = workDir

	var stdoutBuf, stderrBuf bytes.Buffer
	cmd.Stdout = &stdoutBuf
	if s.SuppressStderr {
		cmd.Stderr = &stderrBuf // capture only for run log
	} else {
		cmd.Stderr = io.MultiWriter(os.Stderr, &stderrBuf) // stream live and capture for run log
	}

	done := make(chan struct{})
	go func() {
		ticker := time.NewTicker(HeartbeatInterval)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-runCtx.Done():
				return
			case <-ticker.C:
				logger.Info("coder still running",
					"binary", s.Binary,
					"label", s.RunLabel,
					"elapsed", time.Since(startedAt).Round(time.Second).String(),
				)
			}
		}
	}()

	runErr := cmd.Run()
	close(done)
	elapsed := time.Since(startedAt)

	resp, parseErr := ParseCoderOutput(stdoutBuf.Bytes())

	logPath := ""
	if s.LogDir != "" {
		var saveErr error
		logPath, saveErr = writeRunLog(s.LogDir, s.RunLabel, startedAt, elapsed, s.Binary, workDir, args, stdoutBuf.Bytes(), stderrBuf.Bytes(), runErr, parseErr)
		if saveErr != nil {
			logger.Warn("failed to save coder run log", "dir", s.LogDir, "err", saveErr)
		} else {
			logger.Info("saved coder run log", "log_file", logPath, "duration", elapsed.Round(time.Millisecond).String())
		}
	}

	if runErr != nil {
		if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
			return nil, fmt.Errorf("%s timed out after %s (log=%s): %w", s.Binary, CoderTimeout, logPath, runErr)
		}
		// If the process exited non-zero but still emitted a parseable error/result,
		// surface the snippet to aid diagnosis.
		snippet := truncate(strings.TrimSpace(stdoutBuf.String()), 400)
		return nil, fmt.Errorf("%s exited after %s (log=%s, stdout=%q): %w", s.Binary, elapsed.Round(time.Millisecond), logPath, snippet, runErr)
	}

	if parseErr != nil {
		return nil, fmt.Errorf("parse coder output (log=%s): %w", logPath, parseErr)
	}

	resp.LogFile = logPath
	if resp.DurationMS == 0 {
		resp.DurationMS = elapsed.Milliseconds()
	}
	return resp, nil
}

// buildArgs returns the CLI arguments for a coder run, forwarding optional
// Model and Effort settings only when configured.
func (s *SubprocessCoder) buildArgs() []string {
	allowedTools := s.AllowedTools
	if allowedTools == "" {
		allowedTools = DefaultAllowedTools
	}
	args := []string{
		"-p",
		"--output-format", "json",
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

// claudeEnvelope mirrors the JSON envelope produced by `claude -p --output-format json`.
type claudeEnvelope struct {
	Type             string          `json:"type"`
	Subtype          string          `json:"subtype"`
	IsError          bool            `json:"is_error"`
	DurationMS       int64           `json:"duration_ms"`
	NumTurns         int             `json:"num_turns"`
	TotalCostUSD     float64         `json:"total_cost_usd"`
	SessionID        string          `json:"session_id"`
	Result           string          `json:"result"`
	StructuredOutput json.RawMessage `json:"structured_output"`

	// Direct CoderResult fields (for non-envelope coders or tests).
	Status  string  `json:"status"`
	PRUrl   *string `json:"prUrl"`
	Branch  *string `json:"branch"`
	PRTitle *string `json:"prTitle"`
	PRBody  *string `json:"prBody"`
	Summary string  `json:"summary"`
}

// ParseCoderOutput parses raw coder stdout into a CoderResult.
// It supports both Claude Code's `--output-format json` envelope (extracting
// `structured_output` or JSON inside `result`) and a direct CoderResult object.
func ParseCoderOutput(raw []byte) (*CoderResult, error) {
	trimmed := strings.TrimSpace(string(raw))
	idx := strings.Index(trimmed, "{")
	if idx < 0 {
		return nil, fmt.Errorf("no JSON object in coder output: %s", truncate(trimmed, 400))
	}

	dec := json.NewDecoder(strings.NewReader(trimmed[idx:]))
	var env claudeEnvelope
	if err := dec.Decode(&env); err != nil {
		return nil, fmt.Errorf("decode coder JSON: %w (raw: %s)", err, truncate(trimmed, 400))
	}

	// Case 1: Claude JSON envelope with structured_output populated.
	if len(env.StructuredOutput) > 0 && string(env.StructuredOutput) != "null" {
		var res CoderResult
		if err := json.Unmarshal(env.StructuredOutput, &res); err != nil {
			return nil, fmt.Errorf("decode structured_output: %w", err)
		}
		if err := validateCoderResult(&res); err != nil {
			return nil, err
		}
		applyEnvelopeMeta(&res, &env)
		return &res, nil
	}

	// Case 2: Direct CoderResult JSON object at top level.
	if env.Status != "" {
		res := CoderResult{
			Status:  env.Status,
			PRUrl:   env.PRUrl,
			Branch:  env.Branch,
			PRTitle: env.PRTitle,
			PRBody:  env.PRBody,
			Summary: env.Summary,
		}
		if err := validateCoderResult(&res); err != nil {
			return nil, err
		}
		return &res, nil
	}

	// Case 3: Claude JSON envelope error without structured_output.
	if env.IsError {
		return nil, fmt.Errorf("coder returned error envelope (subtype=%q, turns=%d): %s",
			env.Subtype, env.NumTurns, truncate(env.Result, 400))
	}

	// Case 4: Claude JSON envelope where JSON was emitted inside `result` text.
	if rIdx := strings.Index(env.Result, "{"); rIdx >= 0 {
		var res CoderResult
		rDec := json.NewDecoder(strings.NewReader(env.Result[rIdx:]))
		if err := rDec.Decode(&res); err == nil && validateCoderResult(&res) == nil {
			applyEnvelopeMeta(&res, &env)
			return &res, nil
		}
	}

	return nil, fmt.Errorf("coder JSON missing valid status/structured_output (type=%q, subtype=%q, is_error=%v, result=%q)",
		env.Type, env.Subtype, env.IsError, truncate(env.Result, 200))
}

func validateCoderResult(res *CoderResult) error {
	switch res.Status {
	case "success", "failed":
		return nil
	default:
		return fmt.Errorf("invalid coder status %q (expected \"success\" or \"failed\")", res.Status)
	}
}

func applyEnvelopeMeta(res *CoderResult, env *claudeEnvelope) {
	res.NumTurns = env.NumTurns
	res.CostUSD = env.TotalCostUSD
	res.SessionID = env.SessionID
	res.DurationMS = env.DurationMS
}

func writeRunLog(
	logDir, label string,
	startedAt time.Time,
	elapsed time.Duration,
	binary, workDir string,
	args []string,
	stdout, stderr []byte,
	runErr, parseErr error,
) (string, error) {
	if err := os.MkdirAll(logDir, 0o700); err != nil {
		return "", err
	}

	safeLabel := sanitizeLabel(label)
	name := fmt.Sprintf("%s-%s.log", startedAt.Format("20060102-150405"), safeLabel)
	path := filepath.Join(logDir, name)

	var sb strings.Builder
	fmt.Fprintf(&sb, "timestamp: %s\n", startedAt.Format(time.RFC3339))
	fmt.Fprintf(&sb, "duration:  %s\n", elapsed.Round(time.Millisecond))
	fmt.Fprintf(&sb, "binary:    %s\n", binary)
	fmt.Fprintf(&sb, "work_dir:  %s\n", workDir)
	fmt.Fprintf(&sb, "args:      %s\n", strings.Join(args, " "))
	if runErr != nil {
		fmt.Fprintf(&sb, "run_err:   %v\n", runErr)
	}
	if parseErr != nil {
		fmt.Fprintf(&sb, "parse_err: %v\n", parseErr)
	}
	sb.WriteString("\n--- STDERR ---\n")
	sb.Write(stderr)
	sb.WriteString("\n--- STDOUT ---\n")
	sb.Write(stdout)
	sb.WriteByte('\n')

	if err := os.WriteFile(path, []byte(sb.String()), 0o600); err != nil {
		return "", err
	}
	return path, nil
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

// --- v2: Parallel workers ---
// To run multiple issues in parallel, replace the sequential loop in main.go
// with a worker pool. Each worker calls runner.RunCoder on its own issue.
// If using git worktrees, create one per slot: runner.PrepareWorktree(repoRoot, branchName)
// and pass the worktree path as the working directory to RunCoder.
// Config.Slots (default 1) controls the pool size.
// See SubprocessCoder.Run for the coder's signature.
