package runner

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

//go:embed testdata/agy-quota.stderr
var agyQuotaStderr string

//go:embed testdata/agy-quota.jsonl
var agyQuotaStdout string

func runAgyFailure(t *testing.T, role, stdout, stderr string, code int) error {
	t.Helper()
	dir := t.TempDir()
	binary := writeFakeBinary(t, dir, "agy", "agy-failure", stdout, stderr, fmt.Sprint(code))
	logs := filepath.Join(dir, "logs")
	var err error
	if role == "coder" {
		_, err = (&SubprocessCoder{Provider: "agy", Binary: binary, LogDir: logs, SuppressStderr: true}).Run(context.Background(), "prompt", dir)
	} else {
		_, err = (&SubprocessReviewer{Provider: "agy", Binary: binary, LogDir: logs, SuppressStderr: true}).Review(context.Background(), "prompt", dir)
	}
	return err
}

func TestHeadlessAgyQuotaFailure(t *testing.T) {
	const observed = "Resets in 38m11s."
	for _, tc := range []struct {
		name, stdout, stderr string
		wait                 time.Duration
	}{
		{"observed output", agyQuotaStdout, agyQuotaStderr, 38*time.Minute + 11*time.Second},
		{"no stdout", "", agyQuotaStderr, 38*time.Minute + 11*time.Second},
		{"noise beyond the capture limit", agyQuotaStdout, strings.Repeat("diagnostic\n", 3*harnessDiagnosticLimit/10) + agyQuotaStderr, 38*time.Minute + 11*time.Second},
		{"hours", agyQuotaStdout, strings.ReplaceAll(agyQuotaStderr, observed, "Resets in 101h2m3s."), 101*time.Hour + 2*time.Minute + 3*time.Second},
		{"missing reset", agyQuotaStdout, strings.ReplaceAll(agyQuotaStderr, observed, ""), 0},
		{"unreadable reset", agyQuotaStdout, strings.ReplaceAll(agyQuotaStderr, observed, "Resets in 4d3h."), 0},
		{"reset beyond the horizon", agyQuotaStdout, strings.ReplaceAll(agyQuotaStderr, observed, "Resets in 9000h."), 0},
		{"overflowing reset", agyQuotaStdout, strings.ReplaceAll(agyQuotaStderr, observed, "Resets in 99999999999999h."), 0},
	} {
		for _, role := range []string{"coder", "reviewer"} {
			t.Run(tc.name+"/"+role, func(t *testing.T) {
				before := time.Now()
				err := runAgyFailure(t, role, tc.stdout, tc.stderr, 3)
				after := time.Now()
				qe, ok := AsQuotaError(err)
				if !ok {
					t.Fatalf("err = %v, want QuotaError", err)
				}
				if qe.Provider != ProviderAntigravity || qe.Role != role || qe.Reason != QuotaReasonUsageLimit || qe.LogFile == "" || qe.Unreaped {
					t.Fatalf("quota error = %+v", qe)
				}
				if strings.Contains(err.Error(), "Individual quota") {
					t.Fatalf("error leaks raw output: %v", err)
				}
				if tc.wait == 0 {
					if qe.ResetKnown() {
						t.Fatalf("ResetAt = %v, want unknown", qe.ResetAt)
					}
					return
				}
				if qe.ResetAt.Before(before.Add(tc.wait)) || qe.ResetAt.After(after.Add(tc.wait)) {
					t.Fatalf("ResetAt = %v, want %s after the run", qe.ResetAt, tc.wait)
				}
			})
		}
	}
}

func TestHeadlessAgyOrdinaryFailures(t *testing.T) {
	quoted := `{"event":"message","text":"RESOURCE_EXHAUSTED (code 429)"}` + "\n" + agyQuotaStderr
	for _, tc := range []struct {
		name, stdout, stderr string
		code                 int
	}{
		{"another code", agyQuotaStdout, strings.Replace(agyQuotaStderr, `"error_code":429`, `"error_code":503`, 1), 3},
		{"another status", agyQuotaStdout, strings.Replace(agyQuotaStderr, `"status":"RESOURCE_EXHAUSTED"`, `"status":"UNAVAILABLE"`, 1), 3},
		{"malformed error line", agyQuotaStdout, strings.Replace(agyQuotaStderr, `"retryable":true}`, ``, 1), 3},
		{"message without an error line", agyQuotaStdout, strings.SplitN(agyQuotaStderr, "\n", 2)[0], 3},
		{"model text on stdout", quoted, "error: tool failed\n", 1},
		{"error line quoted within a line", "", "error: tool printed " + strings.SplitN(agyQuotaStderr, "\n", 2)[1], 1},
		{"error line followed by another failure", "", agyQuotaStderr + "error: tool failed\n", 1},
		{"zero exit with a failed result", agyQuotaStdout, agyQuotaStderr, 0},
	} {
		for _, role := range []string{"coder", "reviewer"} {
			t.Run(tc.name+"/"+role, func(t *testing.T) {
				err := runAgyFailure(t, role, tc.stdout, tc.stderr, tc.code)
				if err == nil {
					t.Fatal("expected an ordinary failure")
				}
				if qe, ok := AsQuotaError(err); ok {
					t.Fatalf("unexpected quota error: %+v", qe)
				}
			})
		}
	}
}

func TestHeadlessAgySuccessQuotingTheErrorLine(t *testing.T) {
	const result = `{"event":"result","result":{"status":"SUCCESS","structured_output":{"verdict":"approve","summary":"AGY_ERROR: RESOURCE_EXHAUSTED 429. Resets in 38m11s.","comments":[]}}}`
	if err := runAgyFailure(t, "reviewer", result, agyQuotaStderr, 0); err != nil {
		t.Fatal(err)
	}
}

func TestDetectAgyQuotaRequiresAnExitedProcess(t *testing.T) {
	run := &harnessRun{stderr: []byte(agyQuotaStderr)}
	for _, runErr := range []error{nil, errors.New("copy stdin")} {
		run.runErr = runErr
		if qe := detectQuota(ProviderAntigravity, "coder", run, time.Now()); qe != nil {
			t.Fatalf("runErr %v: unexpected quota error %+v", runErr, qe)
		}
	}
}
