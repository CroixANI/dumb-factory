package runner

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestReviewerEffectiveProvider(t *testing.T) {
	cases := []struct {
		provider, binary, want string
	}{
		{"claude", "", "claude"},
		{"agy", "", "antigravity"},
		{"Antigravity", "", "antigravity"},
		{"codex", "", "codex"},
		{"", "", "claude"},
		{"", "/usr/local/bin/agy", "antigravity"},
		{"", "codex.exe", "codex"},
		{"", "CODEX.EXE", "codex"},
		{"", "Agy.Exe", "antigravity"},
		{"", "/opt/claude", "claude"},
		{"", "/opt/bin/my-wrapper", "my-wrapper"},
		{"Other", "claude", "other"},
	}
	for _, c := range cases {
		r := &SubprocessReviewer{Provider: c.provider, Binary: c.binary}
		if got := r.EffectiveProvider(); got != c.want {
			t.Errorf("reviewer provider for (%q, %q) = %q, want %q", c.provider, c.binary, got, c.want)
		}
	}
}

func TestReviewerRejectsUnknownProvider(t *testing.T) {
	for _, reviewer := range []*SubprocessReviewer{
		{Binary: "/opt/bin/my-wrapper"},
		{Provider: "my-wrapper", Binary: "claude"},
	} {
		inv, err := reviewer.buildInvocation(t.TempDir())
		if inv != nil || err == nil || !strings.Contains(err.Error(), `unsupported reviewer provider "my-wrapper"`) {
			t.Errorf("buildInvocation = (%v, %v), want unsupported provider error", inv, err)
		}
	}
}

func TestReviewerBuildInvocationClaude(t *testing.T) {
	r := &SubprocessReviewer{Provider: "claude", Model: "opus", Effort: "high"}
	inv, err := r.buildInvocation("/work")
	if err != nil {
		t.Fatalf("buildInvocation: %v", err)
	}
	if inv.binary != "claude" || inv.tempDir != "" || inv.outPath != "" {
		t.Errorf("unexpected invocation: %+v", inv)
	}
	if inv.args[0] != "-p" {
		t.Errorf("first arg = %q, want -p", inv.args[0])
	}
	for _, pair := range [][2]string{
		{"--output-format", "stream-json"},
		{"--json-schema", reviewJSONSchema},
		{"--allowedTools", ReadOnlyReviewerTools},
		{"--max-turns", "50"},
		{"--model", "opus"},
		{"--effort", "high"},
	} {
		if !containsPair(inv.args, pair[0], pair[1]) {
			t.Errorf("missing %s %s in %v", pair[0], pair[1], inv.args)
		}
	}
	if hasFlag(inv.args, "--permission-mode") {
		t.Errorf("reviewer must not grant edit permissions: %v", inv.args)
	}
	if strings.Contains(ReadOnlyReviewerTools, "Edit") || strings.Contains(ReadOnlyReviewerTools, "Write") {
		t.Errorf("ReadOnlyReviewerTools must not include write tools: %s", ReadOnlyReviewerTools)
	}

	// Without model/effort the flags are omitted.
	inv, err = (&SubprocessReviewer{Provider: "claude", Binary: "/bin/my-claude"}).buildInvocation("/work")
	if err != nil {
		t.Fatalf("buildInvocation: %v", err)
	}
	if inv.binary != "/bin/my-claude" {
		t.Errorf("binary = %q, want override", inv.binary)
	}
	if hasFlag(inv.args, "--model") || hasFlag(inv.args, "--effort") {
		t.Errorf("unexpected model/effort flags: %v", inv.args)
	}
}

func TestReviewerBuildInvocationAntigravity(t *testing.T) {
	for _, provider := range []string{"antigravity", "agy"} {
		t.Run(provider, func(t *testing.T) {
			r := &SubprocessReviewer{Provider: provider, Model: "gemini-pro", Effort: "medium"}
			inv, err := r.buildInvocation("/work")
			if err != nil {
				t.Fatalf("buildInvocation: %v", err)
			}
			if inv.binary != "agy" || inv.provider != "antigravity" {
				t.Errorf("unexpected invocation: %+v", inv)
			}
			if hasFlag(inv.args, "-p") || !hasFlag(inv.args, "--sandbox") {
				t.Errorf("unexpected bare -p or missing --sandbox: %v", inv.args)
			}
			for _, pair := range [][2]string{
				{"--output-format", "stream-json"},
				{"--json-schema", reviewJSONSchema},
				{"--mode", "plan"},
				{"--model", "gemini-pro"},
				{"--effort", "medium"},
			} {
				if !containsPair(inv.args, pair[0], pair[1]) {
					t.Errorf("missing %s %s in %v", pair[0], pair[1], inv.args)
				}
			}
			if hasFlag(inv.args, "--allowedTools") {
				t.Errorf("agy should not receive --allowedTools: %v", inv.args)
			}
		})
	}
}

func TestReviewerBuildInvocationCodex(t *testing.T) {
	r := &SubprocessReviewer{Provider: "codex", Model: "gpt-5-codex", Effort: "high"}
	inv, err := r.buildInvocation("/work")
	if err != nil {
		t.Fatalf("buildInvocation: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(inv.tempDir) })

	if inv.binary != "codex" || inv.tempDir == "" || inv.outPath == "" {
		t.Fatalf("unexpected invocation: %+v", inv)
	}
	schemaPath := filepath.Join(inv.tempDir, "schema.json")
	want := []string{
		"exec", "--json", "-s", "read-only", "--ephemeral",
		"--output-schema", schemaPath,
		"-o", inv.outPath,
		"-C", "/work",
		"--model", "gpt-5-codex",
		"-c", `model_reasoning_effort="high"`,
		"-",
	}
	if strings.Join(inv.args, "\x00") != strings.Join(want, "\x00") {
		t.Errorf("args = %v\nwant   %v", inv.args, want)
	}
	if hasFlag(inv.args, "--effort") {
		t.Errorf("codex should not receive --effort: %v", inv.args)
	}
	schema, err := os.ReadFile(schemaPath)
	if err != nil {
		t.Fatalf("read schema: %v", err)
	}
	if string(schema) != reviewJSONSchema {
		t.Errorf("schema file content mismatch: %s", schema)
	}
	if !json.Valid(schema) {
		t.Errorf("schema is not valid JSON")
	}

	// Without model, --model is omitted and "-" stays last.
	inv2, err := (&SubprocessReviewer{Provider: "codex"}).buildInvocation("/w")
	if err != nil {
		t.Fatalf("buildInvocation: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(inv2.tempDir) })
	if hasFlag(inv2.args, "--model") || inv2.args[len(inv2.args)-1] != "-" {
		t.Errorf("unexpected args: %v", inv2.args)
	}
}

func TestReviewerBuildInvocationUnsupported(t *testing.T) {
	if _, err := (&SubprocessReviewer{Provider: "gpt-cli"}).buildInvocation("/w"); err == nil {
		t.Fatal("expected error for unsupported provider")
	}
}

func TestParseReviewOutput(t *testing.T) {
	t.Run("envelope with structured_output", func(t *testing.T) {
		raw := `{"type":"result","subtype":"success","is_error":false,"duration_ms":900,"num_turns":4,"total_cost_usd":0.12,"session_id":"rs-1",
			"structured_output":{"verdict":"request_changes","summary":"missing test","comments":[{"file":"a.go","line":12,"severity":"major","comment":"add test"}]}}`
		res, err := ParseReviewOutput([]byte(raw))
		if err != nil {
			t.Fatalf("ParseReviewOutput: %v", err)
		}
		if res.Verdict != VerdictRequestChanges || res.Summary != "missing test" || len(res.Comments) != 1 {
			t.Fatalf("unexpected result: %+v", res)
		}
		c := res.Comments[0]
		if c.File != "a.go" || c.Line != 12 || c.Severity != "major" || c.Comment != "add test" {
			t.Errorf("unexpected comment: %+v", c)
		}
		if res.NumTurns != 4 || res.CostUSD != 0.12 || res.SessionID != "rs-1" || res.DurationMS != 900 {
			t.Errorf("metadata mismatch: %+v", res)
		}
	})

	t.Run("envelope with JSON in result text", func(t *testing.T) {
		raw := `{"type":"result","subtype":"success","is_error":false,"num_turns":2,"result":"Review done.\n{\"verdict\":\"approve\",\"summary\":\"lgtm\",\"comments\":[]}"}`
		res, err := ParseReviewOutput([]byte(raw))
		if err != nil {
			t.Fatalf("ParseReviewOutput: %v", err)
		}
		if res.Verdict != VerdictApprove || res.NumTurns != 2 {
			t.Errorf("unexpected result: %+v", res)
		}
	})

	t.Run("direct JSON", func(t *testing.T) {
		raw := "noise\n{\"verdict\":\"approve\",\"summary\":\"ok\",\"comments\":[]}\n"
		res, err := ParseReviewOutput([]byte(raw))
		if err != nil {
			t.Fatalf("ParseReviewOutput: %v", err)
		}
		if res.Verdict != VerdictApprove || res.Summary != "ok" {
			t.Errorf("unexpected result: %+v", res)
		}
	})

	t.Run("error envelope", func(t *testing.T) {
		raw := `{"type":"result","subtype":"error_max_turns","is_error":true,"num_turns":50,"result":"Reached max turns"}`
		_, err := ParseReviewOutput([]byte(raw))
		if err == nil || !strings.Contains(err.Error(), "error_max_turns") {
			t.Fatalf("expected error envelope error, got %v", err)
		}
	})

	t.Run("invalid verdict", func(t *testing.T) {
		_, err := ParseReviewOutput([]byte(`{"verdict":"maybe","summary":"?","comments":[]}`))
		if err == nil || !strings.Contains(err.Error(), "invalid review verdict") {
			t.Fatalf("expected invalid verdict error, got %v", err)
		}
		_, err = ParseReviewOutput([]byte(`{"structured_output":{"verdict":"reject","summary":"x","comments":[]}}`))
		if err == nil || !strings.Contains(err.Error(), "invalid review verdict") {
			t.Fatalf("expected invalid verdict error in envelope, got %v", err)
		}
	})

	t.Run("no JSON", func(t *testing.T) {
		if _, err := ParseReviewOutput([]byte("plain text")); err == nil {
			t.Fatal("expected error for non-JSON output")
		}
	})

	t.Run("missing verdict", func(t *testing.T) {
		if _, err := ParseReviewOutput([]byte(`{"type":"result","is_error":false,"result":"just text"}`)); err == nil {
			t.Fatal("expected error when verdict is missing")
		}
	})
}

func writeFakeBinary(t *testing.T, dir, name, body string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(body), 0o700); err != nil {
		t.Fatalf("write fake binary: %v", err)
	}
	return path
}

func TestSubprocessReviewerEnvelopeAndRunLog(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script test requires POSIX /bin/sh")
	}
	dir := t.TempDir()
	logDir := filepath.Join(dir, "logs")
	script := writeFakeBinary(t, dir, "fake-claude.sh", `#!/bin/sh
prompt=$(cat)
echo "reviewer stderr: $prompt" >&2
cat <<'EOF'
{"type":"result","subtype":"success","is_error":false,"duration_ms":70,"num_turns":3,"total_cost_usd":0.02,"session_id":"r1","structured_output":{"verdict":"approve","summary":"looks good","comments":[{"file":"main.go","line":1,"severity":"suggestion","comment":"nit"}]}}
EOF
`)

	r := &SubprocessReviewer{
		Provider:       "claude",
		Binary:         script,
		LogDir:         logDir,
		RunLabel:       "review-issue-42-round-1",
		SuppressStderr: true,
	}
	res, err := r.Review(context.Background(), "review PR #7", dir)
	if err != nil {
		t.Fatalf("Review: %v", err)
	}
	if res.Verdict != VerdictApprove || res.Summary != "looks good" || len(res.Comments) != 1 {
		t.Fatalf("unexpected result: %+v", res)
	}
	if res.NumTurns != 3 || res.SessionID != "r1" || res.DurationMS != 70 {
		t.Errorf("metadata mismatch: %+v", res)
	}
	if res.LogFile == "" || !strings.HasSuffix(res.LogFile, "-review-issue-42-round-1.log") {
		t.Fatalf("unexpected log file: %q", res.LogFile)
	}
	logBytes, err := os.ReadFile(res.LogFile)
	if err != nil {
		t.Fatalf("read log: %v", err)
	}
	logText := string(logBytes)
	for _, want := range []string{"reviewer stderr: review PR #7", "looks good", "--allowedTools"} {
		if !strings.Contains(logText, want) {
			t.Errorf("log missing %q:\n%s", want, logText)
		}
	}
}

func TestSubprocessReviewerCodexOutputFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script test requires POSIX /bin/sh")
	}
	dir := t.TempDir()
	logDir := filepath.Join(dir, "logs")
	recordPath := filepath.Join(dir, "record.txt")
	// The fake codex records its schema/output paths, verifies the schema file
	// exists, consumes stdin, and writes the final review to the -o file.
	script := writeFakeBinary(t, dir, "fake-codex.sh", `#!/bin/sh
out=""
schema=""
workdir=""
while [ $# -gt 0 ]; do
  case "$1" in
    -o) out="$2"; shift ;;
    --output-schema) schema="$2"; shift ;;
    -C) workdir="$2"; shift ;;
  esac
  shift
done
[ -s "$schema" ] || { echo "schema missing" >&2; exit 3; }
cat >/dev/null
printf '%s\n%s\n%s\n' "$schema" "$out" "$workdir" > "`+recordPath+`"
echo "codex progress chatter"
printf '%s' '{"verdict":"request_changes","summary":"fix bug","comments":[{"file":"x.go","line":5,"severity":"blocker","comment":"nil deref"}]}' > "$out"
`)

	r := &SubprocessReviewer{
		Provider:       "codex",
		Binary:         script,
		LogDir:         logDir,
		RunLabel:       "review-issue-9-round-2",
		SuppressStderr: true,
	}
	res, err := r.Review(context.Background(), "review", dir)
	if err != nil {
		t.Fatalf("Review: %v", err)
	}
	if res.Verdict != VerdictRequestChanges || len(res.Comments) != 1 || res.Comments[0].Line != 5 {
		t.Fatalf("unexpected result: %+v", res)
	}

	record, err := os.ReadFile(recordPath)
	if err != nil {
		t.Fatalf("read record: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(record)), "\n")
	if len(lines) != 3 || lines[2] != dir {
		t.Fatalf("unexpected record: %q", record)
	}
	tempDir := filepath.Dir(lines[0])
	if _, err := os.Stat(tempDir); !os.IsNotExist(err) {
		t.Errorf("codex temp dir %s should be removed, stat err=%v", tempDir, err)
	}

	logBytes, err := os.ReadFile(res.LogFile)
	if err != nil {
		t.Fatalf("read log: %v", err)
	}
	logText := string(logBytes)
	for _, want := range []string{"codex progress chatter", "nil deref", "--output-schema"} {
		if !strings.Contains(logText, want) {
			t.Errorf("log missing %q:\n%s", want, logText)
		}
	}
}

func TestSubprocessReviewerCodexRequiresOutputFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script test requires POSIX /bin/sh")
	}
	dir := t.TempDir()
	script := writeFakeBinary(t, dir, "fake-codex.sh", `#!/bin/sh
cat >/dev/null
echo '{"verdict":"approve","summary":"stdout only","comments":[]}'
`)
	r := &SubprocessReviewer{Provider: "codex", Binary: script, SuppressStderr: true}
	res, err := r.Review(context.Background(), "review", dir)
	if err == nil || !strings.Contains(err.Error(), "missing final output file") {
		t.Fatalf("stdout must not stand in for the output file: res=%+v err=%v", res, err)
	}
}

func TestSubprocessReviewerNonZeroExit(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script test requires POSIX /bin/sh")
	}
	dir := t.TempDir()
	logDir := filepath.Join(dir, "logs")
	script := writeFakeBinary(t, dir, "fake-agy.sh", `#!/bin/sh
cat >/dev/null
echo "unknown flag --mode" >&2
exit 2
`)
	r := &SubprocessReviewer{Provider: "agy", Binary: script, LogDir: logDir, RunLabel: "review", SuppressStderr: true}
	if _, err := r.Review(context.Background(), "review", dir); err == nil {
		t.Fatal("expected error on non-zero exit")
	}
	entries, err := os.ReadDir(logDir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("expected one transcript log, got %v (err=%v)", entries, err)
	}
	logBytes, err := os.ReadFile(filepath.Join(logDir, entries[0].Name()))
	if err != nil {
		t.Fatalf("read log: %v", err)
	}
	if !strings.Contains(string(logBytes), "unknown flag --mode") {
		t.Errorf("log missing stderr:\n%s", logBytes)
	}
}

func TestAgyReviewPromptArgument(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires POSIX shell")
	}
	dir := t.TempDir()
	const prompt = "--private-marker 'quoted' $HOME\nsecond line"
	script := writeFakeBinary(t, dir, "agy", `#!/bin/sh
set -eu
[ -z "$(cat)" ] || exit 2
count=0
for arg do
 case "$arg" in
 -p) exit 2 ;;
 -p=*) count=$((count+1)); printf '%s' "${arg#-p=}" > received ;;
 esac
done
[ "$count" = 1 ] || exit 2
echo '{"status":"success","structured_output":{"verdict":"approve","summary":"ok","comments":[]}}'
`)
	var debug strings.Builder
	r := &SubprocessReviewer{Binary: script, LogDir: dir, Model: "model", Effort: "high", Logger: slog.New(slog.NewTextHandler(&debug, &slog.HandlerOptions{Level: slog.LevelDebug}))}
	res, err := r.Review(context.Background(), prompt, dir)
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(dir, "received"))
	if err != nil || string(got) != prompt || res.Verdict != VerdictApprove {
		t.Fatalf("prompt=%q verdict=%q err=%v", got, res.Verdict, err)
	}
	log, err := os.ReadFile(res.LogFile)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(debug.String()+string(log), "private-marker") {
		t.Fatal("prompt leaked into logged arguments")
	}
}
