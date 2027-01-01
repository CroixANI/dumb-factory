package runner

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

//go:embed testdata/agy-nested-metrics.jsonl
var agyNestedMetricsJSONL string

//go:embed testdata/codex-usage.jsonl
var codexUsageJSONL string

//go:embed testdata/agy-tool-fields.jsonl
var agyToolFieldsJSONL string

//go:embed testdata/claude-unexpected-message.jsonl
var claudeUnexpectedMessageJSONL string

//go:embed testdata/codex-final-output.jsonl
var codexFinalOutputJSONL string

func parseStream[T any](dec streamDecoder, raw string, parse func([]byte) (T, error)) (T, error) {
	return parseStreamWithLimit(dec, raw, parse, harnessLineLimit)
}

func parseStreamWithLimit[T any](dec streamDecoder, raw string, parse func([]byte) (T, error), limit int) (T, error) {
	var zero T
	s := &lineSplitter{limit: limit, dec: dec}
	for i := 0; i < len(raw); i += 7 {
		end := min(i+7, len(raw))
		_, _ = s.Write([]byte(raw[i:end]))
	}
	s.flush()
	payload, legacy, err := dec.result()
	if err != nil {
		return zero, err
	}
	if legacy {
		payload = []byte(raw)
	}
	return parse(payload)
}

type progressRecorder struct {
	mu      sync.Mutex
	updates []Progress
}

func (p *progressRecorder) record(u Progress) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.updates = append(p.updates, u)
}

func (p *progressRecorder) labels() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []string
	for _, u := range p.updates {
		out = append(out, u.Label)
	}
	return out
}

//go:embed testdata/claude-mixed-stream.jsonl
var claudeStream string

func TestClaudeStreamUsesTerminalResult(t *testing.T) {
	rec := &progressRecorder{}
	dec := &claudeDecoder{progress: &progressEmitter{fn: rec.record, role: "coder", provider: ProviderClaude}}
	res, err := parseStream(dec, claudeStream, ParseCoderOutput)
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "success" || res.Summary != "done" || res.SessionID != "s1" || res.DurationMS != 1500 {
		t.Fatalf("unexpected result: %+v", res)
	}
	m := res.Metrics
	if m.NumTurns == nil || *m.NumTurns != 3 || m.CostUSD == nil || *m.CostUSD != 0.25 ||
		m.InputTokens == nil || *m.InputTokens != 115 || m.OutputTokens == nil || *m.OutputTokens != 42 {
		t.Fatalf("unexpected metrics: %+v", m)
	}
	if res.NumTurns != 3 || res.CostUSD != 0.25 {
		t.Fatalf("legacy metrics not mirrored: %+v", res)
	}
	got := strings.Join(rec.labels(), "|")
	if got != "started|responding|tool Bash|responding" {
		t.Fatalf("progress labels = %q", got)
	}
	for _, u := range rec.updates {
		if strings.Contains(u.Label, "secret-arg") || u.Role != "coder" || u.Provider != ProviderClaude || u.At.IsZero() {
			t.Fatalf("unexpected update %+v", u)
		}
	}
	if last := rec.updates[len(rec.updates)-1]; last.Turn != 2 {
		t.Fatalf("turn = %d, want 2 (same message id must not add a turn)", last.Turn)
	}
}

func TestClaudeStreamFailsClosed(t *testing.T) {
	result := `{"type":"result","is_error":false,"structured_output":{"verdict":"approve","summary":"ok","comments":[]}}`
	progress := `{"type":"assistant","message":{"id":"m1","content":[{"type":"text","text":"{\"verdict\":\"approve\",\"summary\":\"x\",\"comments\":[]}"}]}}`
	for name, raw := range map[string]string{
		"progress only":    progress,
		"duplicate result": result + "\n" + result,
		"error result":     `{"type":"result","subtype":"error_max_turns","is_error":true,"structured_output":{"verdict":"approve","summary":"ok","comments":[]}}`,
		"malformed result": progress + "\n" + result[:len(result)-2],
		"invalid payload":  strings.Replace(result, "approve", "maybe", 1),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := parseStream(&claudeDecoder{}, raw, ParseReviewOutput); err == nil {
				t.Fatal("accepted invalid stream")
			}
		})
	}
}

func TestClaudeStreamOversizedLines(t *testing.T) {
	const limit = 256
	big := `{"type":"assistant","message":{"id":"m1","content":[{"type":"text","text":"` + strings.Repeat("x", 1000) + `"}]}}`
	result := `{"type":"result","is_error":false,"structured_output":{"verdict":"approve","summary":"ok","comments":[]}}`

	res, err := parseStreamWithLimit(&claudeDecoder{}, big+"\n"+result+"\n", ParseReviewOutput, limit)
	if err != nil || res.Verdict != VerdictApprove {
		t.Fatalf("oversized progress must not hide a later result: res=%+v err=%v", res, err)
	}

	bigResult := strings.Replace(result, `"ok"`, `"`+strings.Repeat("y", 1000)+`"`, 1)
	_, err = parseStreamWithLimit(&claudeDecoder{}, big+"\n"+bigResult, ParseReviewOutput, limit)
	if !errors.Is(err, errOutputTooLarge) || !errors.Is(err, errNoTerminalResult) {
		t.Fatalf("oversized terminal record must fail closed, got %v", err)
	}
}

func TestMissingMetricsStayUnknown(t *testing.T) {
	res, err := ParseReviewOutput([]byte(`{"type":"result","is_error":false,"structured_output":{"verdict":"approve","summary":"ok","comments":[]}}`))
	if err != nil {
		t.Fatal(err)
	}
	if res.Metrics != (Metrics{}) {
		t.Fatalf("missing metrics must stay nil: %+v", res.Metrics)
	}

	res, err = ParseReviewOutput([]byte(`{"type":"result","total_cost_usd":0,"num_turns":0,"usage":{"input_tokens":0},"structured_output":{"verdict":"approve","summary":"ok","comments":[]}}`))
	if err != nil {
		t.Fatal(err)
	}
	m := res.Metrics
	if m.CostUSD == nil || *m.CostUSD != 0 || m.NumTurns == nil || *m.NumTurns != 0 || m.InputTokens == nil || *m.InputTokens != 0 {
		t.Fatalf("measured zeros must be present: %+v", m)
	}
	if m.OutputTokens != nil {
		t.Fatalf("unreported output tokens must stay unknown: %+v", m)
	}

	res, err = ParseReviewOutput([]byte(`{"type":"result","total_cost_usd":"free","num_turns":-1,"usage":{"input_tokens":null,"output_tokens":1.5},"structured_output":{"verdict":"approve","summary":"ok","comments":[]}}`))
	if err != nil {
		t.Fatalf("invalid optional metrics must not fail a valid result: %v", err)
	}
	if res.Metrics != (Metrics{}) {
		t.Fatalf("invalid metrics must be unknown: %+v", res.Metrics)
	}
}

func TestAgyStreamProgressAndNestedMetrics(t *testing.T) {
	rec := &progressRecorder{}
	raw := agyNestedMetricsJSONL
	res, err := parseStream(&agyDecoder{progress: &progressEmitter{fn: rec.record}}, raw, ParseCoderOutput)
	if err != nil {
		t.Fatal(err)
	}
	m := res.Metrics
	if res.Status != "success" || m.NumTurns == nil || *m.NumTurns != 4 || *m.CostUSD != 0.5 || *m.InputTokens != 7 || *m.OutputTokens != 3 {
		t.Fatalf("unexpected result %+v metrics %+v", res, m)
	}
	if got := strings.Join(rec.labels(), "|"); got != "init|tool_call read_file|message" {
		t.Fatalf("labels = %q", got)
	}
}

func TestAgyStreamOversizedRecords(t *testing.T) {
	const limit = 256
	good := `{"event":"result","result":{"status":"SUCCESS","structured_output":{"verdict":"approve","summary":"ok","comments":[]}}}`
	big := `{"event":"message","text":"` + strings.Repeat("x", 1000) + `"}`
	if _, err := parseStreamWithLimit(&agyDecoder{}, big+"\n"+good, ParseReviewOutput, limit); err != nil {
		t.Fatalf("oversized progress must not hide the result: %v", err)
	}
	if _, err := parseStreamWithLimit(&agyDecoder{}, good+"\n"+big, ParseReviewOutput, limit); err == nil {
		t.Fatal("oversized record after the result must fail")
	}
	bigGood := strings.Replace(good, `"ok"`, `"`+strings.Repeat("y", 1000)+`"`, 1)
	if _, err := parseStreamWithLimit(&agyDecoder{allowLegacy: true}, bigGood, ParseReviewOutput, limit); !errors.Is(err, errOutputTooLarge) ||
		!errors.Is(err, errNoTerminalResult) || !strings.Contains(err.Error(), "larger than 256 bytes") {
		t.Fatalf("oversized terminal result must fail closed, got %v", err)
	}
}

func TestAgyLegacyEnvelopeOnlyWithoutStreamEvents(t *testing.T) {
	legacy := `{"status":"success","num_turns":2,"structured_output":{"verdict":"approve","summary":"ok","comments":[]}}`
	res, err := parseStream(&agyDecoder{allowLegacy: true}, legacy, ParseReviewOutput)
	if err != nil || res.Metrics.NumTurns == nil || *res.Metrics.NumTurns != 2 {
		t.Fatalf("legacy envelope: res=%+v err=%v", res, err)
	}
	if _, err := parseStream(&agyDecoder{}, legacy, ParseReviewOutput); err == nil {
		t.Fatal("stdin stream mode must require a result event")
	}
	mixed := `{"event":"init"}` + "\n" + legacy
	if _, err := parseStream(&agyDecoder{allowLegacy: true}, mixed, ParseReviewOutput); err == nil {
		t.Fatal("a stream with events must not fall back to a legacy envelope")
	}
}

func TestCodexDecoderUsageAndFailures(t *testing.T) {
	rec := &progressRecorder{}
	dec := &codexDecoder{progress: &progressEmitter{fn: rec.record}}
	raw := codexUsageJSONL
	s := &lineSplitter{limit: harnessLineLimit, dec: dec}
	_, _ = s.Write([]byte(raw))
	s.flush()
	if _, _, err := dec.result(); err != nil {
		t.Fatal(err)
	}
	m := dec.metrics()
	if m.InputTokens == nil || *m.InputTokens != 100 || m.OutputTokens == nil || *m.OutputTokens != 9 || m.CostUSD != nil || m.NumTurns != nil {
		t.Fatalf("metrics = %+v", m)
	}
	if got := strings.Join(rec.labels(), "|"); got != "turn started|command execution|agent message" {
		t.Fatalf("labels = %q", got)
	}

	dec = &codexDecoder{}
	_, _ = (&lineSplitter{limit: harnessLineLimit, dec: dec}).Write([]byte(`{"type":"turn.started"}` + "\n" + `{"type":"turn.completed"}` + "\n"))
	if m := dec.metrics(); m != (Metrics{}) {
		t.Fatalf("missing usage must stay unknown: %+v", m)
	}
	_, _ = (&lineSplitter{limit: harnessLineLimit, dec: dec}).Write([]byte(`{"type":"turn.failed","error":{"message":"x"}}` + "\n"))
	if _, _, err := dec.result(); err == nil {
		t.Fatal("failed turn must fail closed")
	}
}

const oversizedCodexLimit = 256

func codexLongError() string {
	return `"error":{"message":"` + strings.Repeat(`x\",}{[`, 200) + `"}`
}

func codexFailedTurnAfterLongError() string {
	return `{` + codexLongError() + `,"type":"turn.failed"}`
}

func codexStreamError(raw string, chunk int) error {
	dec := &codexDecoder{}
	s := &lineSplitter{limit: oversizedCodexLimit, dec: dec}
	for i := 0; i < len(raw); i += chunk {
		_, _ = s.Write([]byte(raw[i:min(i+chunk, len(raw))]))
	}
	s.flush()
	_, _, err := dec.result()
	return err
}

func TestCodexDecoderOversizedRecords(t *testing.T) {
	completed := `{"type":"turn.completed","usage":{"input_tokens":5,"output_tokens":1}}`
	progress := `{"type":"item.completed","item":{"type":"command_execution","aggregated_output":"` + strings.Repeat("y", 1000) + `"}}`
	failedBefore := `{"type":"turn.failed",` + codexLongError() + `}`
	failedAfter := codexFailedTurnAfterLongError()
	for _, tc := range []struct {
		name, stream, wantErr string
	}{
		{"ordinary success", codexUsageJSONL, ""},
		{"oversized progress", progress + "\n" + completed, ""},
		{"oversized plain text", strings.Repeat("z", 1000) + "\n" + completed, ""},
		{"normal failure", `{"type":"turn.failed","error":{"message":"boom"}}` + "\n" + completed, "failed turn"},
		{"failure before long field", failedBefore, "failed turn"},
		{"failure after long field", failedAfter, "failed turn"},
		{"later success", failedAfter + "\n" + progress + "\n" + completed + "\n", "failed turn"},
		{"escaped discriminator", strings.Replace(failedAfter, `"type"`, `"TYpE"`, 1), "failed turn"},
		{"duplicate discriminator", strings.Replace(failedAfter, `{`, `{"type":"turn.completed",`, 1), "larger than 256 bytes"},
		{"untyped object", `{` + codexLongError() + `}`, "larger than 256 bytes"},
		{"truncated record", strings.TrimSuffix(failedAfter, `"type":"turn.failed"}`), "larger than 256 bytes"},
	} {
		for _, chunk := range []int{1, 7, len(tc.stream)} {
			t.Run(fmt.Sprintf("%s/%d", tc.name, chunk), func(t *testing.T) {
				err := codexStreamError(tc.stream, chunk)
				switch {
				case tc.wantErr == "" && err != nil:
					t.Fatalf("unexpected error: %v", err)
				case tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)):
					t.Fatalf("err = %v, want %q", err, tc.wantErr)
				case err != nil && strings.Contains(err.Error(), "xxx"):
					t.Fatalf("error repeats the skipped payload: %v", err)
				}
			})
		}
	}
}

func TestSubprocessCodexOversizedFailedTurnWithOutputFile(t *testing.T) {
	events := `{"type":"turn.started"}` + "\n" + codexFailedTurnAfterLongError() + "\n" + `{"type":"turn.completed","usage":{"input_tokens":5}}`
	execution := harnessExecution{limits: harnessLimits{line: oversizedCodexLimit}}
	for _, tc := range []struct {
		name, output string
		run          func(dir, binary string) (any, error)
	}{
		{"coder", `{"status":"success","prUrl":null,"branch":"feat/x","prTitle":"feat: x","prBody":"Closes #1","summary":"done"}`,
			func(dir, binary string) (any, error) {
				c := &SubprocessCoder{Provider: "codex", Binary: binary, LogDir: dir, SuppressStderr: true, execution: execution}
				return c.Run(context.Background(), "p", dir)
			}},
		{"reviewer", `{"verdict":"approve","summary":"ok","comments":[]}`,
			func(dir, binary string) (any, error) {
				r := &SubprocessReviewer{Provider: "codex", Binary: binary, LogDir: dir, SuppressStderr: true, execution: execution}
				return r.Review(context.Background(), "p", dir)
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("FIXTURE_EVENTS", events)
			t.Setenv("FIXTURE_OUTPUT", tc.output)
			binary := writeFakeBinary(t, dir, "codex", "codex-stream")
			res, err := tc.run(dir, binary)
			if err == nil || !strings.Contains(err.Error(), "failed turn") {
				t.Fatalf("accepted a failed turn: res=%+v err=%v", res, err)
			}
		})
	}
}

func TestSanitizeProgressLabel(t *testing.T) {
	if got := sanitizeProgressLabel("tool \x1b[31mBash\n\t x\u200b"); got != "tool [31mBash x" {
		t.Fatalf("got %q", got)
	}
	if got := sanitizeProgressLabel(strings.Repeat("é", 100)); len(got) > progressLabelLimit {
		t.Fatalf("label too long: %d", len(got))
	}
	full := strings.Repeat("a", progressLabelLimit)
	if got := sanitizeProgressLabel(full + " b"); got != full {
		t.Fatalf("boundary word: got %q (len %d)", got, len(got))
	}
	almost := strings.Repeat("a", progressLabelLimit-2)
	if got := sanitizeProgressLabel(almost + " é"); got != almost {
		t.Fatalf("boundary multi-byte rune: got %q (len %d)", got, len(got))
	}
}

func TestAgyStreamIgnoresNonStringToolFields(t *testing.T) {
	rec := &progressRecorder{}
	raw := agyToolFieldsJSONL
	if _, err := parseStream(&agyDecoder{progress: &progressEmitter{fn: rec.record}}, raw, ParseReviewOutput); err != nil {
		t.Fatalf("non-string progress fields must not fail the stream: %v", err)
	}
	if got := strings.Join(rec.labels(), "|"); got != "tool_call|tool_call write_file" {
		t.Fatalf("labels = %q", got)
	}
}

func TestClaudeStreamResultWithUnexpectedMessageShape(t *testing.T) {
	raw := claudeUnexpectedMessageJSONL
	if _, err := parseStream(&claudeDecoder{}, raw, ParseReviewOutput); err != nil {
		t.Fatalf("result with unexpected message field must still parse: %v", err)
	}
}

func TestProgressEmitterDeduplicates(t *testing.T) {
	rec := &progressRecorder{}
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	e := &progressEmitter{fn: rec.record, role: "reviewer", provider: ProviderCodex, now: func() time.Time { return at }}
	e.emit("a", 1)
	e.emit("a", 1)
	e.emit("", 1)
	e.emit("a", 2)
	if len(rec.updates) != 2 || rec.updates[1].Turn != 2 || !rec.updates[0].At.Equal(at) {
		t.Fatalf("updates = %+v", rec.updates)
	}
	var nilEmitter *progressEmitter
	nilEmitter.emit("x", 1)
}

func TestSubprocessClaudeStreamProgressAndTranscript(t *testing.T) {
	dir := t.TempDir()
	logDir := filepath.Join(dir, "logs")
	binaryPath := writeFakeBinary(t, dir, "claude", "claude-stream", claudeStream)
	rec := &progressRecorder{}
	c := &SubprocessCoder{Binary: binaryPath, LogDir: logDir, RunLabel: "issue-1", SuppressStderr: true, OnProgress: rec.record}
	res, err := c.Run(context.Background(), "prompt", dir)
	if err != nil {
		t.Fatal(err)
	}
	if res.Metrics.InputTokens == nil || *res.Metrics.InputTokens != 115 || len(rec.labels()) == 0 {
		t.Fatalf("res=%+v progress=%v", res, rec.labels())
	}
	args, _ := os.ReadFile(filepath.Join(dir, "args"))
	if !strings.Contains(string(args), "--output-format\nstream-json\n--verbose\n") {
		t.Fatalf("missing stream-json args: %s", args)
	}
	log, err := os.ReadFile(res.LogFile)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"not json at all", `"tool_use","name":"Bash"`, `"type":"result"`} {
		if !strings.Contains(string(log), want) {
			t.Errorf("transcript lost raw record %q", want)
		}
	}
}

func TestSubprocessReviewerClaudeMalformedTerminalKeepsTranscript(t *testing.T) {
	dir := t.TempDir()
	logDir := filepath.Join(dir, "logs")
	binaryPath := writeFakeBinary(t, dir, "claude", "malformed-review")
	r := &SubprocessReviewer{Binary: binaryPath, LogDir: logDir, SuppressStderr: true}
	if _, err := r.Review(context.Background(), "p", dir); err == nil {
		t.Fatal("malformed terminal result must fail")
	}
	entries, err := os.ReadDir(logDir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("transcript entries=%v err=%v", entries, err)
	}
	data, _ := os.ReadFile(filepath.Join(logDir, entries[0].Name()))
	if !strings.Contains(string(data), "marker-progress") || !strings.Contains(string(data), "parse_err:") {
		t.Fatalf("transcript must preserve raw output and parse error:\n%s", data)
	}
}

func TestSubprocessAgyCoderLargeStdinStream(t *testing.T) {
	dir := t.TempDir()
	binaryPath := writeFakeBinary(t, dir, "agy", "agy-stream-coder")
	prompt := "marker-secret\n" + strings.Repeat("issue body line\n", 10000)
	rec := &progressRecorder{}
	c := &SubprocessCoder{Provider: "agy", Binary: binaryPath, LogDir: dir, SuppressStderr: true, OnProgress: rec.record}
	res, err := c.Run(context.Background(), prompt, dir)
	if err != nil {
		t.Fatal(err)
	}
	if res.Metrics.OutputTokens == nil || *res.Metrics.OutputTokens != 5 || res.Metrics.InputTokens != nil || res.Metrics.CostUSD != nil {
		t.Fatalf("metrics = %+v", res.Metrics)
	}
	args, _ := os.ReadFile(filepath.Join(dir, "args"))
	for _, want := range []string{"--output-format\nstream-json\n", "--input-format\nstream-json\n", "-p=\n", "--mode\naccept-edits\n"} {
		if !strings.Contains(string(args), want) {
			t.Errorf("missing argument %q", want)
		}
	}
	if strings.Contains(string(args), "marker-secret") {
		t.Fatal("prompt leaked into arguments")
	}
	input, _ := os.ReadFile(filepath.Join(dir, "input"))
	if !strings.Contains(string(input), `"event":"user"`) || strings.Count(string(input), "\n") != 1 {
		t.Fatalf("expected one stream-json user turn, got %d bytes", len(input))
	}
	if got := strings.Join(rec.labels(), "|"); got != "init" {
		t.Fatalf("labels = %q", got)
	}
}

func TestSubprocessCodexJSONLWithOutputFile(t *testing.T) {
	cases := []struct {
		name, events, file, wantErr string
	}{
		{name: "final output file", events: codexFinalOutputJSONL, file: `{"verdict":"approve","summary":"ok","comments":[]}`},
		{name: "progress without output file", events: `{"type":"item.completed","item":{"type":"agent_message","text":"{\"verdict\":\"approve\",\"summary\":\"ok\",\"comments\":[]}"}}`, wantErr: "missing final output file"},
		{name: "failed turn", events: `{"type":"turn.failed","error":{"message":"boom"}}`, file: `{"verdict":"approve","summary":"ok","comments":[]}`, wantErr: "failed turn"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("FIXTURE_EVENTS", tc.events)
			t.Setenv("FIXTURE_OUTPUT", tc.file)
			binaryPath := writeFakeBinary(t, dir, "codex", "codex-stream")
			rec := &progressRecorder{}
			now := time.Unix(100, 0)
			r := &SubprocessReviewer{
				Provider: "codex", Binary: binaryPath, LogDir: dir, SuppressStderr: true, OnProgress: rec.record,
				execution: harnessExecution{now: func() time.Time {
					now = now.Add(time.Second)
					return now
				}},
			}
			res, err := r.Review(context.Background(), "p", dir)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("expected %q, got res=%+v err=%v", tc.wantErr, res, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			m := res.Metrics
			if res.Verdict != VerdictApprove || m.InputTokens == nil || *m.InputTokens != 20 || *m.OutputTokens != 4 || m.CostUSD != nil || m.NumTurns != nil {
				t.Fatalf("res=%+v metrics=%+v", res, m)
			}
			if !equalPtr(m.CommandTime, &CommandTime{TestsMS: 1000, TestCommands: 1}) {
				t.Fatalf("command time = %+v, want one test taking a second", m.CommandTime)
			}
			if len(rec.labels()) != 3 {
				t.Fatalf("labels = %v", rec.labels())
			}
			log, _ := os.ReadFile(res.LogFile)
			if !strings.Contains(string(log), "turn.completed") || !strings.Contains(string(log), "--- OUTPUT FILE ---") {
				t.Fatalf("transcript incomplete:\n%s", log)
			}
		})
	}
}

func TestRunHarnessLargeStreamsUseIndependentLimits(t *testing.T) {
	dir := t.TempDir()
	writeHarnessData(t, dir, "success.json", coderSuccessJSON+"\n")
	binaryPath := writeFakeBinary(t, dir, "claude", "large-streams")
	for _, tc := range []struct {
		name        string
		limits      harnessLimits
		skipsResult bool
	}{
		{"valid terminal result", harnessLimits{output: 4096, diagnostic: 24, line: 512}, false},
		{"oversized terminal result", harnessLimits{output: 1024, diagnostic: 16, line: len(coderSuccessJSON) - 1}, true},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			rec := &progressRecorder{}
			inv := &harnessInvocation{provider: ProviderClaude, binary: binaryPath}
			opts := harnessOptions{role: "coder", logDir: t.TempDir(), suppressStderr: true, progress: rec.record,
				execution: harnessExecution{limits: tc.limits}}
			t.Parallel()

			run := runHarness(context.Background(), inv, "p", dir, opts)
			res, parseErr := parseHarnessOutput(run, ParseCoderOutput)
			path := run.finish(parseErr)
			if run.runErr != nil {
				t.Fatal(run.runErr)
			}
			if tc.skipsResult {
				want := fmt.Sprintf("larger than %d bytes", tc.limits.line)
				if !errors.Is(parseErr, errOutputTooLarge) || !errors.Is(parseErr, errNoTerminalResult) || !strings.Contains(parseErr.Error(), want) {
					t.Fatalf("err = %v, want oversized terminal result with %q", parseErr, want)
				}
			} else if parseErr != nil || res.Summary != "done" {
				t.Fatalf("res=%+v err=%v", res, parseErr)
			}
			if len(run.stdout) != tc.limits.output {
				t.Errorf("stdout capture = %d bytes, want %d", len(run.stdout), tc.limits.output)
			}
			if len(run.stderr) != tc.limits.diagnostic || !strings.HasSuffix(string(run.stderr), "diagnostics\n") {
				t.Errorf("stderr tail = %q, want %d bytes ending with diagnostics", run.stderr, tc.limits.diagnostic)
			}
			if n := len(rec.labels()); n != 500 {
				t.Errorf("progress updates = %d, want 500", n)
			}
			data, err := os.ReadFile(path)
			if err != nil || !strings.Contains(string(data), strings.Repeat("x", 2000)) ||
				!strings.Contains(string(data), `"id":"m499"`) || !strings.Contains(string(data), coderSuccessJSON) {
				t.Fatalf("transcript must keep skipped, progress and terminal records (err=%v)", err)
			}
		})
	}
}

func TestRunHarnessPartialLimitsPreserveStreamDecoding(t *testing.T) {
	const progress = `{"type":"system","subtype":"init"}` + "\n"
	const stdout = progress + coderSuccessJSON + "\n"
	const stderr = "first diagnostic\nlast diagnostic\n"
	dir := t.TempDir()
	binaryPath := writeFakeBinary(t, dir, "claude", "streams", stdout, stderr)

	for _, tc := range []struct {
		name   string
		limits harnessLimits
		stdout string
		stderr string
	}{
		{"stdout only", harnessLimits{output: len(progress), diagnostic: -1}, progress, stderr},
		{"diagnostics only", harnessLimits{line: -1, diagnostic: 5}, stdout, "stic\n"},
		{"line only", harnessLimits{output: -1, line: len(coderSuccessJSON)}, stdout, stderr},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec := &progressRecorder{}
			inv := &harnessInvocation{provider: ProviderClaude, binary: binaryPath}
			opts := harnessOptions{role: "coder", suppressStderr: true, progress: rec.record,
				execution: harnessExecution{limits: tc.limits}}
			run := runHarness(context.Background(), inv, "p", dir, opts)
			res, parseErr := parseHarnessOutput(run, ParseCoderOutput)
			run.finish(parseErr)
			if run.runErr != nil || parseErr != nil || res.Summary != "done" {
				t.Fatalf("run error = %v, parse error = %v, result = %+v", run.runErr, parseErr, res)
			}
			if got := strings.Join(rec.labels(), ","); got != "started" {
				t.Errorf("progress = %q, want started", got)
			}
			if string(run.stdout) != tc.stdout || string(run.stderr) != tc.stderr {
				t.Errorf("capture = (%q, %q), want (%q, %q)", run.stdout, run.stderr, tc.stdout, tc.stderr)
			}
		})
	}
}

func TestOversizedReviewRecordAcrossWrites(t *testing.T) {
	const limit = 192
	for _, provider := range []string{ProviderClaude, ProviderAntigravity} {
		key := "type"
		body := `"structured_output":{"verdict":"approve","summary":"ok","comments":[]}`
		if provider == ProviderAntigravity {
			key = "event"
			body = `"result":{"status":"SUCCESS",` + body + `}`
		}
		result := fmt.Sprintf(`{"%s":"result",%s}`, key, body)
		prefix := `{"data":[{"type":"result","event":"result","text":"` + strings.Repeat(`x\",}`, 80) + `"}],`
		big := prefix + strings.TrimPrefix(strings.Replace(result, "approve", "request_changes", 1), "{")
		progress := prefix + fmt.Sprintf(`"%s":"message"}`, key)
		duplicate := strings.Replace(progress, "{", fmt.Sprintf(`{"%s":"result",`, key), 1)
		for _, tc := range []struct {
			name, stream string
			wantApprove  bool
		}{
			{"request then approve", big + "\n" + result, false},
			{"approve then request", result + "\n" + big, false},
			{"duplicate approval", strings.Replace(big, "request_changes", "approve", 1) + "\n" + result, false},
			{"duplicate discriminator", duplicate + "\n" + result, false},
			{"unidentified object", prefix + `"other":true}` + "\n" + result, false},
			{"progress then approve", progress + "\n" + result, true},
		} {
			t.Run(provider+"/"+tc.name, func(t *testing.T) {
				dec := newStreamDecoder(&harnessInvocation{provider: provider}, nil, nil, nil)
				res, err := parseStreamWithLimit(dec, tc.stream, ParseReviewOutput, limit)
				if tc.wantApprove {
					if err != nil || res.Verdict != VerdictApprove {
						t.Fatalf("verdict = %v, error = %v", res, err)
					}
				} else if err == nil {
					t.Fatalf("accepted ambiguous stream: %+v", res)
				}
			})
		}
	}
}
