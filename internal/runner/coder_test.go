package runner

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestParseCoderOutput(t *testing.T) {
	t.Run("claude json envelope with structured_output", func(t *testing.T) {
		raw := `{
			"type": "result",
			"subtype": "success",
			"is_error": false,
			"duration_ms": 12345,
			"num_turns": 7,
			"total_cost_usd": 0.42,
			"session_id": "sess-123",
			"result": "Done",
			"structured_output": {
				"status": "success",
				"prUrl": "https://github.com/CroixANI/dumb-factory/pull/10",
				"branch": "feat/issue-5-logs",
				"summary": "Added structured logging"
			}
		}`
		res, err := ParseCoderOutput([]byte(raw))
		if err != nil {
			t.Fatalf("ParseCoderOutput() unexpected error: %v", err)
		}
		if res.Status != "success" {
			t.Errorf("Status = %q, want success", res.Status)
		}
		if res.PRUrl == nil || *res.PRUrl != "https://github.com/CroixANI/dumb-factory/pull/10" {
			t.Errorf("PRUrl = %v, want PR URL", res.PRUrl)
		}
		if res.Branch == nil || *res.Branch != "feat/issue-5-logs" {
			t.Errorf("Branch = %v, want branch", res.Branch)
		}
		if res.NumTurns != 7 || res.CostUSD != 0.42 || res.SessionID != "sess-123" || res.DurationMS != 12345 {
			t.Errorf("metadata mismatch: %+v", res)
		}
	})

	t.Run("direct CoderResult with leading log noise", func(t *testing.T) {
		raw := "loading skill...\n{\"status\":\"failed\",\"prUrl\":null,\"branch\":null,\"summary\":\"tests failed\"}\ntrailing text"
		res, err := ParseCoderOutput([]byte(raw))
		if err != nil {
			t.Fatalf("ParseCoderOutput() unexpected error: %v", err)
		}
		if res.Status != "failed" || res.PRUrl != nil || res.Summary != "tests failed" {
			t.Errorf("unexpected result: %+v", res)
		}
	})

	t.Run("claude envelope with JSON inside result text", func(t *testing.T) {
		raw := `{
			"type": "result",
			"subtype": "success",
			"is_error": false,
			"num_turns": 3,
			"result": "Completed.\n{\"status\":\"success\",\"prUrl\":\"https://github.com/o/r/pull/1\",\"branch\":\"fix/1\",\"summary\":\"ok\"}"
		}`
		res, err := ParseCoderOutput([]byte(raw))
		if err != nil {
			t.Fatalf("ParseCoderOutput() unexpected error: %v", err)
		}
		if res.Status != "success" || res.PRUrl == nil || *res.PRUrl != "https://github.com/o/r/pull/1" || res.NumTurns != 3 {
			t.Errorf("unexpected result: %+v", res)
		}
	})

	t.Run("claude error envelope returns error", func(t *testing.T) {
		raw := `{"type":"result","subtype":"error_max_turns","is_error":true,"num_turns":200,"result":"Reached max turns"}`
		_, err := ParseCoderOutput([]byte(raw))
		if err == nil {
			t.Fatal("expected error for error envelope, got nil")
		}
		if !strings.Contains(err.Error(), "error_max_turns") {
			t.Errorf("expected subtype in error, got: %v", err)
		}
	})

	t.Run("missing status returns error", func(t *testing.T) {
		raw := `{"type":"result","subtype":"success","is_error":false,"result":"plain text only"}`
		_, err := ParseCoderOutput([]byte(raw))
		if err == nil {
			t.Fatal("expected error when status and structured_output are missing")
		}
	})
}

func TestSubprocessCoderWritesRunLog(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script test requires POSIX /bin/sh")
	}
	t.Run("SuppressStderr=false", func(t *testing.T) { testSubprocessCoderRunLog(t, false) })
	t.Run("SuppressStderr=true", func(t *testing.T) { testSubprocessCoderRunLog(t, true) })
}

// testSubprocessCoderRunLog verifies that coder stderr and stdout land in the
// run log file regardless of whether stderr is also streamed to the terminal.
func testSubprocessCoderRunLog(t *testing.T, suppressStderr bool) {
	t.Helper()
	dir := t.TempDir()
	logDir := filepath.Join(dir, "logs")
	script := filepath.Join(dir, "fake-coder.sh")
	body := `#!/bin/sh
echo "stderr diagnostic line" >&2
cat <<'EOF'
{"type":"result","subtype":"success","is_error":false,"duration_ms":50,"num_turns":2,"total_cost_usd":0.01,"session_id":"s1","structured_output":{"status":"success","prUrl":"https://github.com/o/r/pull/42","branch":"feat/test","summary":"all good"}}
EOF
`
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatalf("write fake coder script: %v", err)
	}

	coder := &SubprocessCoder{
		Binary:         script,
		LogDir:         logDir,
		RunLabel:       "issue-42",
		SuppressStderr: suppressStderr,
	}
	res, err := coder.Run(context.Background(), "implement #42", dir)
	if err != nil {
		t.Fatalf("coder.Run() error: %v", err)
	}
	if res.Status != "success" || res.PRUrl == nil || *res.PRUrl != "https://github.com/o/r/pull/42" {
		t.Fatalf("unexpected result: %+v", res)
	}
	if res.LogFile == "" {
		t.Fatal("expected LogFile to be populated")
	}

	logBytes, err := os.ReadFile(res.LogFile)
	if err != nil {
		t.Fatalf("read log file %s: %v", res.LogFile, err)
	}
	logText := string(logBytes)
	if !strings.Contains(logText, "stderr diagnostic line") {
		t.Errorf("log file missing stderr output:\n%s", logText)
	}
	if !strings.Contains(logText, "https://github.com/o/r/pull/42") {
		t.Errorf("log file missing stdout output:\n%s", logText)
	}
}

func TestSubprocessCoderBuildArgsModelEffort(t *testing.T) {
	t.Run("defaults omit model and effort", func(t *testing.T) {
		args := (&SubprocessCoder{Binary: "claude"}).buildArgs()
		if hasFlag(args, "--model") || hasFlag(args, "--effort") {
			t.Errorf("unexpected model/effort flags: %v", args)
		}
		if !containsPair(args, "--allowedTools", DefaultAllowedTools) {
			t.Errorf("missing default allowed tools: %v", args)
		}
	})

	t.Run("model and effort forwarded", func(t *testing.T) {
		args := (&SubprocessCoder{Binary: "claude", Model: "opus", Effort: "high"}).buildArgs()
		if !containsPair(args, "--model", "opus") {
			t.Errorf("missing --model opus: %v", args)
		}
		if !containsPair(args, "--effort", "high") {
			t.Errorf("missing --effort high: %v", args)
		}
	})

	t.Run("only model forwarded", func(t *testing.T) {
		args := (&SubprocessCoder{Binary: "claude", Model: "sonnet"}).buildArgs()
		if !containsPair(args, "--model", "sonnet") {
			t.Errorf("missing --model sonnet: %v", args)
		}
		if hasFlag(args, "--effort") {
			t.Errorf("unexpected --effort: %v", args)
		}
	})

	t.Run("only effort forwarded", func(t *testing.T) {
		args := (&SubprocessCoder{Binary: "claude", Effort: "low"}).buildArgs()
		if !containsPair(args, "--effort", "low") {
			t.Errorf("missing --effort low: %v", args)
		}
		if hasFlag(args, "--model") {
			t.Errorf("unexpected --model: %v", args)
		}
	})
}

// containsPair reports whether args contains flag immediately followed by value.
func containsPair(args []string, flag, value string) bool {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == flag && args[i+1] == value {
			return true
		}
	}
	return false
}

// hasFlag reports whether args contains flag as a standalone argument.
func hasFlag(args []string, flag string) bool {
	for _, a := range args {
		if a == flag {
			return true
		}
	}
	return false
}

func TestParseCoderOutputWithPRTitleAndBody(t *testing.T) {
	raw := `{
		"type": "result",
		"subtype": "success",
		"is_error": false,
		"num_turns": 5,
		"structured_output": {
			"status": "success",
			"prUrl": null,
			"branch": "feat/issue-11-worktree",
			"prTitle": "feat: add internal/git worktree manager",
			"prBody": "## Summary\nImplemented worktrees.\n\nCloses #11",
			"summary": "Committed cleanly on feat/issue-11-worktree"
		}
	}`
	res, err := ParseCoderOutput([]byte(raw))
	if err != nil {
		t.Fatalf("ParseCoderOutput() error: %v", err)
	}
	if res.Status != "success" || res.PRUrl != nil {
		t.Fatalf("unexpected status/prUrl: %+v", res)
	}
	if res.Branch == nil || *res.Branch != "feat/issue-11-worktree" {
		t.Errorf("Branch = %v", res.Branch)
	}
	if res.PRTitle == nil || *res.PRTitle != "feat: add internal/git worktree manager" {
		t.Errorf("PRTitle = %v", res.PRTitle)
	}
	if res.PRBody == nil || !strings.Contains(*res.PRBody, "Closes #11") {
		t.Errorf("PRBody = %v", res.PRBody)
	}
}
