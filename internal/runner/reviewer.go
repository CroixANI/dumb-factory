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

// ReviewerTimeout is the maximum wall-clock time a single review round may take.
const ReviewerTimeout = 15 * time.Minute

// ReadOnlyReviewerTools lists the file and git inspection tools passed to
// the Claude reviewer via --allowedTools.
const ReadOnlyReviewerTools = "Read,Glob,Grep,Bash(git diff *),Bash(git log *),Bash(git status *),Bash(git show *)"

// Supported reviewer providers (normalized names).
const (
	ReviewerProviderClaude      = ProviderClaude
	ReviewerProviderAntigravity = ProviderAntigravity
	ReviewerProviderCodex       = ProviderCodex
)

// Review verdicts accepted by ParseReviewOutput.
const (
	VerdictApprove        = "approve"
	VerdictRequestChanges = "request_changes"
)

// reviewJSONSchema is the structured output contract for every reviewer
// harness. It is strict-mode compatible (all properties required, no
// additional properties) so codex --output-schema accepts it as well.
const reviewJSONSchema = reviewSchemaStart + `{"type":"string"}` + reviewSchemaEnd

const reviewSchemaStart = `{"type":"object","additionalProperties":false,"properties":{"verdict":{"type":"string","enum":["approve","request_changes"]},"summary":{"type":"string"},"comments":{"type":"array","items":{"type":"object","additionalProperties":false,"properties":{"file":{"type":"string"},"line":{"type":"integer"},"severity":`
const reviewSchemaEnd = `,"comment":{"type":"string"}},"required":["file","line","severity","comment"]}}},"required":["verdict","summary","comments"]}`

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
	// BaseSHA pins the published base verified by the ACP host.
	BaseSHA    string          `json:"-"`
	Verdict    string          `json:"verdict"` // "approve" | "request_changes"
	Summary    string          `json:"summary"`
	Comments   []ReviewComment `json:"comments"`
	NumTurns   int             `json:"-"`
	CostUSD    float64         `json:"-"`
	SessionID  string          `json:"-"`
	DurationMS int64           `json:"-"`
	LogFile    string          `json:"-"`
	// Metrics holds presence-aware usage; nil fields were not reported.
	Metrics Metrics `json:"-"`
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
	// Effort, when non-empty, is forwarded as --effort or a Codex config override.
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
	// OnProgress, when set, receives bounded live progress updates decoded
	// from the harness stream. It must return quickly.
	OnProgress ProgressFunc

	execution harnessExecution
}

func (r *SubprocessReviewer) settings() config.AgentConfig {
	return config.AgentConfig{Provider: r.Provider, Binary: r.Binary}.ResolvedReviewer()
}

// EffectiveProvider returns the canonical provider, resolved as Review does.
func (r *SubprocessReviewer) EffectiveProvider() string {
	return r.settings().Provider
}

// buildInvocation prepares the command for the configured provider. For codex
// it creates a temporary directory containing the schema file; the caller must
// call inv.cleanup().
func (r *SubprocessReviewer) buildInvocation(workDir string) (*harnessInvocation, error) {
	settings := r.settings()
	provider := settings.Provider
	if !config.IsSupportedProvider(provider) {
		return nil, fmt.Errorf("unsupported reviewer provider %q (expected claude, antigravity/agy or codex)", provider)
	}
	inv := &harnessInvocation{provider: provider, binary: settings.Binary}

	switch provider {
	case ProviderClaude:
		inv.args = appendModelEffort([]string{
			"-p",
			"--output-format", "stream-json",
			"--verbose",
			"--json-schema", reviewJSONSchema,
			"--allowedTools", ReadOnlyReviewerTools,
			"--max-turns", "50",
		}, r.Model, r.Effort)
	case ProviderAntigravity:
		// Large reviews switch to stream-json input before execution.
		inv.args = appendModelEffort([]string{
			"--output-format", "stream-json",
			"--json-schema", reviewJSONSchema,
			"--mode", "plan",
			"--sandbox",
		}, r.Model, r.Effort)
	case ProviderCodex:
		dir, schemaPath, outPath, err := writeTempSchema(reviewJSONSchema)
		if err != nil {
			return nil, err
		}
		inv.tempDir = dir
		inv.outPath = outPath
		inv.args = codexExecArgs("read-only", schemaPath, outPath, workDir, r.Model, r.Effort)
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
	defer inv.cleanup()

	promptBytes := len(prompt)
	if inv.provider == ProviderAntigravity {
		if prompt, err = prepareAgyInput(inv, prompt); err != nil {
			return nil, err
		}
	}
	runCtx, cancel := context.WithTimeout(ctx, ReviewerTimeout)
	defer cancel()

	logger.Info("starting reviewer subprocess",
		"provider", inv.provider,
		"binary", inv.binary,
		"model", r.Model,
		"work_dir", workDir,
		"prompt_bytes", promptBytes,
		"agy_stream", inv.agyStream,
		"timeout", ReviewerTimeout.String(),
	)
	logger.Debug("reviewer subprocess arguments", "args", inv.args)

	run := runHarness(runCtx, inv, prompt, workDir, harnessOptions{
		role:           "reviewer",
		label:          r.RunLabel,
		logDir:         r.LogDir,
		suppressStderr: r.SuppressStderr,
		logger:         logger,
		progress:       r.OnProgress,
		execution:      r.execution,
	})

	res, parseErr := parseHarnessOutput(run, ParseReviewOutput)
	logPath := run.finish(parseErr)

	switch {
	case errors.Is(run.runErr, context.Canceled):
		return nil, fmt.Errorf("reviewer %s canceled (log=%s): %w", inv.binary, logPath, run.runErr)
	case errors.Is(run.runErr, context.DeadlineExceeded):
		return nil, fmt.Errorf("reviewer %s timed out after %s (log=%s): %w", inv.binary, ReviewerTimeout, logPath, run.runErr)
	}

	// Verified quota failures take precedence over generic exit and parse
	// errors so callers can pause the provider instead of retrying.
	if qe := detectQuota(inv.provider, "reviewer", run, time.Now()); qe != nil {
		qe.LogFile = logPath
		logger.Warn("reviewer quota reached", "provider", qe.Provider, "reason", qe.Reason,
			"reset_known", qe.ResetKnown(), "reset_at", qe.ResetAt, "log_file", logPath)
		return nil, qe
	}

	if run.runErr != nil {
		if run.notStarted {
			return nil, &NotStartedError{Err: fmt.Errorf("reviewer %s could not be started (log=%s): %w", inv.binary, logPath, run.runErr)}
		}
		snippet := truncate(strings.TrimSpace(string(run.stdout)), 400)
		return nil, fmt.Errorf("reviewer %s exited after %s (log=%s, stdout=%q): %w", inv.binary, run.elapsed.Round(time.Millisecond), logPath, snippet, run.runErr)
	}
	if parseErr != nil {
		return nil, fmt.Errorf("parse reviewer output (log=%s): %w", logPath, parseErr)
	}

	res.LogFile = logPath
	res.setMetrics(res.Metrics.orElse(run.streamMetrics))
	if res.DurationMS == 0 {
		res.DurationMS = run.elapsed.Milliseconds()
	}
	return res, nil
}

// Review comment severities. Every severity except SeveritySuggestion
// blocks approval (see .agents/skills/review-pr/SKILL.md); SeverityBlocker is
// accepted as a legacy alias.
const (
	SeverityBlocker    = "blocker"
	SeverityCritical   = "critical"
	SeverityMajor      = "major"
	SeverityMinor      = "minor"
	SeveritySuggestion = "suggestion"
)

// IsSuggestionSeverity reports whether a finding may accompany approval.
func IsSuggestionSeverity(severity string) bool {
	return strings.ToLower(strings.TrimSpace(severity)) == SeveritySuggestion
}

// ValidateVerdict checks that the verdict is recognized and agrees with its findings.
func (r *ReviewResult) ValidateVerdict() error {
	if r == nil {
		return errors.New("missing review result")
	}
	switch r.Verdict {
	case VerdictApprove:
		for i, c := range r.Comments {
			if !IsSuggestionSeverity(c.Severity) {
				return fmt.Errorf("contradictory review result: approval contains blocking %q finding at comments[%d] (%s:%d)", c.Severity, i, c.File, c.Line)
			}
		}
	case VerdictRequestChanges:
	default:
		return fmt.Errorf("invalid review verdict %q (expected %q or %q)", r.Verdict, VerdictApprove, VerdictRequestChanges)
	}
	return nil
}

// ParseReviewOutput parses raw reviewer output into a ReviewResult. It
// supports CLI JSON envelopes (extracting `structured_output` or JSON inside
// `result`) and a direct ReviewResult object. Error envelopes are rejected
// before any verdict is read; the verdict, a non-empty summary and a comments
// array of well-formed findings are required, and only suggestions may accompany approval.
func ParseReviewOutput(raw []byte) (*ReviewResult, error) {
	dec, err := decodeAgentOutput(raw, "reviewer", "verdict")
	if err != nil {
		return nil, err
	}
	res, err := validateReviewPayload(dec.payload)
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
func (r *ReviewResult) setMetrics(m Metrics) {
	r.Metrics = m
	r.NumTurns, r.CostUSD = legacyMetrics(m)
}

// validateReviewPayload checks presence, types and allowed values of review
// fields and builds the ReviewResult.
func validateReviewPayload(obj map[string]json.RawMessage) (*ReviewResult, error) {
	verdict, err := requireString(obj, "verdict")
	if err != nil {
		return nil, fmt.Errorf("invalid review result: %w", err)
	}
	res := &ReviewResult{Verdict: verdict}

	if res.Summary, err = requireString(obj, "summary"); err != nil {
		return nil, fmt.Errorf("invalid review result: %w", err)
	}
	if strings.TrimSpace(res.Summary) == "" {
		return nil, fmt.Errorf("invalid review result: field %q must not be empty", "summary")
	}

	rawComments, ok := obj["comments"]
	if !ok || isJSONNull(rawComments) {
		return nil, fmt.Errorf("invalid review result: missing required field %q (use [] when there are no findings)", "comments")
	}
	var items []map[string]json.RawMessage
	if err := json.Unmarshal(rawComments, &items); err != nil {
		return nil, fmt.Errorf("invalid review result: field %q must be an array of objects: %w", "comments", err)
	}
	res.Comments = make([]ReviewComment, 0, len(items))
	for i, item := range items {
		c, err := validateReviewComment(item)
		if err != nil {
			return nil, fmt.Errorf("invalid review result: comments[%d]: %w", i, err)
		}
		res.Comments = append(res.Comments, c)
	}
	if err := res.ValidateVerdict(); err != nil {
		return nil, err
	}
	return res, nil
}

// validateReviewComment checks one review finding object.
func validateReviewComment(item map[string]json.RawMessage) (ReviewComment, error) {
	var c ReviewComment
	if item == nil {
		return c, fmt.Errorf("must be an object")
	}
	var err error
	if c.File, err = requireString(item, "file"); err != nil {
		return c, err
	}
	rawLine, ok := item["line"]
	if !ok {
		return c, fmt.Errorf("missing required field %q", "line")
	}
	if err := json.Unmarshal(rawLine, &c.Line); err != nil || isJSONNull(rawLine) {
		return c, fmt.Errorf("field %q must be an integer", "line")
	}
	if c.Line < 0 {
		return c, fmt.Errorf("field %q must not be negative, got %d", "line", c.Line)
	}
	if c.Severity, err = requireString(item, "severity"); err != nil {
		return c, err
	}
	if strings.TrimSpace(c.Severity) == "" {
		return c, fmt.Errorf("field %q must not be empty", "severity")
	}
	if c.Comment, err = requireString(item, "comment"); err != nil {
		return c, err
	}
	if strings.TrimSpace(c.Comment) == "" {
		return c, fmt.Errorf("field %q must not be empty", "comment")
	}
	return c, nil
}
