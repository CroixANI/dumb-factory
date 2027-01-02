package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"dumb-factory/internal/config"
)

const ReviewerTimeout = 15 * time.Minute

const ReadOnlyReviewerTools = "Read,Glob,Grep,Bash(git diff *),Bash(git log *),Bash(git status *),Bash(git show *)"

const (
	ReviewerProviderClaude      = ProviderClaude
	ReviewerProviderAntigravity = ProviderAntigravity
	ReviewerProviderCodex       = ProviderCodex
)

const (
	VerdictApprove        = "approve"
	VerdictRequestChanges = "request_changes"
)

type ReviewComment struct {
	File     string `json:"file"`
	Line     int    `json:"line"`
	Severity string `json:"severity"`
	Comment  string `json:"comment"`
}

type ReviewResult struct {
	BaseSHA        string          `json:"-"`
	BaseMayAdvance bool            `json:"-"`
	Verdict        string          `json:"verdict"`
	Summary        string          `json:"summary"`
	Comments       []ReviewComment `json:"comments"`
	NumTurns       int             `json:"-"`
	CostUSD        float64         `json:"-"`
	SessionID      string          `json:"-"`
	DurationMS     int64           `json:"-"`
	LogFile        string          `json:"-"`
	Metrics        Metrics         `json:"-"`
}

func (r *ReviewResult) PinnedBase() string {
	if r.BaseMayAdvance {
		return ""
	}
	return r.BaseSHA
}

type Reviewer interface {
	Review(ctx context.Context, prompt, workDir string) (*ReviewResult, error)
}

type SubprocessReviewer struct {
	Provider       string
	Binary         string
	Model          string
	Effort         string
	LogDir         string
	RunLabel       string
	Logger         *slog.Logger
	SuppressStderr bool
	OnProgress     ProgressFunc
	OnLimits       LimitsFunc

	execution harnessExecution
}

func (r *SubprocessReviewer) settings() config.AgentConfig {
	return config.AgentConfig{Provider: r.Provider, Binary: r.Binary}.ResolvedReviewer()
}

func (r *SubprocessReviewer) EffectiveProvider() string {
	return r.settings().Provider
}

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
			"--disallowedTools", deniedSchedulingTools,
			"--max-turns", "50",
			"--settings", claudeSessionSettings,
		}, r.Model, r.Effort)
	case ProviderAntigravity:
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

func (r *SubprocessReviewer) Review(ctx context.Context, prompt, workDir string) (*ReviewResult, error) {
	logger := r.Logger
	if logger == nil {
		logger = slog.Default()
	}

	if err := admitSubprocess(ctx, logger, "reviewer", r.EffectiveProvider()); err != nil {
		return nil, err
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
	if err := admitSubprocess(ctx, logger, "reviewer", inv.provider); err != nil {
		return nil, err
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
		onLimits:       r.OnLimits,
		execution:      r.execution,
	})

	res, parseErr := parseHarnessOutput(run, ParseReviewOutput)
	parseErr = classifyReviewStreamError(parseErr)
	logPath := run.finish(parseErr)
	failed := func(err error) (*ReviewResult, error) {
		return failedReviewResult(run, logPath), err
	}

	switch {
	case errors.Is(run.runErr, context.Canceled):
		return failed(fmt.Errorf("reviewer %s canceled (log=%s): %w", inv.binary, logPath, run.runErr))
	case errors.Is(run.runErr, context.DeadlineExceeded):
		return failed(fmt.Errorf("reviewer %s timed out after %s (log=%s): %w", inv.binary, ReviewerTimeout, logPath, run.runErr))
	}

	if qe := detectQuota(inv.provider, "reviewer", run, time.Now()); qe != nil {
		qe.LogFile = logPath
		logger.Warn("reviewer quota reached", "provider", qe.Provider, "reason", qe.Reason,
			"reset_known", qe.ResetKnown(), "reset_at", qe.ResetAt, "log_file", logPath)
		return failed(qe)
	}

	if run.runErr != nil {
		if run.notStarted {
			return nil, &NotStartedError{Err: fmt.Errorf("reviewer %s could not be started (log=%s): %w", inv.binary, logPath, run.runErr)}
		}
		snippet := truncate(strings.TrimSpace(string(run.stdout)), 400)
		return failed(fmt.Errorf("reviewer %s exited after %s (log=%s, stdout=%q): %w", inv.binary, run.elapsed.Round(time.Millisecond), logPath, snippet, run.runErr))
	}
	if parseErr != nil {
		return failed(fmt.Errorf("parse reviewer output (log=%s): %w", logPath, parseErr))
	}

	res.LogFile = logPath
	metrics, durationMS := run.measurements(res.Metrics, res.DurationMS)
	res.setMetrics(metrics)
	res.DurationMS = durationMS
	return res, nil
}

func failedReviewResult(run *harnessRun, logPath string) *ReviewResult {
	if run.notStarted {
		return nil
	}
	metrics, durationMS := run.reportedMeasurements()
	res := &ReviewResult{LogFile: logPath, DurationMS: durationMS}
	res.setMetrics(metrics)
	return res
}

const (
	SeverityBlocker    = "blocker"
	SeverityCritical   = "critical"
	SeverityMajor      = "major"
	SeverityMinor      = "minor"
	SeveritySuggestion = "suggestion"
)

const (
	severityNit             = "nit"
	maxRejectedValueLogSize = 120
)

func CanonicalSeverity(severity string) string {
	severity = strings.ToLower(strings.TrimSpace(severity))
	if severity == severityNit {
		return SeveritySuggestion
	}
	return severity
}

func IsSuggestionSeverity(severity string) bool {
	return CanonicalSeverity(severity) == SeveritySuggestion
}

func (r *ReviewResult) ValidateVerdict() error {
	if err := r.checkVerdict(); err != nil {
		return &RejectedAnswerError{Err: err}
	}
	return nil
}

func (r *ReviewResult) checkVerdict() error {
	if r == nil {
		return errors.New("missing review result")
	}
	switch r.Verdict {
	case VerdictApprove:
		for i, c := range r.Comments {
			if !IsSuggestionSeverity(c.Severity) {
				return fmt.Errorf("contradictory review result: approval contains blocking %q finding at comments[%d] (%q, line %d)",
					truncate(c.Severity, maxRejectedValueLogSize), i, truncate(c.File, maxRejectedValueLogSize), c.Line)
			}
		}
	case VerdictRequestChanges:
	default:
		return fmt.Errorf("invalid review verdict %q (expected %q or %q)",
			truncate(r.Verdict, maxRejectedValueLogSize), VerdictApprove, VerdictRequestChanges)
	}
	return nil
}

func ParseReviewOutput(raw []byte) (*ReviewResult, error) {
	res, err := parseReviewAnswer(raw)
	var reported reportedFailureError
	if err == nil || errors.As(err, &reported) || len(bytes.TrimSpace(raw)) == 0 {
		return res, err
	}
	return nil, &RejectedAnswerError{Err: err}
}

func classifyReviewStreamError(err error) error {
	if errors.Is(err, errNoStructuredOutput) {
		return &RejectedAnswerError{Err: err}
	}
	return err
}

func parseReviewAnswer(raw []byte) (*ReviewResult, error) {
	dec, err := decodeAgentOutput(raw, "reviewer", "verdict", false)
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

func (r *ReviewResult) setMetrics(m Metrics) {
	r.Metrics = m
	r.NumTurns, r.CostUSD = legacyMetrics(m)
}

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
	if err := res.checkVerdict(); err != nil {
		return nil, err
	}
	return res, nil
}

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
	if IsSuggestionSeverity(c.Severity) {
		c.Severity = SeveritySuggestion
	}
	if c.Comment, err = requireString(item, "comment"); err != nil {
		return c, err
	}
	if strings.TrimSpace(c.Comment) == "" {
		return c, fmt.Errorf("field %q must not be empty", "comment")
	}
	return c, nil
}
