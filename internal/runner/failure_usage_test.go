package runner

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	reportedUsage     = `"duration_ms":1234,"num_turns":4,"total_cost_usd":0.5,"usage":{"input_tokens":30,"cache_read_input_tokens":70,"output_tokens":9},`
	acceptablePayload = `{"status":"success","prUrl":null,"summary":"s","verdict":"approve","comments":[]}`
	rejectedPayload   = `{"status":"maybe","prUrl":null,"summary":"s","verdict":"maybe","comments":[]}`
	editPayload       = `{"status":"success","prUrl":null,"branch":"feat/x","summary":"s","files":["a.go"]}`
	subagentProgress  = `{"type":"assistant","parent_tool_use_id":"tool1","message":{"id":"m2","content":[{"type":"text","text":"later"}]}}`
)

type failedAgentRun struct {
	role, mode, output string
	ctx                context.Context
	progress           ProgressFunc
	limits             LimitsFunc
	commit             func(context.Context, []string, string) error
}

type failedAgentResult struct {
	metrics    Metrics
	durationMS int64
	logFile    string
	accepted   bool
}

func (f failedAgentRun) run(t *testing.T) (*failedAgentResult, error) {
	t.Helper()
	dir := t.TempDir()
	binary := writeFakeBinary(t, dir, "claude", f.mode, f.output)
	logs := filepath.Join(dir, "logs")
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	if f.role == "coder" {
		c := &SubprocessCoder{Binary: binary, LogDir: logs, Logger: logger, SuppressStderr: true, OnProgress: f.progress, OnLimits: f.limits}
		if f.commit != nil {
			c.BeginEdits = func(context.Context, string) (string, func(context.Context, []string, string) error, error) {
				return "feat/x", f.commit, nil
			}
		}
		res, err := c.Run(f.ctx, "p", dir)
		if res == nil {
			return nil, err
		}
		return &failedAgentResult{res.Metrics, res.DurationMS, res.LogFile, res.Status != "" || res.Summary != "" || res.Files != nil}, err
	}
	r := &SubprocessReviewer{Binary: binary, LogDir: logs, Logger: logger, SuppressStderr: true, OnProgress: f.progress, OnLimits: f.limits}
	res, err := r.Review(f.ctx, "p", dir)
	if res == nil {
		return nil, err
	}
	return &failedAgentResult{res.Metrics, res.DurationMS, res.LogFile, res.Verdict != "" || res.Summary != "" || res.ValidateVerdict() == nil}, err
}

func stopAfterProgress(cause error) (context.Context, ProgressFunc) {
	stop := harnessStopContext{Context: context.Background(), done: make(chan struct{}), cause: cause}
	var once sync.Once
	return stop, func(Progress) { once.Do(func() { close(stop.done) }) }
}

func TestFailedAgentRunsKeepReportedUsage(t *testing.T) {
	reset := time.Now().Add(2 * time.Hour).Unix()
	rejected := fmt.Sprintf(`{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","resetsAt":%d}}`, reset)
	limit := `{"type":"result","subtype":"success","is_error":true,"session_id":"s1",` + reportedUsage + `"result":"You've hit your 5-hour limit"}`
	reported := claudeResult(reportedUsage, acceptablePayload)
	failCommit := func(context.Context, []string, string) error { return errors.New("disk full") }
	for _, role := range []string{"coder", "reviewer"} {
		for _, tc := range []struct {
			name, mode string
			lines      []string
			cause      error
			commit     func(context.Context, []string, string) error
			wantErr    string
			reported   bool
		}{
			{name: "quota", mode: "claude-stream-failed", lines: []string{rejected, limit}, wantErr: "quota", reported: true},
			{name: "parse error", mode: "claude-stream", lines: []string{claudeResult(reportedUsage, rejectedPayload)}, wantErr: "parse " + role + " output", reported: true},
			{name: "legacy parse error", mode: "claude-stream", lines: []string{`{"is_error":false,` + reportedUsage + `"structured_output":` + rejectedPayload + `}`}, wantErr: "parse " + role + " output", reported: true},
			{name: "non-zero exit", mode: "claude-stream-failed", lines: []string{reported}, wantErr: "exited after", reported: true},
			{name: "timeout", mode: "claude-stream-hang", lines: []string{reported, subagentProgress}, cause: context.DeadlineExceeded, wantErr: "timed out", reported: true},
			{name: "cancel", mode: "claude-stream-hang", lines: []string{reported, subagentProgress}, cause: context.Canceled, wantErr: "canceled", reported: true},
			{name: "failed commit", mode: "claude-stream", lines: []string{claudeResult(reportedUsage, editPayload)}, commit: failCommit, wantErr: "commit coder edits", reported: true},
			{name: "nothing reported", mode: "claude-stream-failed", lines: []string{`{"type":"system","subtype":"init","session_id":"s1"}`}, wantErr: "exited after"},
		} {
			if tc.commit != nil && role != "coder" {
				continue
			}
			t.Run(role+"/"+tc.name, func(t *testing.T) {
				f := failedAgentRun{role: role, mode: tc.mode, output: strings.Join(tc.lines, "\n") + "\n", ctx: context.Background(), commit: tc.commit}
				if tc.cause != nil {
					f.ctx, f.progress = stopAfterProgress(tc.cause)
				}
				res, err := f.run(t)
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) || tc.cause != nil && !errors.Is(err, tc.cause) {
					t.Fatalf("error = %v, want %q", err, tc.wantErr)
				}
				if _, quota := AsQuotaError(err); quota != (tc.name == "quota") {
					t.Fatalf("quota = %v, error = %v", quota, err)
				}
				if res == nil {
					t.Fatal("a failed run dropped its measurements")
				}
				if res.accepted {
					t.Fatalf("a failed run returned agent output: %+v", res)
				}
				if _, statErr := os.Stat(res.logFile); res.logFile == "" || statErr != nil {
					t.Fatalf("log file %q: %v", res.logFile, statErr)
				}
				m := res.metrics
				if !tc.reported {
					checkTokens(t, tc.name, m, tokenWant{})
					if m.NumTurns != nil || m.CostUSD != nil {
						t.Fatalf("unreported metrics = %+v, want unknown", m)
					}
					return
				}
				checkTokens(t, tc.name, m, tokenWant{input: tokens(100), output: tokens(9), cacheRead: tokens(70)})
				if !equalPtr(m.NumTurns, ptr(4)) || !equalPtr(m.CostUSD, ptr(0.5)) || res.durationMS != 1234 {
					t.Fatalf("metrics = %+v, duration = %d", m, res.durationMS)
				}
			})
		}
	}
}

func TestAgentThatNeverStartedReturnsNoMeasurements(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing")
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	for _, role := range []string{"coder", "reviewer"} {
		t.Run(role, func(t *testing.T) {
			var measured bool
			var err error
			if role == "coder" {
				var res *CoderResult
				c := &SubprocessCoder{Provider: ProviderClaude, Binary: missing, Logger: logger, SuppressStderr: true}
				res, err = c.Run(context.Background(), "p", t.TempDir())
				measured = res != nil
			} else {
				var res *ReviewResult
				r := &SubprocessReviewer{Provider: ProviderClaude, Binary: missing, Logger: logger, SuppressStderr: true}
				res, err = r.Review(context.Background(), "p", t.TempDir())
				measured = res != nil
			}
			if !IsNotStarted(err) || measured {
				t.Fatalf("measured = %v, error = %v", measured, err)
			}
		})
	}
}
