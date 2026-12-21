package runner

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// redactedClaudeLimitEnvelope is a redacted Claude terminal result observed
// when the 5-hour limit was exhausted: subtype "success" with is_error=true.
const redactedClaudeLimitEnvelope = `{"type":"result","subtype":"success","is_error":true,"duration_ms":512,"duration_api_ms":0,"num_turns":1,"result":"You've hit your 5-hour limit · resets 12:20am (Europe/Warsaw)","stop_reason":"stop_sequence","session_id":"00000000-0000-0000-0000-000000000000","total_cost_usd":0,"usage":{"input_tokens":0,"cache_creation_input_tokens":0,"cache_read_input_tokens":0,"output_tokens":0,"server_tool_use":{"web_search_requests":0},"service_tier":"standard"},"permission_denials":[],"uuid":"REDACTED"}`

func mustLoc(t *testing.T, name string) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation(name)
	if err != nil {
		t.Fatalf("load %s: %v", name, err)
	}
	return loc
}

func claudeRun(payload string, sig quotaSignal) *harnessRun {
	return &harnessRun{output: []byte(payload), quota: sig}
}

func TestDetectQuotaClaudeSuccessSubtypeAfterMidnight(t *testing.T) {
	warsaw := mustLoc(t, "Europe/Warsaw")
	now := time.Date(2026, time.December, 16, 21, 37, 0, 0, warsaw)
	qe := detectQuota(ProviderClaude, "coder", claudeRun(redactedClaudeLimitEnvelope, quotaSignal{}), now)
	if qe == nil {
		t.Fatal("expected a quota error for an is_error envelope with success subtype")
	}
	want := time.Date(2026, time.December, 17, 0, 20, 0, 0, warsaw)
	if !qe.ResetAt.Equal(want) {
		t.Fatalf("ResetAt = %v, want %v", qe.ResetAt, want)
	}
	if qe.Provider != ProviderClaude || qe.Role != "coder" || qe.Reason != QuotaReasonUsageLimit || !qe.ObservedAt.Equal(now) {
		t.Fatalf("unexpected quota error: %+v", qe)
	}
	if strings.Contains(qe.Error(), "hit your") {
		t.Fatalf("error leaks raw output: %s", qe.Error())
	}
	if !strings.Contains(qe.Error(), "2026-12-16T23:20:00Z") {
		t.Fatalf("error should report the UTC reset: %s", qe.Error())
	}
}

func TestDetectQuotaLegacyJSONOutput(t *testing.T) {
	now := time.Date(2026, time.December, 16, 10, 0, 0, 0, time.UTC)
	reset := now.Add(3 * time.Hour)
	payload := fmt.Sprintf("{\"type\":\"result\",\"subtype\":\"success\",\"is_error\":true,\"result\":\"Claude AI usage limit reached|%d\"}\n", reset.Unix())
	qe := detectQuota(ProviderClaude, "reviewer", claudeRun(payload, quotaSignal{}), now)
	if qe == nil || !qe.ResetAt.Equal(reset) {
		t.Fatalf("expected epoch reset %v, got %+v", reset, qe)
	}
}

func TestDetectQuotaPrefersMachineReadableReset(t *testing.T) {
	warsaw := mustLoc(t, "Europe/Warsaw")
	now := time.Date(2026, time.December, 16, 21, 37, 0, 0, warsaw)
	machine := now.Add(90 * time.Minute)
	qe := detectQuota(ProviderClaude, "coder", claudeRun(redactedClaudeLimitEnvelope, quotaSignal{rejected: true, resetAt: machine}), now)
	if qe == nil || !qe.ResetAt.Equal(machine) {
		t.Fatalf("expected machine reset %v, got %+v", machine, qe)
	}

	// A stale machine-readable reset falls back to the message.
	stale := quotaSignal{rejected: true, resetAt: now.Add(-time.Hour)}
	qe = detectQuota(ProviderClaude, "coder", claudeRun(redactedClaudeLimitEnvelope, stale), now)
	if want := time.Date(2026, time.December, 17, 0, 20, 0, 0, warsaw); qe == nil || !qe.ResetAt.Equal(want) {
		t.Fatalf("expected message reset %v, got %+v", want, qe)
	}

	// A rejected rate limit event confirms an error envelope with unfamiliar text.
	payload := `{"type":"result","subtype":"success","is_error":true,"result":"Request rejected"}`
	qe = detectQuota(ProviderClaude, "coder", claudeRun(payload, quotaSignal{rejected: true, resetAt: machine}), now)
	if qe == nil || !qe.ResetAt.Equal(machine) {
		t.Fatalf("expected rejected event to confirm the failure, got %+v", qe)
	}
}

func TestDetectQuotaFalsePositives(t *testing.T) {
	now := time.Date(2026, time.December, 16, 12, 0, 0, 0, time.UTC)
	rejected := quotaSignal{rejected: true, resetAt: now.Add(time.Hour)}
	cases := []struct {
		name     string
		provider string
		payload  string
		sig      quotaSignal
	}{
		{"successful output quoting the limit", ProviderClaude,
			`{"type":"result","subtype":"success","is_error":false,"result":"You've hit your 5-hour limit · resets 12:20am (Europe/Warsaw)","structured_output":{"status":"success","prUrl":null,"summary":"done"}}`, quotaSignal{}},
		{"successful output with rejected event", ProviderClaude,
			`{"type":"result","subtype":"success","is_error":false,"result":"done"}`, rejected},
		{"github api throttling", ProviderClaude,
			`{"type":"result","subtype":"error_during_execution","is_error":true,"result":"API rate limit exceeded for user ID 1. gh: HTTP 403"}`, quotaSignal{}},
		{"quoted limit message inside error text", ProviderClaude,
			`{"type":"result","subtype":"success","is_error":true,"result":"The tests print \"You've hit your 5-hour limit\" when mocked"}`, quotaSignal{}},
		{"generic api rate limit reached", ProviderClaude,
			`{"type":"result","subtype":"success","is_error":true,"result":"API rate limit reached"}`, quotaSignal{}},
		{"max turns", ProviderClaude,
			`{"type":"result","subtype":"error_max_turns","is_error":true,"num_turns":200}`, quotaSignal{}},
		{"non-result record", ProviderClaude,
			`{"type":"assistant","is_error":true,"result":"You've hit your limit · resets 3pm (UTC)"}`, quotaSignal{}},
		{"no json", ProviderClaude, `You've hit your limit · resets 3pm (UTC)`, quotaSignal{}},
		{"codex without fixtures", ProviderCodex,
			`{"type":"result","is_error":true,"result":"You've hit your usage limit · resets 3pm (UTC)"}`, rejected},
		{"antigravity without fixtures", ProviderAntigravity,
			`{"type":"result","is_error":true,"result":"You've hit your limit · resets 3pm (UTC)"}`, rejected},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if qe := detectQuota(tc.provider, "coder", claudeRun(tc.payload, tc.sig), now); qe != nil {
				t.Fatalf("unexpected quota error: %+v", qe)
			}
		})
	}

	run := claudeRun(redactedClaudeLimitEnvelope, quotaSignal{})
	run.outputErr = errOutputTooLarge
	if qe := detectQuota(ProviderClaude, "coder", run, now); qe != nil {
		t.Fatalf("unreadable output must not be classified: %+v", qe)
	}
}

func TestParseClaudeLimitMessage(t *testing.T) {
	warsaw := mustLoc(t, "Europe/Warsaw")
	ny := mustLoc(t, "America/New_York")
	at := func(loc *time.Location, y int, mo time.Month, d, h, mi int) time.Time {
		return time.Date(y, mo, d, h, mi, 0, 0, loc)
	}
	cases := []struct {
		name    string
		text    string
		now     time.Time
		want    time.Time // zero = unknown reset
		matched bool
	}{
		{"later same day", "You've hit your 5-hour limit · resets 11pm (Europe/Warsaw)",
			at(warsaw, 2026, 12, 16, 21, 37), at(warsaw, 2026, 12, 16, 23, 0), true},
		{"across midnight", "You've hit your 5-hour limit · resets 12:20am (Europe/Warsaw)",
			at(warsaw, 2026, 12, 16, 21, 37), at(warsaw, 2026, 12, 17, 0, 20), true},
		{"noon", "You’ve hit your limit · resets 12pm (America/New_York)",
			at(ny, 2026, 12, 16, 9, 0), at(ny, 2026, 12, 16, 12, 0), true},
		{"24-hour clock", "Session limit reached ∙ resets 15:05 (UTC)",
			at(time.UTC, 2026, 12, 16, 9, 0), at(time.UTC, 2026, 12, 16, 15, 5), true},
		{"passed earlier today", "You've hit your limit · resets 8am (UTC)",
			at(time.UTC, 2026, 12, 16, 9, 0), at(time.UTC, 2026, 12, 17, 8, 0), true},
		{"reset minute skew is not a day-long delay", "You've hit your limit · resets 12:20am (Europe/Warsaw)",
			at(warsaw, 2026, 12, 17, 0, 22), at(warsaw, 2026, 12, 17, 0, 23), true},
		{"reset just before midnight is reached", "You've hit your limit · resets 11:59pm (Europe/Warsaw)",
			at(warsaw, 2026, 12, 17, 0, 2), at(warsaw, 2026, 12, 17, 0, 3), true},
		{"reset exactly now settles", "You've hit your limit · resets 12:20am (Europe/Warsaw)",
			at(warsaw, 2026, 12, 17, 0, 20), at(warsaw, 2026, 12, 17, 0, 21), true},
		{"evening on spring forward day", "You've hit your limit · resets 2:30am (Europe/Warsaw)",
			at(warsaw, 2026, 3, 29, 22, 0), at(warsaw, 2026, 3, 30, 2, 30), true},
		{"evening on fall back day", "You've hit your limit · resets 2:30am (Europe/Warsaw)",
			at(warsaw, 2026, 10, 25, 22, 0), at(warsaw, 2026, 10, 26, 2, 30), true},
		{"day after spring forward with midnight skew", "You've hit your limit · resets 2:30am (Europe/Warsaw)",
			at(warsaw, 2026, 3, 30, 1, 0), at(warsaw, 2026, 3, 30, 2, 30), true},
		{"dated reset just before new year", "Weekly limit reached ∙ resets Dec 31, 11:59pm (UTC)",
			at(time.UTC, 2027, 1, 1, 0, 2), at(time.UTC, 2027, 1, 1, 0, 3), true},
		{"spring forward day", "You've hit your limit · resets 3am (Europe/Warsaw)",
			at(warsaw, 2026, 3, 28, 23, 0), at(warsaw, 2026, 3, 29, 3, 0), true},
		{"nonexistent DST time", "You've hit your limit · resets 2:30am (Europe/Warsaw)",
			at(warsaw, 2026, 3, 28, 23, 0), time.Time{}, true},
		{"ambiguous DST time", "You've hit your limit · resets 2:30am (Europe/Warsaw)",
			at(warsaw, 2026, 10, 24, 23, 0), time.Time{}, true},
		{"ambiguous DST time in New York", "You've hit your limit · resets 1:30am (America/New_York)",
			at(ny, 2026, 10, 31, 23, 0), time.Time{}, true},
		{"weekly with date", "Weekly limit reached ∙ resets Dec 20, 3pm (Europe/Warsaw)",
			at(warsaw, 2026, 12, 16, 21, 37), at(warsaw, 2026, 12, 20, 15, 0), true},
		{"date across new year", "You've hit your weekly limit · resets Jan 2 at 9:30 AM (UTC)",
			at(time.UTC, 2026, 12, 30, 12, 0), at(time.UTC, 2027, 1, 2, 9, 30), true},
		{"stale date", "Weekly limit reached ∙ resets Dec 1, 3pm (UTC)",
			at(time.UTC, 2026, 12, 16, 12, 0), time.Time{}, true},
		{"implausibly far date", "Weekly limit reached ∙ resets Feb 1, 3pm (UTC)",
			at(time.UTC, 2026, 12, 16, 12, 0), time.Time{}, true},
		{"invalid date", "Weekly limit reached ∙ resets Feb 30, 3pm (UTC)",
			at(time.UTC, 2026, 2, 27, 12, 0), time.Time{}, true},
		{"invalid zone", "You've hit your limit · resets 3pm (Mars/Olympus)",
			at(time.UTC, 2026, 12, 16, 12, 0), time.Time{}, true},
		{"local zone name", "You've hit your limit · resets 3pm (Local)",
			at(time.UTC, 2026, 12, 16, 12, 0), time.Time{}, true},
		{"missing zone", "You've hit your limit · resets 3pm",
			at(time.UTC, 2026, 12, 16, 12, 0), time.Time{}, true},
		{"invalid hour", "You've hit your limit · resets 13pm (UTC)",
			at(time.UTC, 2026, 12, 16, 12, 0), time.Time{}, true},
		{"hour without marker", "You've hit your limit · resets 3 (UTC)",
			at(time.UTC, 2026, 12, 16, 12, 0), time.Time{}, true},
		{"no reset clause", "You've hit your limit",
			at(time.UTC, 2026, 12, 16, 12, 0), time.Time{}, true},
		{"garbage after limit", "You've hit your limit · resets soon-ish (UTC)",
			at(time.UTC, 2026, 12, 16, 12, 0), time.Time{}, true},
		{"epoch in the future", "Claude AI usage limit reached|1797440400",
			time.Unix(1797440400, 0).Add(-2 * time.Hour), time.Unix(1797440400, 0), true},
		{"stale epoch", "Claude AI usage limit reached|1797440400",
			time.Unix(1797440400, 0).Add(time.Hour), time.Time{}, true},
		{"epoch too far ahead", "Claude AI usage limit reached|1797440400",
			time.Unix(1797440400, 0).Add(-30 * 24 * time.Hour), time.Time{}, true},
		{"unrelated text", "Rate limited by GitHub, resets 3pm (UTC)",
			at(time.UTC, 2026, 12, 16, 12, 0), time.Time{}, false},
		{"limit not at start", "Note: You've hit your limit · resets 3pm (UTC)",
			at(time.UTC, 2026, 12, 16, 12, 0), time.Time{}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, matched := parseClaudeLimitMessage(tc.text, tc.now)
			if matched != tc.matched {
				t.Fatalf("matched = %v, want %v", matched, tc.matched)
			}
			if !got.Equal(tc.want) {
				t.Fatalf("reset = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestDecodeClaudeRateLimit(t *testing.T) {
	sig, ok := decodeClaudeRateLimit([]byte(`{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","resetsAt":1797440400,"rateLimitType":"five_hour"}}`))
	if !ok || !sig.rejected || !sig.resetAt.Equal(time.Unix(1797440400, 0)) {
		t.Fatalf("unexpected signal: %+v ok=%v", sig, ok)
	}
	for _, line := range []string{
		`{"type":"rate_limit_event","rate_limit_info":{"status":"allowed_warning","resetsAt":1797440400}}`,
		`{"type":"rate_limit_event","rate_limit_info":{"status":"allowed"}}`,
		`{"type":"rate_limit_event"}`,
	} {
		if _, ok := decodeClaudeRateLimit([]byte(line)); ok {
			t.Errorf("non-rejected event classified: %s", line)
		}
	}
	sig, ok = decodeClaudeRateLimit([]byte(`{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","resetsAt":"soon"}}`))
	if !ok || !sig.resetAt.IsZero() {
		t.Fatalf("invalid resetsAt should be unknown: %+v", sig)
	}
}

func TestClaudeDecoderKeepsRateLimitSignal(t *testing.T) {
	d := &claudeDecoder{}
	d.line([]byte(`{"type":"assistant","message":{"id":"m1","content":[{"type":"text","text":"You've hit your limit · resets 3pm (UTC)"}]}}`))
	if d.quotaSignal().rejected {
		t.Fatal("assistant text must not produce a rate limit signal")
	}
	d.line([]byte(`{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","resetsAt":1797440400}}`))
	if !d.quotaSignal().rejected {
		t.Fatal("rejected rate_limit_event not recorded")
	}
}

func TestAsQuotaError(t *testing.T) {
	qe := &QuotaError{Provider: ProviderClaude, Role: "coder", Reason: QuotaReasonUsageLimit}
	got, ok := AsQuotaError(fmt.Errorf("issue #1: %w", qe))
	if !ok || got != qe {
		t.Fatalf("AsQuotaError did not unwrap: %v %v", got, ok)
	}
	if _, ok := AsQuotaError(errors.New("plain")); ok {
		t.Fatal("plain error classified as quota")
	}
	if !strings.Contains(qe.Error(), "reset unknown") {
		t.Fatalf("unknown reset not reported: %s", qe.Error())
	}
}

func fakeClaudeLimitScript(resetAt time.Time) string {
	return fmt.Sprintf(`#!/bin/sh
cat >/dev/null
cat <<'EOF'
{"type":"system","subtype":"init","session_id":"REDACTED"}
{"type":"assistant","message":{"id":"m1","content":[{"type":"text","text":"Checking the GitHub API rate limit"}]}}
{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","resetsAt":%d,"rateLimitType":"five_hour"}}
%s
EOF
exit 1
`, resetAt.Unix(), redactedClaudeLimitEnvelope)
}

func TestSubprocessHarnessReturnsQuotaError(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script test requires POSIX /bin/sh")
	}
	dir := t.TempDir()
	resetAt := time.Now().Add(2 * time.Hour).Truncate(time.Second)
	script := writeFakeBinary(t, dir, "fake-claude.sh", fakeClaudeLimitScript(resetAt))
	logDir := filepath.Join(dir, "logs")

	coder := &SubprocessCoder{Provider: "claude", Binary: script, LogDir: logDir, RunLabel: "issue-1", SuppressStderr: true}
	_, err := coder.Run(context.Background(), "secret prompt", dir)
	qe, ok := AsQuotaError(err)
	if !ok {
		t.Fatalf("coder: expected QuotaError, got %v", err)
	}
	if qe.Role != "coder" || !qe.ResetAt.Equal(resetAt) || qe.LogFile == "" {
		t.Fatalf("coder: unexpected quota error %+v", qe)
	}
	for _, leak := range []string{"hit your", "secret prompt", "GitHub"} {
		if strings.Contains(err.Error(), leak) {
			t.Fatalf("coder error leaks %q: %s", leak, err)
		}
	}

	reviewer := &SubprocessReviewer{Provider: "claude", Binary: script, SuppressStderr: true}
	_, err = reviewer.Review(context.Background(), "review", dir)
	if qe, ok := AsQuotaError(err); !ok || qe.Role != "reviewer" || !qe.ResetAt.Equal(resetAt) {
		t.Fatalf("reviewer: expected QuotaError, got %v", err)
	}
}

func TestSubprocessCoderQuotedLimitIsNotQuota(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script test requires POSIX /bin/sh")
	}
	dir := t.TempDir()
	script := writeFakeBinary(t, dir, "fake-claude.sh", `#!/bin/sh
cat >/dev/null
cat <<'EOF'
{"type":"assistant","message":{"id":"m1","content":[{"type":"text","text":"You've hit your 5-hour limit · resets 12:20am (Europe/Warsaw)"}]}}
{"type":"result","subtype":"success","is_error":false,"result":"You've hit your limit · resets 3pm (UTC)","structured_output":{"status":"success","prUrl":null,"summary":"documented the limit message"}}
EOF
`)
	coder := &SubprocessCoder{Provider: "claude", Binary: script, SuppressStderr: true}
	res, err := coder.Run(context.Background(), "prompt", dir)
	if err != nil || res.Summary != "documented the limit message" {
		t.Fatalf("expected ordinary success, got res=%+v err=%v", res, err)
	}
}

// TestDetectQuotaReportsUnreapedChildren checks that a quota failure whose
// harness left a child holding the output pipes says so: something may still
// write in the working directory.
func TestDetectQuotaReportsUnreapedChildren(t *testing.T) {
	now := time.Date(2026, time.December, 16, 21, 37, 0, 0, time.UTC)
	run := claudeRun(redactedClaudeLimitEnvelope, quotaSignal{})
	if qe := detectQuota(ProviderClaude, "coder", run, now); qe == nil || qe.Unreaped {
		t.Fatalf("clean exit: %+v", qe)
	}
	run.runErr = fmt.Errorf("wait: %w", exec.ErrWaitDelay)
	if qe := detectQuota(ProviderClaude, "coder", run, now); qe == nil || !qe.Unreaped {
		t.Fatalf("abandoned pipes: %+v", qe)
	}
}

// fakeClaudeLimitScriptWithChild is fakeClaudeLimitScript whose harness leaves a
// background child that inherited stdout and stderr, then exits 1 like the real
// CLI does on a quota failure. The child's pid is written to pidFile.
func fakeClaudeLimitScriptWithChild(resetAt time.Time, pidFile string) string {
	script := fakeClaudeLimitScript(resetAt)
	return strings.Replace(script, "cat >/dev/null\n", "cat >/dev/null\nsleep 30 &\necho $! > '"+pidFile+"'\n", 1)
}

// TestSubprocessHarnessQuotaExitStatusDoesNotHideAbandonedPipes checks the real
// harness: a quota failure that exits non-zero while a child still holds the
// output pipes past the wait delay reports Unreaped (exec reports only a
// successful exit as ErrWaitDelay), and an ordinary quota exit does not.
func TestSubprocessHarnessQuotaExitStatusDoesNotHideAbandonedPipes(t *testing.T) {
	skipWithoutShell(t)
	execution := harnessExecution{command: harnessCommandWithShortWait}
	resetAt := time.Now().Add(2 * time.Hour).Truncate(time.Second)

	for _, role := range []string{"coder", "reviewer"} {
		for _, child := range []bool{false, true} {
			role, child := role, child
			t.Run(fmt.Sprintf("%s/child=%t", role, child), func(t *testing.T) {
				t.Parallel()
				dir := t.TempDir()
				pidFile := filepath.Join(dir, "child.pid")
				body := fakeClaudeLimitScript(resetAt)
				if child {
					body = fakeClaudeLimitScriptWithChild(resetAt, pidFile)
					t.Cleanup(func() {
						if pid, err := os.ReadFile(pidFile); err == nil {
							_ = exec.Command("kill", strings.TrimSpace(string(pid))).Run()
						}
					})
				}
				script := writeFakeBinary(t, dir, "fake-claude.sh", body)
				err := runTestHarness(context.Background(), role, script, dir, slog.New(slog.NewTextHandler(io.Discard, nil)), nil, execution)
				qe, ok := AsQuotaError(err)
				if !ok || !qe.ResetAt.Equal(resetAt) {
					t.Fatalf("err = %v, want the usual quota error", err)
				}
				if qe.Unreaped != child {
					t.Errorf("Unreaped = %t, want %t", qe.Unreaped, child)
				}
			})
		}
	}
}
