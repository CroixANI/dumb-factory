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

// ReviewerTimeout is the maximum wall-clock time a single review round may take.
const ReviewerTimeout = 15 * time.Minute

// ReadOnlyReviewerTools is the tool permission list passed to the claude
// reviewer. It only allows reading files and inspecting git history/diffs.
const ReadOnlyReviewerTools = "Read,Glob,Grep,Bash(git diff *),Bash(git log *),Bash(git status *),Bash(git show *)"

// Supported reviewer providers (normalized names).
const (
	ReviewerProviderClaude      = "claude"
	ReviewerProviderAntigravity = "antigravity"
	ReviewerProviderCodex       = "codex"
)

// Review verdicts accepted by ParseReviewOutput.
const (
	VerdictApprove        = "approve"
	VerdictRequestChanges = "request_changes"
)

// reviewJSONSchema is the structured output contract for every reviewer
// harness. It is strict-mode compatible (all properties required, no
// additional properties) so codex --output-schema accepts it as well.
const reviewJSONSchema = `{"type":"object","additionalProperties":false,"properties":{"verdict":{"type":"string","enum":["approve","request_changes"]},"summary":{"type":"string"},"comments":{"type":"array","items":{"type":"object","additionalProperties":false,"properties":{"file":{"type":"string"},"line":{"type":"integer"},"severity":{"type":"string"},"comment":{"type":"string"}},"required":["file","line","severity","comment"]}}},"required":["verdict","summary","comments"]}`

// ReviewComment is a single finding reported by the reviewer.
type ReviewComment struct {
	File     string `json:"file"`
	Line     int    `json:"line"`
	Severity string `json:"severity"`
	Comment  string `json:"comment"`
}

// ReviewResult is the structured verdict returned by a reviewer, enriched with
// run metadata when available.
type ReviewResult struct {
	Verdict    string          `json:"verdict"` // "approve" | "request_changes"
	Summary    string          `json:"summary"`
	Comments   []ReviewComment `json:"comments"`
	NumTurns   int             `json:"-"`
	CostUSD    float64         `json:"-"`
	SessionID  string          `json:"-"`
	DurationMS int64           `json:"-"`
	LogFile    string          `json:"-"`
}

// Reviewer performs a read-only review of the work in workDir and returns a
// structured verdict.
type Reviewer interface {
	Review(ctx context.Context, prompt, workDir string) (*ReviewResult, error)
}

// SubprocessReviewer invokes a headless coding-agent CLI (claude, agy or codex)
// in read-only mode to review a pull request. It satisfies the Reviewer interface.
type SubprocessReviewer struct {
	// Provider selects the harness: "claude", "antigravity"/"agy" or "codex".
	// When empty it is inferred from Binary, defaulting to "claude".
	Provider string
	// Binary is the path or name of the reviewer executable. When empty the
	// provider's default binary is used ("claude", "agy" or "codex").
	Binary string
	// Model, when non-empty, is forwarded as --model.
	Model string
	// Effort, when non-empty, is forwarded as --effort (claude and agy only).
	Effort string
	// LogDir, when non-empty, receives a timestamped transcript file per round.
	LogDir string
	// RunLabel is an optional tag included in log filenames
	// (e.g. "review-issue-5-round-1").
	RunLabel string
	// Logger receives structured run logs. Uses slog.Default() when nil.
	Logger *slog.Logger
	// SuppressStderr, when true, captures reviewer stderr only into the run
	// log instead of also streaming it to os.Stderr.
	SuppressStderr bool
}

// NormalizeReviewerProvider maps provider aliases to canonical names
// ("agy" -> "antigravity"). When provider is empty it is inferred from the
// binary base name, defaulting to "claude".
func NormalizeReviewerProvider(provider, binary string) string {
	p := strings.ToLower(strings.TrimSpace(provider))
	if p == "" && binary != "" {
		p = strings.ToLower(strings.TrimSuffix(filepath.Base(binary), ".exe"))
	}
	switch p {
	case "agy", ReviewerProviderAntigravity:
		return ReviewerProviderAntigravity
	case ReviewerProviderCodex:
		return ReviewerProviderCodex
	case "", ReviewerProviderClaude:
		return ReviewerProviderClaude
	default:
		return p
	}
}

// reviewInvocation is a fully prepared reviewer command.
type reviewInvocation struct {
	provider string
	binary   string
	args     []string
	// outPath is the file the harness writes its final message to (codex only).
	outPath string
	// tempDir holds temporary schema/output files and must be removed by the caller.
	tempDir string
}

// buildInvocation prepares the command for the configured provider. For codex
// it creates a temporary directory containing the schema file; the caller must
// remove inv.tempDir when it is non-empty.
func (r *SubprocessReviewer) buildInvocation(workDir string) (*reviewInvocation, error) {
	provider := NormalizeReviewerProvider(r.Provider, r.Binary)
	inv := &reviewInvocation{provider: provider, binary: r.Binary}

	switch provider {
	case ReviewerProviderClaude:
		if inv.binary == "" {
			inv.binary = "claude"
		}
		inv.args = appendModelEffort([]string{
			"-p",
			"--output-format", "json",
			"--json-schema", reviewJSONSchema,
			"--allowedTools", ReadOnlyReviewerTools,
			"--max-turns", "50",
		}, r.Model, r.Effort)
	case ReviewerProviderAntigravity:
		if inv.binary == "" {
			inv.binary = "agy"
		}
		inv.args = appendModelEffort([]string{
			"--output-format", "json",
			"--json-schema", reviewJSONSchema,
			"--mode", "plan",
			"--sandbox",
		}, r.Model, r.Effort)
	case ReviewerProviderCodex:
		if inv.binary == "" {
			inv.binary = "codex"
		}
		tmp, err := os.MkdirTemp("", "dumb-factory-codex-*")
		if err != nil {
			return nil, fmt.Errorf("create codex temp dir: %w", err)
		}
		schemaPath := filepath.Join(tmp, "schema.json")
		if err := os.WriteFile(schemaPath, []byte(reviewJSONSchema), 0o600); err != nil {
			_ = os.RemoveAll(tmp)
			return nil, fmt.Errorf("write codex schema file: %w", err)
		}
		inv.tempDir = tmp
		inv.outPath = filepath.Join(tmp, "output.json")
		inv.args = []string{
			"exec",
			"-s", "read-only",
			"--ephemeral",
			"--output-schema", schemaPath,
			"-o", inv.outPath,
			"-C", workDir,
		}
		if r.Model != "" {
			inv.args = append(inv.args, "--model", r.Model)
		}
		inv.args = append(inv.args, "-")
	default:
		return nil, fmt.Errorf("unsupported reviewer provider %q (expected claude, antigravity/agy or codex)", provider)
	}
	return inv, nil
}

// Review runs the reviewer harness with the supplied prompt and returns its
// parsed verdict. It enforces ReviewerTimeout via a context deadline.
func (r *SubprocessReviewer) Review(ctx context.Context, prompt, workDir string) (*ReviewResult, error) {
	logger := r.Logger
	if logger == nil {
		logger = slog.Default()
	}

	inv, err := r.buildInvocation(workDir)
	if err != nil {
		return nil, err
	}
	if inv.tempDir != "" {
		defer func() { _ = os.RemoveAll(inv.tempDir) }()
	}

	runCtx, cancel := context.WithTimeout(ctx, ReviewerTimeout)
	defer cancel()

	startedAt := time.Now()
	logger.Info("starting reviewer subprocess",
		"provider", inv.provider,
		"binary", inv.binary,
		"model", r.Model,
		"work_dir", workDir,
		"prompt_bytes", len(prompt),
		"timeout", ReviewerTimeout.String(),
	)
	logger.Debug("reviewer subprocess arguments", "args", inv.args)

	cmd := exec.CommandContext(runCtx, inv.binary, inv.args...)
	if inv.provider == ReviewerProviderAntigravity {
		// agy requires a value for -p. Keep the prompt out of inv.args (debug and transcript).
		cmd.Args = append(cmd.Args, "-p="+prompt)
	} else {
		cmd.Stdin = strings.NewReader(prompt)
	}
	cmd.Dir = workDir

	var stdoutBuf, stderrBuf bytes.Buffer
	cmd.Stdout = &stdoutBuf
	if r.SuppressStderr {
		cmd.Stderr = &stderrBuf
	} else {
		cmd.Stderr = io.MultiWriter(os.Stderr, &stderrBuf)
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
				logger.Info("reviewer still running",
					"provider", inv.provider,
					"binary", inv.binary,
					"label", r.RunLabel,
					"elapsed", time.Since(startedAt).Round(time.Second).String(),
				)
			}
		}
	}()

	runErr := cmd.Run()
	close(done)
	elapsed := time.Since(startedAt)

	output := stdoutBuf.Bytes()
	logStdout := output
	if inv.outPath != "" {
		fileOut, readErr := os.ReadFile(inv.outPath)
		if readErr == nil && len(bytes.TrimSpace(fileOut)) > 0 {
			output = fileOut
			logStdout = append(append(append([]byte{}, stdoutBuf.Bytes()...), "\n--- OUTPUT FILE ---\n"...), fileOut...)
		}
	}

	res, parseErr := ParseReviewOutput(output)

	logPath := ""
	if r.LogDir != "" {
		var saveErr error
		logPath, saveErr = writeRunLog(r.LogDir, r.RunLabel, startedAt, elapsed, inv.binary, workDir, inv.args, logStdout, stderrBuf.Bytes(), runErr, parseErr)
		if saveErr != nil {
			logger.Warn("failed to save reviewer run log", "dir", r.LogDir, "err", saveErr)
		} else {
			logger.Info("saved reviewer run log", "log_file", logPath, "duration", elapsed.Round(time.Millisecond).String())
		}
	}

	if runErr != nil {
		if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
			return nil, fmt.Errorf("reviewer %s timed out after %s (log=%s): %w", inv.binary, ReviewerTimeout, logPath, runErr)
		}
		snippet := truncate(strings.TrimSpace(stdoutBuf.String()), 400)
		return nil, fmt.Errorf("reviewer %s exited after %s (log=%s, stdout=%q): %w", inv.binary, elapsed.Round(time.Millisecond), logPath, snippet, runErr)
	}
	if parseErr != nil {
		return nil, fmt.Errorf("parse reviewer output (log=%s): %w", logPath, parseErr)
	}

	res.LogFile = logPath
	if res.DurationMS == 0 {
		res.DurationMS = elapsed.Milliseconds()
	}
	return res, nil
}

// reviewEnvelope mirrors the JSON envelope produced by `claude -p
// --output-format json` / `agy --output-format json -p=<prompt>`, plus direct
// ReviewResult fields for harnesses (codex -o) that emit the object itself.
type reviewEnvelope struct {
	Type             string          `json:"type"`
	Subtype          string          `json:"subtype"`
	IsError          bool            `json:"is_error"`
	DurationMS       int64           `json:"duration_ms"`
	NumTurns         int             `json:"num_turns"`
	TotalCostUSD     float64         `json:"total_cost_usd"`
	SessionID        string          `json:"session_id"`
	Result           string          `json:"result"`
	StructuredOutput json.RawMessage `json:"structured_output"`

	Verdict  string          `json:"verdict"`
	Summary  string          `json:"summary"`
	Comments []ReviewComment `json:"comments"`
}

// ParseReviewOutput parses raw reviewer output into a ReviewResult. It
// supports CLI JSON envelopes (extracting `structured_output` or JSON inside
// `result`) and a direct ReviewResult object, validating the verdict.
func ParseReviewOutput(raw []byte) (*ReviewResult, error) {
	trimmed := strings.TrimSpace(string(raw))
	idx := strings.Index(trimmed, "{")
	if idx < 0 {
		return nil, fmt.Errorf("no JSON object in reviewer output: %s", truncate(trimmed, 400))
	}

	var env reviewEnvelope
	if err := json.NewDecoder(strings.NewReader(trimmed[idx:])).Decode(&env); err != nil {
		return nil, fmt.Errorf("decode reviewer JSON: %w (raw: %s)", err, truncate(trimmed, 400))
	}

	// Case 1: envelope with structured_output populated.
	if len(env.StructuredOutput) > 0 && string(env.StructuredOutput) != "null" {
		var res ReviewResult
		if err := json.Unmarshal(env.StructuredOutput, &res); err != nil {
			return nil, fmt.Errorf("decode structured_output: %w", err)
		}
		if err := validateReviewResult(&res); err != nil {
			return nil, err
		}
		applyReviewEnvelopeMeta(&res, &env)
		return &res, nil
	}

	// Case 2: direct ReviewResult object at top level.
	if env.Verdict != "" {
		res := ReviewResult{Verdict: env.Verdict, Summary: env.Summary, Comments: env.Comments}
		if err := validateReviewResult(&res); err != nil {
			return nil, err
		}
		return &res, nil
	}

	// Case 3: error envelope without structured output.
	if env.IsError {
		return nil, fmt.Errorf("reviewer returned error envelope (subtype=%q, turns=%d): %s",
			env.Subtype, env.NumTurns, truncate(env.Result, 400))
	}

	// Case 4: envelope with JSON emitted inside `result` text.
	if rIdx := strings.Index(env.Result, "{"); rIdx >= 0 {
		var res ReviewResult
		if err := json.NewDecoder(strings.NewReader(env.Result[rIdx:])).Decode(&res); err == nil && validateReviewResult(&res) == nil {
			applyReviewEnvelopeMeta(&res, &env)
			return &res, nil
		}
	}

	return nil, fmt.Errorf("reviewer JSON missing valid verdict/structured_output (type=%q, subtype=%q, is_error=%v, result=%q)",
		env.Type, env.Subtype, env.IsError, truncate(env.Result, 200))
}

func validateReviewResult(res *ReviewResult) error {
	switch res.Verdict {
	case VerdictApprove, VerdictRequestChanges:
		return nil
	default:
		return fmt.Errorf("invalid review verdict %q (expected %q or %q)", res.Verdict, VerdictApprove, VerdictRequestChanges)
	}
}

func applyReviewEnvelopeMeta(res *ReviewResult, env *reviewEnvelope) {
	res.NumTurns = env.NumTurns
	res.CostUSD = env.TotalCostUSD
	res.SessionID = env.SessionID
	res.DurationMS = env.DurationMS
}
