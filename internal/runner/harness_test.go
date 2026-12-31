package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"

	"dumb-factory/internal/config"
)

func TestSubprocessAgentExitIncludesStdout(t *testing.T) {
	for _, tc := range []struct {
		provider, output, diagnostic string
	}{
		{ProviderCodex, `{"type":"error","message":"401 Unauthorized"}`, "401 Unauthorized"},
		{ProviderClaude, "Sign in to Claude to continue", "Sign in to Claude to continue"},
	} {
		for _, role := range []string{"coder", "reviewer"} {
			t.Run(tc.provider+"/"+role, func(t *testing.T) {
				dir := t.TempDir()
				binary := writeFakeBinary(t, dir, tc.provider, "claude-stream-failed", tc.output+"\n")
				var err error
				if role == "coder" {
					_, err = (&SubprocessCoder{Provider: tc.provider, Binary: binary, SuppressStderr: true}).Run(context.Background(), "prompt", dir)
				} else {
					_, err = (&SubprocessReviewer{Provider: tc.provider, Binary: binary, SuppressStderr: true}).Review(context.Background(), "prompt", dir)
				}
				var exitErr *exec.ExitError
				if !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 || !strings.Contains(err.Error(), tc.diagnostic) {
					t.Fatalf("error = %v, want exit code 1 and diagnostic %q", err, tc.diagnostic)
				}
			})
		}
	}
}

func TestDecodeAgentOutputIncludesInvalidOutput(t *testing.T) {
	for _, tc := range []struct {
		output, want string
	}{
		{"Sign in to continue", "no JSON object in coder output: Sign in to continue"},
		{`{"summary":`, `(raw: {"summary":)`},
	} {
		_, err := decodeAgentOutput([]byte(tc.output), "coder", "status", false)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("error = %v, want %q", err, tc.want)
		}
	}
}

func TestCoderProviderResolution(t *testing.T) {
	cases := []struct {
		name, provider, binary, want string
	}{
		{"empty defaults to claude", "", "", ProviderClaude},
		{"legacy custom binary keeps claude", "", "/usr/local/bin/my-coder", ProviderClaude},
		{"custom executable keeps claude", "", "/tmp/fake-coder.custom", ProviderClaude},
		{"inferred agy binary", "", "/opt/bin/agy", ProviderAntigravity},
		{"inferred codex binary", "", "codex.exe", ProviderCodex},
		{"explicit agy alias", "agy", "", ProviderAntigravity},
		{"explicit antigravity mixed case", " Antigravity ", "", ProviderAntigravity},
		{"explicit codex with custom binary", "codex", "/custom/c", ProviderCodex},
		{"explicit claude", "CLAUDE", "", ProviderClaude},
		{"unknown provider kept for error", "gpt-cli", "", "gpt-cli"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := (&SubprocessCoder{Provider: c.provider, Binary: c.binary}).EffectiveProvider()
			if got != c.want {
				t.Errorf("provider() = %q, want %q", got, c.want)
			}
		})
	}
}

func TestAgentCustomBinaryWithoutProvider(t *testing.T) {
	tests := []struct {
		binaryName   string
		wantProvider string
	}{
		{`wrapper\codex`, `wrapper\codex`},
		{"codex .exe", "codex "},
	}
	for _, tt := range tests {
		t.Run(tt.binaryName, func(t *testing.T) {
			if filepath.Separator == '\\' && strings.Contains(tt.binaryName, "\\") {
				t.Skip("backslashes are path separators on Windows")
			}
			dir := t.TempDir()
			binary := filepath.Join(dir, tt.binaryName)
			agent := config.AgentConfig{Binary: binary}

			t.Run("coder keeps Claude fallback", func(t *testing.T) {
				coder := NewSubprocessCoder(agent, SubprocessOptions{})
				inv, err := coder.buildInvocation(dir)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(inv.cleanup)
				if inv.provider != ProviderClaude || inv.binary != binary || !containsPair(inv.args, "--permission-mode", "acceptEdits") {
					t.Errorf("invocation = %+v, want Claude flags with binary %q", inv, binary)
				}
			})
			t.Run("reviewer rejects unknown wrapper", func(t *testing.T) {
				reviewer := NewSubprocessReviewer(agent, SubprocessOptions{})
				inv, err := reviewer.buildInvocation(dir)
				t.Cleanup(inv.cleanup)
				if reviewer.EffectiveProvider() != tt.wantProvider || inv != nil || err == nil || !strings.Contains(err.Error(), "unsupported reviewer provider") {
					t.Errorf("provider = %q, invocation = %v, error = %v, want rejection of %q", reviewer.EffectiveProvider(), inv, err, tt.wantProvider)
				}
			})
		})
	}
}

func TestCoderBuildInvocationClaude(t *testing.T) {
	inv, err := (&SubprocessCoder{Model: "opus", Effort: "high"}).buildInvocation("/work")
	if err != nil {
		t.Fatalf("buildInvocation: %v", err)
	}
	if inv.provider != ProviderClaude || inv.binary != "claude" || inv.tempDir != "" || inv.outPath != "" {
		t.Fatalf("unexpected invocation: %+v", inv)
	}
	want := []string{
		"-p", "--output-format", "stream-json", "--verbose", "--json-schema", coderJSONSchema,
		"--permission-mode", "acceptEdits", "--allowedTools", DefaultAllowedTools,
		"--disallowedTools", deniedSchedulingTools, "--max-turns", "200", "--settings", claudeSessionSettings, "--model", "opus", "--effort", "high",
	}
	if strings.Join(inv.args, "\x00") != strings.Join(want, "\x00") {
		t.Errorf("args = %v\nwant   %v", inv.args, want)
	}

	inv, err = (&SubprocessCoder{Binary: "/opt/my-claude"}).buildInvocation("/work")
	if err != nil {
		t.Fatalf("buildInvocation: %v", err)
	}
	if inv.binary != "/opt/my-claude" || inv.provider != ProviderClaude {
		t.Errorf("unexpected invocation: %+v", inv)
	}
}

func TestCoderBuildInvocationAntigravity(t *testing.T) {
	for _, provider := range []string{"antigravity", "agy"} {
		t.Run(provider, func(t *testing.T) {
			inv, err := (&SubprocessCoder{Provider: provider, Model: "gem", Effort: "medium"}).buildInvocation("/work")
			if err != nil {
				t.Fatalf("buildInvocation: %v", err)
			}
			if inv.binary != "agy" || inv.provider != ProviderAntigravity || inv.tempDir != "" {
				t.Fatalf("unexpected invocation: %+v", inv)
			}
			want := []string{
				"--output-format", "stream-json", "--json-schema", coderJSONSchema,
				"--mode", "accept-edits", "--sandbox", "--model", "gem", "--effort", "medium",
			}
			if strings.Join(inv.args, "\x00") != strings.Join(want, "\x00") {
				t.Errorf("args = %v\nwant   %v", inv.args, want)
			}
			if hasFlag(inv.args, "--allowedTools") || hasFlag(inv.args, "--permission-mode") {
				t.Errorf("agy must not receive claude-only flags: %v", inv.args)
			}
		})
	}
}

func TestCoderBuildInvocationCodex(t *testing.T) {
	inv, err := (&SubprocessCoder{Provider: "codex", Model: "gpt-5.4", Effort: "medium"}).buildInvocation("/work")
	if err != nil {
		t.Fatalf("buildInvocation: %v", err)
	}
	t.Cleanup(inv.cleanup)
	if inv.binary != "codex" || inv.tempDir == "" || inv.outPath == "" {
		t.Fatalf("unexpected invocation: %+v", inv)
	}
	schemaPath := filepath.Join(inv.tempDir, "schema.json")
	want := []string{
		"exec", "--json", "-s", "workspace-write", "--ephemeral",
		"--output-schema", schemaPath,
		"-o", inv.outPath,
		"-C", "/work",
		"--model", "gpt-5.4",
		"-c", `model_reasoning_effort="medium"`,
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
	if string(schema) != coderStrictJSONSchema {
		t.Errorf("schema file content mismatch: %s", schema)
	}

	inv.cleanup()
	if _, err := os.Stat(inv.tempDir); !os.IsNotExist(err) {
		t.Errorf("cleanup should remove %s, stat err=%v", inv.tempDir, err)
	}
}

func TestCoderStrictSchemaRequiresAllKeys(t *testing.T) {
	var schema struct {
		AdditionalProperties *bool                      `json:"additionalProperties"`
		Properties           map[string]json.RawMessage `json:"properties"`
		Required             []string                   `json:"required"`
	}
	if err := json.Unmarshal([]byte(coderStrictJSONSchema), &schema); err != nil {
		t.Fatalf("strict schema is not valid JSON: %v", err)
	}
	if schema.AdditionalProperties == nil || *schema.AdditionalProperties {
		t.Error("strict schema must set additionalProperties=false")
	}
	var props []string
	for k := range schema.Properties {
		props = append(props, k)
	}
	sort.Strings(props)
	sort.Strings(schema.Required)
	if strings.Join(props, ",") != strings.Join(schema.Required, ",") {
		t.Errorf("required %v must list every property %v", schema.Required, props)
	}
	for _, key := range []string{"prUrl", "branch", "prTitle", "prBody"} {
		if !strings.Contains(string(schema.Properties[key]), `"null"`) {
			t.Errorf("optional key %q must be nullable: %s", key, schema.Properties[key])
		}
	}
	if !json.Valid([]byte(coderJSONSchema)) || !json.Valid([]byte(reviewJSONSchema)) {
		t.Error("schemas must be valid JSON")
	}
}

func TestSubprocessCoderUnsupportedProviderDoesNotSpawn(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "spawned")
	binaryPath := writeFakeBinary(t, dir, "fake", "touch", marker)
	_, err := (&SubprocessCoder{Provider: "gpt-cli", Binary: binaryPath, SuppressStderr: true}).Run(context.Background(), "p", dir)
	if err == nil || !strings.Contains(err.Error(), `unsupported coder provider "gpt-cli"`) {
		t.Fatalf("expected unsupported provider error, got %v", err)
	}
	if _, statErr := os.Stat(marker); !os.IsNotExist(statErr) {
		t.Errorf("subprocess must not be spawned for unsupported provider")
	}
}

func TestSubprocessCoderAntigravityFakeBinary(t *testing.T) {
	dir := t.TempDir()
	argsFile := filepath.Join(dir, "args.txt")
	binaryPath := writeFakeBinary(t, dir, "fake-agy", "agy-coder")
	c := &SubprocessCoder{Provider: "agy", Binary: binaryPath, Model: "gem", Effort: "high", LogDir: filepath.Join(dir, "logs"), RunLabel: "issue-7", SuppressStderr: true}
	res, err := c.Run(context.Background(), "implement #7", dir)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Status != "success" || res.PRUrl != nil || res.Branch == nil || *res.Branch != "feat/issue-7-x" || res.NumTurns != 4 {
		t.Fatalf("unexpected result: %+v", res)
	}
	args, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatalf("read args: %v", err)
	}
	for _, want := range []string{"--mode\naccept-edits\n", "--sandbox\n", "--model\ngem\n", "--effort\nhigh\n", "--json-schema\n" + coderJSONSchema + "\n"} {
		if !strings.Contains(string(args), want) {
			t.Errorf("args missing %q:\n%s", want, args)
		}
	}
	logText, err := os.ReadFile(res.LogFile)
	if err != nil {
		t.Fatalf("read log: %v", err)
	}
	if !strings.Contains(string(logText), "agy stderr chatter") {
		t.Errorf("log missing stderr:\n%s", logText)
	}
}

func TestAgyPromptArgumentBothRoles(t *testing.T) {
	const prompt = "--private-marker 'single' \"double\" $HOME `id` ; | & -p=x\nsecond line\n\tthird -- line ü"
	roles := []struct {
		name    string
		payload string
		run     func(bin, dir string, logger *slog.Logger) (string, error)
	}{
		{
			name:    "coder",
			payload: `{"status":"success","structured_output":{"status":"success","prUrl":null,"branch":"feat/x","summary":"ok"}}`,
			run: func(bin, dir string, logger *slog.Logger) (string, error) {
				c := &SubprocessCoder{Provider: "antigravity", Binary: bin, Model: "m", Effort: "high", LogDir: dir, SuppressStderr: true, Logger: logger}
				res, err := c.Run(context.Background(), prompt, dir)
				if err != nil {
					return "", err
				}
				return res.LogFile, nil
			},
		},
		{
			name:    "reviewer",
			payload: `{"status":"success","structured_output":{"verdict":"approve","summary":"ok","comments":[]}}`,
			run: func(bin, dir string, logger *slog.Logger) (string, error) {
				r := &SubprocessReviewer{Provider: "agy", Binary: bin, Model: "m", Effort: "high", LogDir: dir, SuppressStderr: true, Logger: logger}
				res, err := r.Review(context.Background(), prompt, dir)
				if err != nil {
					return "", err
				}
				return res.LogFile, nil
			},
		},
	}
	for _, role := range roles {
		t.Run(role.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("FIXTURE_PAYLOAD", role.payload)
			bin := writeFakeBinary(t, dir, "agy", "agy-prompt")
			var debug strings.Builder
			logger := slog.New(slog.NewTextHandler(&debug, &slog.HandlerOptions{Level: slog.LevelDebug}))
			logFile, err := role.run(bin, dir, logger)
			if err != nil {
				t.Fatalf("run: %v", err)
			}
			got, err := os.ReadFile(filepath.Join(dir, "received"))
			if err != nil || string(got) != prompt {
				t.Fatalf("prompt=%q err=%v", got, err)
			}
			transcript, err := os.ReadFile(logFile)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(debug.String(), "--sandbox") {
				t.Fatalf("debug log missing arguments: %s", debug.String())
			}
			if strings.Contains(debug.String()+string(transcript), "private-marker") {
				t.Fatal("prompt leaked into logged arguments")
			}
		})
	}
}

func TestClaudeAndCodexKeepPromptOnStdin(t *testing.T) {
	const prompt = "line one\n-p=not-an-arg 'q'"
	dir := t.TempDir()
	bin := writeFakeBinary(t, dir, "claude", "receive")

	if _, err := (&SubprocessCoder{Binary: bin, SuppressStderr: true}).Run(context.Background(), prompt, dir); err != nil {
		t.Fatalf("Run: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(dir, "received"))
	if err != nil || string(got) != prompt {
		t.Fatalf("stdin=%q err=%v", got, err)
	}

	inv := &harnessInvocation{provider: ProviderCodex, binary: "codex", args: []string{"exec", "-"}}
	cmd := harnessCommand(context.Background(), inv, prompt, dir).Command()
	if cmd.Stdin == nil || len(cmd.Args) != 3 {
		t.Fatalf("codex must read the prompt from stdin: args=%v", cmd.Args)
	}
}

func TestSubprocessCoderCodexOutputFileAndCleanup(t *testing.T) {
	cases := []struct {
		name     string
		payload  string
		toStdout bool
		wantErr  string
	}{
		{name: "output file", payload: `{"status":"success","prUrl":null,"branch":"feat/x","prTitle":"feat: x","prBody":"Closes #1","summary":"done"}`},
		{name: "stdout does not replace output file", payload: `{"status":"failed","prUrl":null,"branch":null,"prTitle":null,"prBody":null,"summary":"tests fail"}`, toStdout: true, wantErr: "missing final output file"},
		{name: "invalid payload still cleans up", payload: `{"status":"success","summary":"no prUrl"}`, wantErr: `"prUrl"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			record := filepath.Join(dir, "record.txt")
			t.Setenv("FIXTURE_PAYLOAD", tc.payload)
			t.Setenv("FIXTURE_STDOUT", strconv.FormatBool(tc.toStdout))
			binaryPath := writeFakeBinary(t, dir, "fake-codex", "codex-coder")
			c := &SubprocessCoder{Provider: "codex", Binary: binaryPath, SuppressStderr: true}
			res, err := c.Run(context.Background(), "implement", dir)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("expected error containing %s, got %v", tc.wantErr, err)
				}
			} else if err != nil {
				t.Fatalf("Run: %v", err)
			} else if res.Summary == "" {
				t.Fatalf("unexpected result: %+v", res)
			}

			rec, err := os.ReadFile(record)
			if err != nil {
				t.Fatalf("read record: %v", err)
			}
			lines := strings.Split(strings.TrimSpace(string(rec)), "\n")
			if len(lines) != 2 || lines[1] != "workspace-write" {
				t.Fatalf("unexpected record: %q", rec)
			}
			if _, err := os.Stat(filepath.Dir(lines[0])); !os.IsNotExist(err) {
				t.Errorf("codex temp dir should be removed, stat err=%v", err)
			}
		})
	}
}

func TestParseCoderOutputValidation(t *testing.T) {
	cases := []struct {
		name    string
		raw     string
		wantErr string
	}{
		{"error envelope with structured success", `{"type":"result","subtype":"error_during_execution","is_error":true,"structured_output":{"status":"success","prUrl":null,"summary":"ok"}}`, "error envelope"},
		{"is_error with direct success fields", `{"is_error":true,"status":"success","prUrl":null,"summary":"ok"}`, "error envelope"},
		{"error subtype without is_error", `{"type":"result","subtype":"error_max_turns","is_error":false,"structured_output":{"status":"success","prUrl":null,"summary":"ok"}}`, "error envelope"},
		{"is_error wrong type", `{"is_error":"false","status":"success","prUrl":null,"summary":"ok"}`, "is_error"},
		{"failed outer status with structured success", `{"type":"result","is_error":false,"status":"failed","structured_output":{"status":"success","prUrl":null,"summary":"ok"}}`, "failed envelope"},
		{"error outer status with structured success", `{"status":"error","structured_output":{"status":"success","prUrl":null,"summary":"ok"}}`, "failed envelope"},
		{"outer status wrong type", `{"status":1,"structured_output":{"status":"success","prUrl":null,"summary":"ok"}}`, "status must be a string"},
		{"structured and direct both present", `{"type":"result","is_error":false,"prUrl":"https://x/pull/1","structured_output":{"status":"success","prUrl":null,"summary":"ok"}}`, "contradictory"},
		{"structured with outer success and direct branch", `{"status":"success","branch":"feat/y","structured_output":{"status":"success","prUrl":null,"summary":"ok"}}`, "contradictory"},
		{"missing prUrl", `{"status":"success","summary":"ok"}`, `"prUrl"`},
		{"prUrl wrong type", `{"status":"success","prUrl":42,"summary":"ok"}`, `"prUrl"`},
		{"status wrong type", `{"status":true,"prUrl":null,"summary":"ok"}`, `"status"`},
		{"status null", `{"status":null,"prUrl":null,"summary":"ok"}`, `"status"`},
		{"invalid status", `{"status":"done","prUrl":null,"summary":"ok"}`, "invalid coder status"},
		{"missing summary", `{"status":"success","prUrl":null}`, `"summary"`},
		{"empty summary", `{"status":"success","prUrl":null,"summary":"  "}`, `"summary"`},
		{"branch wrong type", `{"status":"success","prUrl":null,"branch":7,"summary":"ok"}`, `"branch"`},
		{"structured_output not an object", `{"type":"result","structured_output":"oops"}`, "structured_output"},
		{"structured missing prUrl", `{"type":"result","is_error":false,"structured_output":{"status":"success","summary":"ok"}}`, `"prUrl"`},
		{"type error envelope with structured success", `{"type":"error","structured_output":{"status":"success","prUrl":null,"summary":"ok"}}`, "error envelope"},
		{"type error envelope with direct success", `{"type":" Error_Internal ","status":"success","prUrl":null,"summary":"ok"}`, "error envelope"},
		{"agy result envelope with failed outer status", `{"status":"failed","result":"{\"status\":\"success\",\"prUrl\":null,\"summary\":\"ok\"}"}`, "failed envelope"},
		{"nested result missing prUrl", `{"type":"result","is_error":false,"result":"done {\"status\":\"success\",\"summary\":\"ok\"}"}`, `"prUrl"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseCoderOutput([]byte(tc.raw))
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("expected error containing %q, got %v", tc.wantErr, err)
			}
		})
	}

	t.Run("agy envelope with outer status and structured coder status", func(t *testing.T) {
		for _, outer := range []string{"success", "SUCCESS", "completed"} {
			res, err := ParseCoderOutput([]byte(`{"status":"` + outer + `","is_error":false,"num_turns":3,"structured_output":{"status":"failed","prUrl":null,"branch":null,"summary":"checks fail"}}`))
			if err != nil {
				t.Fatalf("outer %q: ParseCoderOutput: %v", outer, err)
			}
			if res.Status != "failed" || res.Summary != "checks fail" || res.NumTurns != 3 {
				t.Errorf("outer %q: unexpected result: %+v", outer, res)
			}
		}
	})

	t.Run("agy envelope with outer status and coder payload in result", func(t *testing.T) {
		raw := `{"type":"result","status":"success","num_turns":2,"result":"Done.\n{\"status\":\"failed\",\"prUrl\":null,\"branch\":null,\"prTitle\":null,\"prBody\":null,\"summary\":\"checks fail\"}"}`
		res, err := ParseCoderOutput([]byte(raw))
		if err != nil {
			t.Fatalf("ParseCoderOutput: %v", err)
		}
		if res.Status != "failed" || res.Summary != "checks fail" || res.NumTurns != 2 {
			t.Errorf("unexpected result: %+v", res)
		}
	})

	t.Run("explicit null prUrl success is accepted", func(t *testing.T) {
		res, err := ParseCoderOutput([]byte(`{"type":"result","is_error":false,"structured_output":{"status":"success","prUrl":null,"branch":"feat/x","prTitle":null,"prBody":"Closes #1","summary":"ok"}}`))
		if err != nil {
			t.Fatalf("ParseCoderOutput: %v", err)
		}
		if res.PRUrl != nil || res.PRTitle != nil || res.PRBody == nil || *res.PRBody != "Closes #1" {
			t.Errorf("unexpected result: %+v", res)
		}
	})
}

func TestParseReviewOutputValidation(t *testing.T) {
	cases := []struct {
		name    string
		raw     string
		wantErr string
	}{
		{"approval in error envelope", `{"type":"result","subtype":"error_during_execution","is_error":true,"structured_output":{"verdict":"approve","summary":"ok","comments":[]}}`, "error envelope"},
		{"direct approval with is_error", `{"is_error":true,"verdict":"approve","summary":"ok","comments":[]}`, "error envelope"},
		{"approval with blocker", `{"verdict":"approve","summary":"ok","comments":[{"file":"a.go","line":1,"severity":"Blocker","comment":"bug"}]}`, "blocking"},
		{"approval with blocker in structured output", `{"type":"result","structured_output":{"verdict":"approve","summary":"ok","comments":[{"file":"a.go","line":1,"severity":"blocker","comment":"bug"}]}}`, "blocking"},
		{"approval in type error envelope", `{"type":"error","structured_output":{"verdict":"approve","summary":"ok","comments":[]}}`, "error envelope"},
		{"comment negative line", `{"verdict":"request_changes","summary":"x","comments":[{"file":"a","line":-1,"severity":"major","comment":"c"}]}`, `"line"`},
		{"comment blank severity", `{"verdict":"request_changes","summary":"x","comments":[{"file":"a","line":1,"severity":"  ","comment":"c"}]}`, `"severity"`},
		{"comment blank comment", `{"verdict":"request_changes","summary":"x","comments":[{"file":"a","line":1,"severity":"major","comment":" \t"}]}`, `"comment"`},
		{"approval missing summary", `{"verdict":"approve","comments":[]}`, `"summary"`},
		{"approval empty summary", `{"verdict":"approve","summary":"","comments":[]}`, `"summary"`},
		{"approval missing comments", `{"verdict":"approve","summary":"ok"}`, `"comments"`},
		{"null comments", `{"verdict":"approve","summary":"ok","comments":null}`, `"comments"`},
		{"comments wrong type", `{"verdict":"request_changes","summary":"x","comments":"fix it"}`, `"comments"`},
		{"comment missing file", `{"verdict":"request_changes","summary":"x","comments":[{"line":1,"severity":"major","comment":"c"}]}`, `"file"`},
		{"comment non-integer line", `{"verdict":"request_changes","summary":"x","comments":[{"file":"a","line":"1","severity":"major","comment":"c"}]}`, `"line"`},
		{"comment null element", `{"verdict":"request_changes","summary":"x","comments":[null]}`, "comments[0]"},
		{"verdict wrong type", `{"verdict":1,"summary":"x","comments":[]}`, `"verdict"`},
		{"structured and direct both present", `{"verdict":"approve","summary":"ok","comments":[],"structured_output":{"verdict":"request_changes","summary":"x","comments":[]}}`, "contradictory"},
		{"failed outer status with structured approval", `{"status":"failed","structured_output":{"verdict":"approve","summary":"ok","comments":[]}}`, "failed envelope"},
		{"failed outer status with direct approval", `{"status":"error","verdict":"approve","summary":"ok","comments":[]}`, "failed envelope"},
		{"nested result approval with blocker", `{"type":"result","result":"{\"verdict\":\"approve\",\"summary\":\"ok\",\"comments\":[{\"file\":\"a\",\"line\":2,\"severity\":\"blocker\",\"comment\":\"c\"}]}"}`, "blocking"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseReviewOutput([]byte(tc.raw))
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("expected error containing %q, got %v", tc.wantErr, err)
			}
			if reported := strings.HasSuffix(tc.wantErr, "envelope"); IsRejectedAnswer(err) == reported {
				t.Fatalf("rejected answer = %t for %v", !reported, err)
			}
		})
	}
}

func TestParseReviewOutputSeparatesUnreadableAndMissingAnswers(t *testing.T) {
	for raw, rejected := range map[string]bool{
		"":                   false,
		" \n":                false,
		"The change is fine": true,
		`{"verdict":`:        true,
		`{"type":"result","subtype":"success","is_error":false,"result":"The change is fine"}`:  true,
		`{"type":"result","subtype":"error_max_turns","is_error":true,"result":"out of turns"}`: false,
	} {
		if _, err := ParseReviewOutput([]byte(raw)); err == nil || IsRejectedAnswer(err) != rejected {
			t.Errorf("output %q: err = %v, want rejected = %t", raw, err, rejected)
		}
	}
}

func TestRejectedVerdictErrorBoundsReviewerText(t *testing.T) {
	long := strings.Repeat("x", 4096) + "\n"
	for name, res := range map[string]*ReviewResult{
		"verdict": {Verdict: "\n" + long},
		"finding": {Verdict: VerdictApprove, Comments: []ReviewComment{{File: "\n" + long, Severity: "\n" + long, Comment: "secret"}}},
	} {
		err := res.ValidateVerdict()
		if !IsRejectedAnswer(err) || len(err.Error()) > 512 || strings.ContainsAny(err.Error(), "\r\n") || strings.Contains(err.Error(), "secret") {
			t.Errorf("%s: unbounded or raw reviewer text in %q", name, err)
		}
	}
}

func TestUnreadableAnswerErrorBoundsReviewerText(t *testing.T) {
	long := strings.Repeat("x", 10000)
	for name, raw := range map[string]string{
		"type":           `{"type":"` + long + `","result":"fine"}`,
		"subtype":        `{"type":"result","subtype":"` + long + `","result":"fine"}`,
		"escaped type":   `{"type":"` + strings.Repeat(`\u0001`, 10000) + `"}`,
		"result":         `{"type":"result","result":"` + long + `"}`,
		"plain text":     long,
		"broken JSON":    `{"verdict":"` + long,
		"verdict":        `{"verdict":"` + long + `","summary":"s","comments":[]}`,
		"nested verdict": `{"type":"` + long + `","structured_output":{"verdict":"` + long + `","summary":"s","comments":[]}}`,
	} {
		_, err := ParseReviewOutput([]byte(raw))
		if !IsRejectedAnswer(err) || len(err.Error()) > maxRejectedAnswerLogSize+len("…") {
			t.Errorf("%s: rejected = %t, error of %d bytes", name, IsRejectedAnswer(err), len(fmt.Sprint(err)))
		}
	}
}

func TestParseReviewOutputFindingSeverities(t *testing.T) {
	for _, tc := range []struct {
		name       string
		severities []string
		approve    bool
		changes    bool
	}{
		{"empty array", nil, true, true},
		{"suggestion", []string{"suggestion"}, true, true},
		{"nit", []string{"nit"}, true, true},
		{"normalized nits", []string{" Nit ", "NIT", "suggestion"}, true, true},
		{"nit with a blocking finding", []string{"Nit", "minor"}, false, true},
		{"word that starts with nit", []string{"nitpick"}, false, true},
		{"normalized suggestions", []string{" SuGgEsTiOn ", "suggestion"}, true, true},
		{"critical", []string{"critical"}, false, true},
		{"major", []string{"major"}, false, true},
		{"minor", []string{"minor"}, false, true},
		{"legacy blocker", []string{"blocker"}, false, true},
		{"normalized major", []string{" MaJoR "}, false, true},
		{"high", []string{"high"}, false, true},
		{"lookalike severity", []string{"ſuggestion"}, false, true},
		{"unknown after suggestion", []string{"suggestion", "other"}, false, true},
		{"blank", []string{""}, false, false},
		{"whitespace", []string{"  "}, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			comments := make([]ReviewComment, 0, len(tc.severities))
			for _, severity := range tc.severities {
				comments = append(comments, ReviewComment{File: "a.go", Line: 3, Severity: severity, Comment: "finding"})
			}
			for verdict, valid := range map[string]bool{VerdictApprove: tc.approve, VerdictRequestChanges: tc.changes} {
				payload, err := json.Marshal(ReviewResult{Verdict: verdict, Summary: "review", Comments: comments})
				if err != nil {
					t.Fatal(err)
				}
				for format, raw := range map[string]string{
					"direct":     string(payload),
					"structured": fmt.Sprintf(`{"type":"result","structured_output":%s}`, payload),
					"result":     fmt.Sprintf(`{"type":"result","result":%q}`, payload),
				} {
					res, err := ParseReviewOutput([]byte(raw))
					if (err == nil) != valid || valid && (res.Verdict != verdict || len(res.Comments) != len(comments)) {
						t.Errorf("%s %s: result=%+v err=%v, want valid=%t", format, verdict, res, err, valid)
					}
					if IsRejectedAnswer(err) == valid {
						t.Errorf("%s %s: err=%v, want a rejected answer only for an invalid one", format, verdict, err)
					}
					if err != nil {
						continue
					}
					for i, c := range res.Comments {
						want := tc.severities[i]
						if IsSuggestionSeverity(want) {
							want = SeveritySuggestion
						}
						if c.Severity != want {
							t.Errorf("%s %s: severity %q became %q, want %q", format, verdict, tc.severities[i], c.Severity, want)
						}
					}
				}
			}
		})
	}
}

func TestCodexOptionalSettings(t *testing.T) {
	for _, tc := range []struct {
		model, effort string
		want          []string
	}{
		{"", "", []string{"-"}},
		{"gpt-5.4", "", []string{"--model", "gpt-5.4", "-"}},
		{"", "medium", []string{"-c", `model_reasoning_effort="medium"`, "-"}},
	} {
		args := codexExecArgs("read-only", "schema", "output", "/work", tc.model, tc.effort)
		got := args[len(args)-len(tc.want):]
		if strings.Join(got, "\x00") != strings.Join(tc.want, "\x00") || hasFlag(args, "-c") != (tc.effort != "") || hasFlag(args, "--model") != (tc.model != "") {
			t.Errorf("model=%q effort=%q: got %v, want suffix %v", tc.model, tc.effort, args, tc.want)
		}
	}
}

func TestCodexHostCommitRequiresExplicitSuccess(t *testing.T) {
	for _, tc := range []struct {
		name, payload         string
		wantCommit, wantError bool
	}{
		{"success", `{"status":"success","prUrl":null,"branch":"work/1","summary":"ok","files":["a.go"]}`, true, false},
		{"failed", `{"status":"failed","prUrl":null,"branch":"work/1","summary":"failed","files":["a.go"]}`, false, false},
		{"missing files", `{"status":"success","prUrl":null,"branch":"work/1","summary":"ok"}`, false, true},
		{"wrong branch", `{"status":"success","prUrl":null,"branch":"main","summary":"ok","files":["a.go"]}`, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("FIXTURE_PAYLOAD", tc.payload)
			t.Setenv("FIXTURE_STDOUT", "false")
			binaryPath := writeFakeBinary(t, dir, "codex", "codex-coder")
			calls := 0
			c := &SubprocessCoder{Provider: "codex", Binary: binaryPath, BeginEdits: func(context.Context, string) (string, func(context.Context, []string, string) error, error) {
				return "work/1", func(_ context.Context, files []string, _ string) error {
					calls++
					if len(files) != 1 || files[0] != "a.go" {
						t.Fatal(files)
					}
					return nil
				}, nil
			}}
			_, err := c.Run(context.Background(), "implement", dir)
			if (err != nil) != tc.wantError || (calls == 1) != tc.wantCommit {
				t.Fatalf("calls=%d err=%v", calls, err)
			}
		})
	}
}

func TestStreamedHostEdits(t *testing.T) {
	const payload = `{"status":"success","prUrl":null,"branch":"work/1","summary":"ok","files":["a.go"]}`
	for _, tc := range []struct {
		name, provider, output string
		success                bool
	}{
		{"claude structured", "claude", `{"type":"result","structured_output":` + payload + `}`, true},
		{"claude nested", "claude", `{"type":"result","result":` + strconv.Quote(payload) + `}`, true},
		{"nested with prose", "claude", `{"type":"result","result":` + strconv.Quote("Done.\n"+payload+"\nDone.") + `}`, true},
		{"agy nested", "agy", `{"event":"result","result":{"status":"success","result":` + strconv.Quote(payload) + `}}`, true},
		{"agy direct", "agy", `{"event":"result","result":` + payload + `}`, true},
		{"conflicting files", "claude", `{"type":"result","files":["other"],"structured_output":` + payload + `}`, false},
		{"duplicate key", "claude", `{"type":"result","structured_output":` + strings.Replace(payload, `"files":`, `"files":[],"files":`, 1) + `}`, false},
		{"missing files", "agy", `{"event":"result","result":{"status":"success","prUrl":null,"branch":"work/1","summary":"ok"}}`, false},
		{"multiple results", "claude", `{"type":"result","result":` + strconv.Quote(payload+payload) + `}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			bin := writeFakeBinary(t, dir, "peer", "claude-stream", tc.output+"\n")
			calls := 0
			c := SubprocessCoder{Provider: tc.provider, Binary: bin, BeginEdits: func(context.Context, string) (string, func(context.Context, []string, string) error, error) {
				return "work/1", func(_ context.Context, files []string, _ string) error {
					calls++
					if len(files) != 1 || files[0] != "a.go" {
						t.Fatal(files)
					}
					return nil
				}, nil
			}}
			_, err := c.Run(context.Background(), "implement", dir)
			if (err == nil) != tc.success || (calls == 1) != tc.success {
				t.Fatalf("calls=%d err=%v", calls, err)
			}
			args, err := os.ReadFile(filepath.Join(dir, "args"))
			if tc.provider == "claude" && (!strings.Contains(string(args), deniedEditTools) || !strings.Contains(string(args), editTools)) {
				t.Fatal("missing edit tool restrictions")
			}
			if err != nil || !strings.Contains(string(args), editSchema) {
				t.Fatalf("missing edit schema: %v", err)
			}
		})
	}
}

func TestConflictClaudeTools(t *testing.T) {
	coder := SubprocessCoder{EditOnly: true}
	args := strings.Join(coder.buildArgs(), " ")
	if !strings.Contains(args, "--allowedTools "+editTools) || !strings.Contains(args, "--disallowedTools "+deniedEditTools) {
		t.Fatal("conflict repair requires edit-only permissions")
	}
}

func TestClaudeRunsDenySchedulingTools(t *testing.T) {
	hostCommit := func(context.Context, string) (string, func(context.Context, []string, string) error, error) {
		return "", nil, nil
	}
	coders := map[string]*SubprocessCoder{
		"coder":          {},
		"custom tools":   {AllowedTools: "Read,Bash(*)"},
		"edit only":      {EditOnly: true},
		"host commit":    {BeginEdits: hostCommit},
		"edit only fix":  {EditOnly: true, AllowedTools: "Read,Edit"},
		"model override": {Model: "sonnet", Effort: "low"},
	}
	invocations := map[string][]string{}
	for name, coder := range coders {
		inv, err := coder.buildInvocation(t.TempDir())
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		invocations[name] = inv.args
	}
	inv, err := (&SubprocessReviewer{Provider: ProviderClaude}).buildInvocation(t.TempDir())
	if err != nil {
		t.Fatalf("reviewer: %v", err)
	}
	invocations["reviewer"] = inv.args

	for name, args := range invocations {
		i := slices.Index(args, "--disallowedTools")
		if i == -1 || i+1 == len(args) || slices.Index(args[i+1:], "--disallowedTools") != -1 {
			t.Errorf("%s: want exactly one --disallowedTools flag in %v", name, args)
			continue
		}
		denied := strings.Split(args[i+1], ",")
		for _, tool := range []string{"ScheduleWakeup", "CronCreate"} {
			if !slices.Contains(denied, tool) {
				t.Errorf("%s: %s is not denied in %q", name, tool, args[i+1])
			}
		}
	}
}

func TestEditOnlyClaudeRunsKeepDeniedGitCommands(t *testing.T) {
	gitCommands := []string{
		"Bash(git add *)", "Bash(git mv *)", "Bash(git rm *)", "Bash(git commit *)", "Bash(git push *)",
		"Bash(git checkout *)", "Bash(git switch *)", "Bash(git reset *)", "Bash(git merge *)",
	}
	hostCommit := func(context.Context, string) (string, func(context.Context, []string, string) error, error) {
		return "", nil, nil
	}
	for name, coder := range map[string]*SubprocessCoder{
		"edit only":   {EditOnly: true},
		"host commit": {BeginEdits: hostCommit},
	} {
		args := coder.buildArgs()
		i := slices.Index(args, "--disallowedTools")
		if i == -1 || i+1 == len(args) {
			t.Fatalf("%s: missing --disallowedTools in %v", name, args)
		}
		denied := strings.Split(args[i+1], ",")
		for _, command := range gitCommands {
			if !slices.Contains(denied, command) {
				t.Errorf("%s: %s is not denied in %q", name, command, args[i+1])
			}
		}
	}

	args := (&SubprocessCoder{}).buildArgs()
	i := slices.Index(args, "--disallowedTools")
	if i == -1 || i+1 == len(args) || args[i+1] != deniedSchedulingTools {
		t.Errorf("pull request coder must deny only scheduling tools: %v", args)
	}
}
