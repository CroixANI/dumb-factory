package limits

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/runner"
	"dumb-factory/internal/store"
	"dumb-factory/internal/testcmd"
)

const (
	claudeFreeResult = `{"type":"result","subtype":"success","is_error":false,"num_turns":0,"total_cost_usd":0}`
	claudeSession    = `{"kind":"session","percent":12,"resets_at":"2026-12-27T14:30:00+00:00"}`
	claudeWeekly     = `{"kind":"weekly_all","percent":34,"resets_at":"2027-01-01T01:00:00+00:00"}`
)

var (
	claudeSessionReset = time.Date(2026, 12, 27, 14, 30, 0, 0, time.UTC)
	claudeWeeklyReset  = time.Date(2027, 1, 1, 1, 0, 0, 0, time.UTC)
)

func claudeReport(limits ...string) string {
	return fmt.Sprintf(`{"type":"assistant","usage_report":{"rate_limits":{"limits":[%s]}}}`, strings.Join(limits, ","))
}

func claudeAnswer(records ...string) string { return strings.Join(records, "\n") + "\n" }

func claudeEntry(windows ...store.LimitWindow) store.ProviderLimits {
	return store.ProviderLimits{Source: "claude_usage", Windows: windows}
}

func installClaude(t *testing.T, answer string) Program {
	t.Helper()
	return Program{Binary: testcmd.Install(t, filepath.Join(t.TempDir(), "claude"), "claude", answer)}
}

func boundedRead(t *testing.T, program Program) ([]store.ProviderLimits, Reason) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), patience)
	defer cancel()
	got, reason := readClaude(ctx, program)
	if ctx.Err() != nil {
		t.Fatal("the read did not end by itself")
	}
	return got, reason
}

func TestClaudeReadsLimits(t *testing.T) {
	sessionReset, weeklyReset := claudeSessionReset.Unix(), claudeWeeklyReset.Unix()
	fromFixture := usedWindow(store.LimitWindowWeekly, 34, weeklyReset)
	halfSecond := claudeWeeklyReset.Add(500 * time.Millisecond)
	fromFixture.ResetsAt = &halfSecond
	unknownShare := usedWindow(store.LimitWindow5h, 0, sessionReset)
	unknownShare.UsedPercent = nil
	withSession := func(fields string) string {
		return claudeAnswer(claudeReport(`{"kind":"session",`+fields+`}`), claudeFreeResult)
	}
	for name, tc := range map[string]struct {
		answer string
		want   []store.LimitWindow
	}{
		"recorded shape":       {fixture(t, "claude-usage.jsonl"), []store.LimitWindow{usedWindow(store.LimitWindow5h, 12, sessionReset), fromFixture}},
		"one percent":          {withSession(`"percent":1`), []store.LimitWindow{usedWindow(store.LimitWindow5h, 1, 0)}},
		"unused":               {withSession(`"percent":0,"resets_at":null`), []store.LimitWindow{usedWindow(store.LimitWindow5h, 0, 0)}},
		"full":                 {withSession(`"percent":100`), []store.LimitWindow{usedWindow(store.LimitWindow5h, 100, 0)}},
		"reset at the epoch":   {withSession(`"percent":2,"resets_at":"1970-01-01T00:00:00Z"`), []store.LimitWindow{usedWindow(store.LimitWindow5h, 2, 0)}},
		"reset with an offset": {withSession(`"percent":2,"resets_at":"2026-12-27T16:30:00+02:00"`), []store.LimitWindow{usedWindow(store.LimitWindow5h, 2, sessionReset)}},
		"only a weekly window": {claudeAnswer(claudeReport(claudeWeekly), claudeFreeResult), []store.LimitWindow{usedWindow(store.LimitWindowWeekly, 34, weeklyReset)}},
		"a missing share": {claudeAnswer(claudeReport(`{"kind":"session","percent":null,"resets_at":"2026-12-27T14:30:00Z"}`, claudeWeekly), claudeFreeResult),
			[]store.LimitWindow{unknownShare, usedWindow(store.LimitWindowWeekly, 34, weeklyReset)}},
		"unrelated records around": {claudeAnswer("", `{"type":"system","subtype":"init","is_error":"text","num_turns":"text"}`, claudeReport(claudeWeekly),
			`{"type":"system","usage_report":null}`, claudeFreeResult, `{"type":"system","subtype":"after"}`),
			[]store.LimitWindow{usedWindow(store.LimitWindowWeekly, 34, weeklyReset)}},
	} {
		t.Run(name, func(t *testing.T) {
			requireEmpty := isolateTemporaryFiles(t)
			program := installClaude(t, tc.answer)
			got, reason := boundedRead(t, program)
			if want := []store.ProviderLimits{claudeEntry(tc.want...)}; reason != "" || !reflect.DeepEqual(got, want) {
				data, _ := json.Marshal(got)
				wanted, _ := json.Marshal(want)
				t.Fatalf("limits = %s, %q, want %s", data, reason, wanted)
			}
			data, err := json.Marshal(got)
			if err != nil || strings.Contains(string(data), markerPrefix) {
				t.Errorf("limits contain private data: %s, %v", data, err)
			}
			call := recordedCall(t, program)
			want := []string{"-p", "/usage", "--output-format", "stream-json", "--verbose", "--no-session-persistence",
				"--tools", "", "--strict-mcp-config", "--max-budget-usd", "0.01", "--safe-mode"}
			if !slices.Equal(call.Args, want) {
				t.Errorf("arguments = %q, want %q", call.Args, want)
			}
			if call.Requests != "" {
				t.Errorf("claude received input %q", call.Requests)
			}
			if call.Entries != 0 || !strings.HasPrefix(filepath.Base(call.Dir), workingDirectoryTag) {
				t.Errorf("claude ran in %s with %d entries, want an empty temporary directory", call.Dir, call.Entries)
			}
			requireEmpty()
		})
	}
}

func TestClaudeReportsAReason(t *testing.T) {
	report := claudeReport(claudeSession, claudeWeekly)
	after := func(result string) string { return claudeAnswer(report, result) }
	of := func(limits ...string) string { return claudeAnswer(claudeReport(limits...), claudeFreeResult) }
	session := func(fields string) string { return of(`{"kind":"session",` + fields + `}`) }
	result := func(fields string) string { return after(`{"type":"result","result":"MARKER-RESULT",` + fields + `}`) }
	for name, tc := range map[string]struct {
		answer string
		want   Reason
	}{
		"a turn":                   {result(`"subtype":"success","is_error":false,"num_turns":1,"total_cost_usd":0`), ReasonModelUsed},
		"a cost":                   {result(`"subtype":"success","is_error":false,"num_turns":0,"total_cost_usd":0.002`), ReasonModelUsed},
		"a turn over the budget":   {result(`"subtype":"error_max_budget_usd","is_error":true,"num_turns":1,"total_cost_usd":0.05`), ReasonModelUsed},
		"only a turn count":        {result(`"num_turns":1`), ReasonModelUsed},
		"only a cost":              {result(`"is_error":true,"total_cost_usd":0.002`), ReasonModelUsed},
		"a turn beside bad fields": {result(`"subtype":7,"is_error":"no","num_turns":1`), ReasonModelUsed},
		"a turn after a failure":   {claudeAnswer("MARKER-TEXT", `{"type":"result","is_error":true}`, `{"type":"result","num_turns":1}`), ReasonModelUsed},
		"an error without use":     {result(`"subtype":"error_during_execution","is_error":true`), ReasonError},
		"an error":                 {result(`"subtype":"success","is_error":true,"num_turns":0,"total_cost_usd":0`), ReasonError},
		"a failed subtype":         {result(`"subtype":"error_during_execution","is_error":false,"num_turns":0,"total_cost_usd":0`), ReasonError},
		"no subtype":               {result(`"is_error":false,"num_turns":0,"total_cost_usd":0`), ReasonError},
		"no error flag":            {result(`"subtype":"success","num_turns":0,"total_cost_usd":0`), ReasonError},
		"no turn count":            {result(`"subtype":"success","is_error":false,"total_cost_usd":0`), ReasonError},
		"no cost":                  {result(`"subtype":"success","is_error":false,"num_turns":0`), ReasonError},
		"unknown turn count":       {result(`"subtype":"success","is_error":false,"num_turns":null,"total_cost_usd":0`), ReasonError},
		"text turn count":          {result(`"subtype":"success","is_error":false,"num_turns":"0","total_cost_usd":0`), ReasonMalformed},
		"a later turn":             {claudeAnswer(report, claudeFreeResult, `{"type":"result","subtype":"success","is_error":false,"num_turns":2,"total_cost_usd":0.1}`), ReasonModelUsed},
		"no result":                {claudeAnswer(report), ReasonError},
		"no output":                {"", ReasonError},
		"only text":                {claudeAnswer(`{"type":"system","subtype":"init"}`, claudeFreeResult), ReasonUnsupported},
		"signed out":               {fixture(t, "claude-signed-out.jsonl"), ReasonUnsupported},
		"a null report":            {claudeAnswer(`{"usage_report":null}`, claudeFreeResult), ReasonUnsupported},
		"no rate limits":           {claudeAnswer(`{"usage_report":{"rate_limits":null}}`, claudeFreeResult), ReasonUnsupported},
		"no windows":               {of(), ReasonUnsupported},
		"only a model window":      {of(`{"kind":"weekly_scoped","percent":5}`), ReasonUnsupported},
		"no share at all":          {session(`"resets_at":"2026-12-27T14:30:00Z"`), ReasonUnsupported},
		"not JSON":                 {claudeAnswer("MARKER-TEXT", claudeFreeResult), ReasonMalformed},
		"a broken record":          {claudeAnswer(report, claudeFreeResult, `{"type":"result",`), ReasonMalformed},
		"a report of another type": {claudeAnswer(`{"usage_report":"MARKER-REPORT"}`, claudeFreeResult), ReasonMalformed},
		"negative share":           {session(`"percent":-1`), ReasonMalformed},
		"share above 100":          {session(`"percent":101`), ReasonMalformed},
		"text share":               {session(`"percent":"12"`), ReasonMalformed},
		"text reset":               {session(`"percent":1,"resets_at":"MARKER-RESET"`), ReasonMalformed},
		"numeric reset":            {session(`"percent":1,"resets_at":1798423200`), ReasonMalformed},
		"reset before the epoch":   {session(`"percent":1,"resets_at":"1969-12-31T23:59:59Z"`), ReasonMalformed},
		"reset out of range":       {session(`"percent":1,"resets_at":"9999-12-31T23:00:00-05:00"`), ReasonMalformed},
		"two session windows":      {of(claudeSession, claudeSession), ReasonMalformed},
		"two weekly windows":       {of(claudeWeekly, claudeSession, claudeWeekly), ReasonMalformed},
		"flood":                    {"flood", ReasonMalformed},
		"flood after the result":   {"flood after the result", ReasonMalformed},
		"limit on a line boundary": {"limit on a line boundary", ReasonMalformed},
		"long line":                {"long line", ReasonMalformed},
	} {
		t.Run(name, func(t *testing.T) {
			requireEmpty := isolateTemporaryFiles(t)
			program := installClaude(t, tc.answer)
			got, reason := boundedRead(t, program)
			if got != nil || reason != tc.want {
				t.Errorf("limits = %+v, %q, want %q", got, reason, tc.want)
			}
			if testcmd.Exists(filepath.Join(filepath.Dir(program.Binary), "drained")) {
				t.Error("the output was read beyond its limit")
			}
			requireEmpty()
		})
	}
}

func TestClaudeIsNotInstalled(t *testing.T) {
	requireEmpty := isolateTemporaryFiles(t)
	if got, reason := readClaude(context.Background(), Program{Binary: filepath.Join(t.TempDir(), "claude")}); got != nil || reason != ReasonNotInstalled {
		t.Errorf("limits = %+v, %q, want %q", got, reason, ReasonNotInstalled)
	}
	requireEmpty()
}

func TestProgramOutputIsBounded(t *testing.T) {
	for answer, want := range map[string]struct {
		size   int
		reason Reason
	}{
		"exactly the limit": {size: maxProgramOutput},
		"one byte over":     {reason: ReasonMalformed},
	} {
		t.Run(answer, func(t *testing.T) {
			output, reason := installClaude(t, answer).output(context.Background())
			if len(output) != want.size || reason != want.reason {
				t.Errorf("output = %d bytes, %q, want %d, %q", len(output), reason, want.size, want.reason)
			}
		})
	}
}

func TestOutputLimitKeepsASuccessfulConversation(t *testing.T) {
	reason := installClaude(t, "one byte over").converse(context.Background(), func(in io.Writer, out io.Reader) Reason {
		input, ok := in.(io.Closer)
		if !ok || input.Close() != nil {
			return ReasonError
		}
		if _, err := io.Copy(io.Discard, out); err != nil {
			return ReasonError
		}
		return ""
	})
	if reason != "" {
		t.Errorf("reason = %q, want a successful conversation", reason)
	}
}

func TestClaudeProcessEndsWithTheRead(t *testing.T) {
	requireEmpty := isolateTemporaryFiles(t)
	program := installClaude(t, "hang after the result")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	type outcome struct {
		entries []store.ProviderLimits
		reason  Reason
	}
	ended := make(chan outcome, 1)
	go func() {
		entries, reason := readClaude(ctx, program)
		ended <- outcome{entries, reason}
	}()
	deadline := time.Now().Add(patience)
	for !testcmd.Exists(filepath.Join(filepath.Dir(program.Binary), "answered")) {
		if time.Now().After(deadline) {
			t.Fatal("claude did not answer")
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	select {
	case got := <-ended:
		if got.entries != nil || got.reason != ReasonError {
			t.Errorf("limits = %+v, %q, want %q", got.entries, got.reason, ReasonError)
		}
	case <-time.After(patience):
		t.Fatal("the read did not end")
	}
	requireEmpty()
}

func claudeCalled(program Program) bool {
	return testcmd.Exists(filepath.Join(filepath.Dir(program.Binary), "call.json"))
}

func claudeReading(source string, used float64) []store.ProviderLimits {
	entries := weeklyReading(used)
	entries[0].Source = source
	return entries
}

func readingFrom(source string, used float64, at time.Time) func(*store.Snapshot) bool {
	matches := hasReading(config.ProviderClaude, used, at)
	return func(s *store.Snapshot) bool { return matches(s) && s.ProviderLimits[0].Source == source }
}

func TestRunReadingPreventsTheClaudeRead(t *testing.T) {
	h, program := newHarness(t), installClaude(t, claudeAnswer(claudeReport(claudeWeekly), claudeFreeResult))
	record := func(used float64, at time.Time) {
		h.writer.RecordLimits(config.ProviderClaude, at, claudeReading(runner.LimitSourceClaudeStream, used))
	}
	run := t0.Add(-3 * time.Minute)
	record(7, run)
	h.snapshot("run", readingFrom(runner.LimitSourceClaudeStream, 7, run))
	h.start(10*time.Minute, map[string]Program{config.ProviderClaude: program}, adapters)
	h.requireWait("recent run reading", 7*time.Minute)
	if claudeCalled(program) {
		t.Fatal("claude was read despite a recent reading from a run")
	}

	h.clock.advance(7 * time.Minute)
	h.requireWait("reading", readTimeout)
	h.requireWait("answered", 10*time.Minute)
	background := h.clock.Now()
	h.snapshot("newer background reading", readingFrom(SourceClaude, 34, background))

	record(8, background.Add(-time.Minute))
	h.writer.RecordLimits(config.ProviderCodex, background, weeklyReading(1))
	s := h.snapshot("older run reading", hasReading(config.ProviderCodex, 1, background))
	if !readingFrom(SourceClaude, 34, background)(s) {
		t.Errorf("limits = %+v, want the newer background reading", s.ProviderLimits)
	}

	record(9, background.Add(time.Minute))
	s = h.snapshot("newer run reading", readingFrom(runner.LimitSourceClaudeStream, 9, background.Add(time.Minute)))
	if len(s.ProviderLimits) != 2 {
		t.Errorf("limits = %+v, want one Claude row and one Codex row", s.ProviderLimits)
	}
}

func TestRunReadingDuringTheClaudeReadWins(t *testing.T) {
	h, program := newHarness(t), installClaude(t, claudeAnswer(claudeReport(claudeWeekly), claudeFreeResult))
	release := make(chan struct{})
	h.start(10*time.Minute, map[string]Program{config.ProviderClaude: program}, map[string]Adapter{
		config.ProviderClaude: func(ctx context.Context, p Program) ([]store.ProviderLimits, Reason) {
			<-release
			return readClaude(ctx, p)
		},
	})
	h.requireWait("reading", readTimeout)
	h.clock.advance(5 * time.Second)
	run := t0.Add(time.Second)
	h.writer.RecordLimits(config.ProviderClaude, run, claudeReading(runner.LimitSourceClaudeStream, 7))
	h.snapshot("run", readingFrom(runner.LimitSourceClaudeStream, 7, run))
	close(release)
	h.requireWait("answered", 10*time.Minute-4*time.Second)
	h.stop()
	closeWriter(t, h.writer)
	if s := h.writer.Snapshot(); !readingFrom(runner.LimitSourceClaudeStream, 7, run)(s) {
		t.Errorf("limits = %+v, want the newer run reading", s.ProviderLimits)
	}
}

func closeWriter(t *testing.T, w *store.Writer) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), patience)
	defer cancel()
	if err := w.Close(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestClaudeLimitsStayPrivateOnTheWayToThePage(t *testing.T) {
	onePercent := claudeAnswer(claudeReport(`{"kind":"session","percent":1,"resets_at":"2026-12-27T14:30:00Z"}`), claudeFreeResult)
	const noData = `<span>5h 0%</span> · <span>wk 0%</span> <span class="no-data-yet">no data yet</span>`
	for name, tc := range map[string]struct {
		answer, want string
		reason       Reason
	}{
		"recorded shape": {answer: fixture(t, "claude-usage.jsonl"), want: `<span>5h 12%</span> · <span>wk 34%</span></span>`},
		"one percent":    {answer: onePercent, want: `<span>5h 1%</span> · <span>wk 0%</span> <span class="no-data-yet">no data yet</span>`},
		"a model turn": {answer: strings.Replace(fixture(t, "claude-usage.jsonl"), `"num_turns":0`, `"num_turns":1`, 1),
			want: noData, reason: ReasonModelUsed},
		"a usage limit message": {answer: claudeAnswer(`{"type":"result","subtype":"success","is_error":true,"num_turns":0,"total_cost_usd":0,"result":"You have hit your usage limit MARKER-LIMIT"}`),
			want: noData, reason: ReasonError},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.start(10*time.Minute, map[string]Program{config.ProviderClaude: installClaude(t, tc.answer)}, adapters)
			h.requireWait("reading", readTimeout)
			h.requireWait("answered", 10*time.Minute)
			h.stop()
			closeWriter(t, h.writer)
			page, err := os.ReadFile(h.page)
			if err != nil {
				t.Fatal(err)
			}
			_, row, _ := strings.Cut(string(page), ` data-provider="claude"`)
			row, _, _ = strings.Cut(row, "</li>")
			if !strings.Contains(row, tc.want) {
				t.Errorf("row lacks %q:\n%s", tc.want, row)
			}
			snapshot := h.writer.Snapshot()
			if len(snapshot.Active) != 0 || len(snapshot.Recent) != 0 {
				t.Errorf("the read created a run: %+v", snapshot)
			}
			if len(snapshot.Providers) != 0 {
				t.Errorf("the read created provider events: %+v", snapshot.Providers)
			}
			for _, p := range snapshot.Availability {
				if p.Status != "unknown" {
					t.Errorf("the read changed the status of %s to %s", p.Provider, p.Status)
				}
			}
			data, err := json.Marshal(snapshot)
			if err != nil {
				t.Fatal(err)
			}
			limits, err := os.ReadFile(h.st.LimitsPath())
			if failed := tc.reason != ""; failed != os.IsNotExist(err) {
				t.Errorf("limits file: %v", err)
			}
			if logs := h.logs.String(); tc.reason != "" && !strings.Contains(logs, "reason="+string(tc.reason)) {
				t.Errorf("logs = %q, want the reason %q", logs, tc.reason)
			}
			for where, text := range map[string]string{"page": string(page), "snapshot": string(data), "limits.json": string(limits), "log": h.logs.String()} {
				if strings.Contains(text, markerPrefix) {
					t.Errorf("%s contains private provider data:\n%s", where, text)
				}
			}
		})
	}
}
