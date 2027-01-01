package store

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

type codexTestCall struct {
	at, thread, response, model string
	input, cached, output       int64
	total                       int64
	fields                      map[string]any
}

func codexTestLine(t *testing.T, call codexTestCall) string {
	t.Helper()
	payload := map[string]any{
		"thread_id":   call.thread,
		"response_id": call.response,
		"model":       call.model,
		"usage":       map[string]int64{"input_tokens": call.input, "cached_input_tokens": call.cached, "output_tokens": call.output},
	}
	if call.total > 0 {
		payload["thread_token_usage"] = map[string]int64{"input_tokens": call.total, "output_tokens": 0}
	}
	for key, value := range call.fields {
		if value == nil {
			delete(payload, key)
		} else {
			payload[key] = value
		}
	}
	data, err := json.Marshal(map[string]any{"timestamp": call.at, "type": "token_usage_record", "payload": payload})
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func codexTestCallAt(thread, response string, minute, tokens, total int64) codexTestCall {
	at := time.Date(2027, 1, 1, 9, int(minute), 0, 0, time.UTC).Format(time.RFC3339Nano)
	return codexTestCall{at: at, thread: thread, response: response, model: "gpt-5.5", input: tokens, total: total}
}

func codexTestLog(t *testing.T, calls ...codexTestCall) io.Reader {
	t.Helper()
	lines := make([]string, 0, len(calls))
	for _, call := range calls {
		lines = append(lines, codexTestLine(t, call))
	}
	return strings.NewReader(strings.Join(lines, "\n") + "\n")
}

func addCodexTestLog(t *testing.T, counter *CodexUsageCounter, log SessionLogMeta, r io.Reader) {
	t.Helper()
	if err := counter.AddLog(r, log); err != nil {
		t.Fatalf("AddLog(%s): %v", log.ID, err)
	}
}

func codexInputTotal(usage []SessionUsage) int64 {
	var total int64
	for _, u := range usage {
		total += knownCount(u.InputTokens)
	}
	return total
}

func TestCodexUsageCountsCallsByDayAndModel(t *testing.T) {
	f, err := os.Open(filepath.Join("testdata", "codex-usage", "calls.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	counter := NewCodexUsageCounter()
	addCodexTestLog(t, counter, SessionLogMeta{ID: "root-thread"}, f)
	want := []SessionUsage{
		{Day: "2026-12-30", Model: "gpt-5.5", SessionTokens: codexSessionTokens(255, 55, 200, 20)},
		{Day: "2026-12-31", Model: "gpt-5.5-mini", SessionTokens: codexSessionTokens(100, 30, 60, 10)},
	}
	if got := counter.Usage(); !reflect.DeepEqual(got, want) {
		t.Fatalf("usage = %s, want %s", mustJSON(t, got), mustJSON(t, want))
	}
	if counter.Partial() {
		t.Fatal("complete log is partial")
	}
	record := sampleCodexSessionRecord()
	record.Usage = counter.Usage()
	data, err := EncodeSessionRecord(record)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "cost_usd") || strings.Contains(string(data), "PRIVATE") {
		t.Fatalf("record has cost or private text: %s", data)
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestCodexUsageChecksThreadTotals(t *testing.T) {
	for _, tc := range []struct {
		name    string
		calls   []codexTestCall
		input   int64
		partial bool
	}{
		{"contiguous", []codexTestCall{codexTestCallAt("t", "r1", 1, 100, 100), codexTestCallAt("t", "r2", 2, 40, 140)}, 140, false},
		{"gap", []codexTestCall{codexTestCallAt("t", "r1", 1, 100, 100), codexTestCallAt("t", "r2", 2, 40, 180)}, 140, true},
		{"gap across missing total", []codexTestCall{codexTestCallAt("t", "r1", 1, 100, 100), codexTestCallAt("t", "r2", 2, 40, 0), codexTestCallAt("t", "r3", 3, 10, 190)}, 150, true},
		{"contiguous across missing total", []codexTestCall{codexTestCallAt("t", "r1", 1, 100, 100), codexTestCallAt("t", "r2", 2, 40, 0), codexTestCallAt("t", "r3", 3, 10, 150)}, 150, false},
		{"missing first total", []codexTestCall{codexTestCallAt("t", "r1", 1, 100, 0), codexTestCallAt("t", "r2", 2, 40, 140)}, 140, false},
		{"gap after missing first total", []codexTestCall{codexTestCallAt("t", "r1", 1, 100, 0), codexTestCallAt("t", "r2", 2, 40, 180)}, 140, true},
		{"replay supplies missing total", []codexTestCall{codexTestCallAt("t", "r1", 1, 100, 0), codexTestCallAt("t", "r1", 1, 100, 100)}, 100, false},
		{"replay reveals gap", []codexTestCall{codexTestCallAt("t", "r1", 1, 100, 100), codexTestCallAt("t", "r1", 1, 100, 150)}, 100, true},
		{"repeated response without total", []codexTestCall{codexTestCallAt("t", "r1", 1, 100, 100), codexTestCallAt("t", "r2", 2, 40, 0), codexTestCallAt("t", "r2", 2, 40, 0), codexTestCallAt("t", "r3", 3, 10, 150)}, 150, false},
		{"repeated earlier response", []codexTestCall{codexTestCallAt("t", "r1", 1, 100, 100), codexTestCallAt("t", "r2", 2, 40, 140), codexTestCallAt("t", "r1", 1, 100, 100), codexTestCallAt("t", "r3", 3, 10, 150)}, 150, false},
		{"first total above zero", []codexTestCall{codexTestCallAt("t", "r1", 1, 40, 140)}, 40, true},
		{"falling total", []codexTestCall{codexTestCallAt("t", "r1", 1, 100, 100), codexTestCallAt("t", "r2", 2, 10, 80), codexTestCallAt("t", "r3", 3, 30, 130)}, 140, true},
		{"falling total after missing total", []codexTestCall{codexTestCallAt("t", "r1", 1, 100, 100), codexTestCallAt("t", "r2", 2, 40, 0), codexTestCallAt("t", "r3", 3, 10, 90)}, 150, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			counter := NewCodexUsageCounter()
			addCodexTestLog(t, counter, SessionLogMeta{ID: "t"}, codexTestLog(t, tc.calls...))
			if got := codexInputTotal(counter.Usage()); got != tc.input {
				t.Errorf("input = %d, want %d", got, tc.input)
			}
			if counter.Partial() != tc.partial {
				t.Errorf("partial = %t, want %t", counter.Partial(), tc.partial)
			}
		})
	}
}

func TestCodexUsageKeepsHighestTotalAfterFall(t *testing.T) {
	scan := &codexLogScan{
		counter:   NewCodexUsageCounter(),
		log:       SessionLogMeta{ID: "t"},
		responses: map[string]bool{},
		usage:     map[codexUsageKey]SessionTokens{},
	}
	for _, call := range []codexTestCall{
		codexTestCallAt("t", "r1", 1, 100, 100),
		codexTestCallAt("t", "r2", 2, 10, 80),
	} {
		scan.line([]byte(codexTestLine(t, call)), true)
	}
	if !scan.partial {
		t.Fatal("falling total is not partial")
	}
	if scan.highTotal == nil || *scan.highTotal != 100 {
		t.Fatalf("highest total = %v, want 100", scan.highTotal)
	}
	scan.line([]byte(codexTestLine(t, codexTestCallAt("t", "r3", 3, 30, 130))), true)
	if *scan.highTotal != 130 {
		t.Fatalf("highest total after recovery = %d, want 130", *scan.highTotal)
	}
	var input int64
	for _, tokens := range scan.usage {
		input += knownCount(tokens.InputTokens)
	}
	if input != 140 {
		t.Fatalf("input = %d, want 140", input)
	}
}

func TestCodexUsageAcceptsInheritedStartingTotal(t *testing.T) {
	for _, tc := range []struct {
		name    string
		log     SessionLogMeta
		partial bool
	}{
		{"independent", SessionLogMeta{ID: "child"}, true},
		{"subagent", SessionLogMeta{ID: "child", ParentID: "parent"}, false},
		{"fork", SessionLogMeta{ID: "child", ForkedFrom: "original"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			counter := NewCodexUsageCounter()
			inherited := codexTestCallAt("parent", "r-parent", 1, 100, 100)
			own := codexTestCallAt("child", "r-child", 2, 40, 140)
			addCodexTestLog(t, counter, tc.log, codexTestLog(t, inherited, own))
			if got := codexInputTotal(counter.Usage()); got != 40 {
				t.Errorf("input = %d, want only the 40 own tokens", got)
			}
			if counter.Partial() != tc.partial {
				t.Errorf("partial = %t, want %t", counter.Partial(), tc.partial)
			}
		})
	}
}

func TestCodexUsageLeavesOutUnclearCalls(t *testing.T) {
	valid := codexTestCallAt("t", "r1", 1, 10, 10)
	unclear := codexTestCallAt("t", "r2", 2, 5, 15)
	for _, tc := range []struct {
		name string
		edit func(*codexTestCall)
		line string
	}{
		{name: "missing response", edit: func(c *codexTestCall) { c.fields = map[string]any{"response_id": nil} }},
		{name: "missing thread", edit: func(c *codexTestCall) { c.fields = map[string]any{"thread_id": nil} }},
		{name: "missing time", edit: func(c *codexTestCall) { c.at = "" }},
		{name: "invalid model", edit: func(c *codexTestCall) { c.model = "models/../gpt" }},
		{name: "missing output", edit: func(c *codexTestCall) { c.fields = map[string]any{"usage": map[string]int64{"input_tokens": 5}} }},
		{name: "negative input", edit: func(c *codexTestCall) {
			c.fields = map[string]any{"usage": map[string]int64{"input_tokens": -5, "output_tokens": 0}}
		}},
		{name: "damaged line", line: `{"type":"token_usage_record","payload":`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			line := tc.line
			if tc.edit != nil {
				call := unclear
				tc.edit(&call)
				line = codexTestLine(t, call)
			}
			log := strings.Join([]string{codexTestLine(t, valid), line, ""}, "\n")
			counter := NewCodexUsageCounter()
			addCodexTestLog(t, counter, SessionLogMeta{ID: "t"}, strings.NewReader(log))
			if got := codexInputTotal(counter.Usage()); got != 10 {
				t.Errorf("input = %d, want 10", got)
			}
			if !counter.Partial() {
				t.Error("left-out call does not mark the usage partial")
			}
		})
	}
}

func TestCodexUsageRequiresCallRecords(t *testing.T) {
	for name, log := range map[string]string{
		"token_count only": `{"timestamp":"2027-01-01T09:00:00Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":90,"output_tokens":10}}}}` + "\n",
		"empty":            "",
		"private text":     `{"type":"response_item","payload":{"text":"PRIVATE token_usage_record"}}` + "\n",
	} {
		t.Run(name, func(t *testing.T) {
			counter := NewCodexUsageCounter()
			err := counter.AddLog(strings.NewReader(log), SessionLogMeta{ID: "t"})
			if !errors.Is(err, ErrNoCodexCallRecords) {
				t.Fatalf("AddLog = %v, want ErrNoCodexCallRecords", err)
			}
			if !strings.Contains(err.Error(), "codex") || strings.Contains(err.Error(), "PRIVATE") {
				t.Errorf("error %q does not name the harness or reveals log contents", err)
			}
			if len(counter.Usage()) != 0 || counter.Partial() {
				t.Error("a log without call records changed the counter")
			}
		})
	}
}

func TestCodexUsageCountsResponsesOnceAcrossLogs(t *testing.T) {
	counter := NewCodexUsageCounter()
	parentCall := codexTestCallAt("parent", "r-parent", 1, 100, 100)
	childCall := codexTestCallAt("child", "r-child", 2, 40, 140)
	addCodexTestLog(t, counter, SessionLogMeta{ID: "child", ParentID: "parent"}, codexTestLog(t, parentCall, childCall))
	addCodexTestLog(t, counter, SessionLogMeta{ID: "parent"}, codexTestLog(t, parentCall))
	addCodexTestLog(t, counter, SessionLogMeta{ID: "parent"}, codexTestLog(t, parentCall, codexTestCallAt("parent", "r-later", 3, 7, 107)))
	if got := codexInputTotal(counter.Usage()); got != 147 {
		t.Fatalf("input = %d, want 147", got)
	}
	if counter.Partial() {
		t.Fatal("repeated responses mark the usage partial")
	}
}

func TestCodexUsageSkipsCheckAfterUnmeasuredRepeat(t *testing.T) {
	counter := NewCodexUsageCounter()
	addCodexTestLog(t, counter, SessionLogMeta{ID: "t"}, codexTestLog(t, codexTestCallAt("t", "r1", 1, 100, 100)))
	repeat := codexTestCallAt("t", "r1", 1, 0, 0)
	repeat.fields = map[string]any{"usage": nil}
	addCodexTestLog(t, counter, SessionLogMeta{ID: "t"}, codexTestLog(t, repeat, codexTestCallAt("t", "r2", 2, 40, 140)))
	if got := codexInputTotal(counter.Usage()); got != 140 {
		t.Fatalf("input = %d, want 140", got)
	}
	if counter.Partial() {
		t.Fatal("a repeat without usage marks the usage partial")
	}
}

type failingCodexLog struct{ data io.Reader }

func (f failingCodexLog) Read(p []byte) (int, error) {
	n, err := f.data.Read(p)
	if errors.Is(err, io.EOF) {
		return n, errors.New("disk failure")
	}
	return n, err
}

func TestCodexUsageKeepsCounterOnReadError(t *testing.T) {
	counter := NewCodexUsageCounter()
	err := counter.AddLog(failingCodexLog{codexTestLog(t, codexTestCallAt("t", "r1", 1, 10, 10))}, SessionLogMeta{ID: "t"})
	if err == nil || !strings.Contains(err.Error(), "disk failure") {
		t.Fatalf("AddLog = %v, want the read error", err)
	}
	if len(counter.Usage()) != 0 {
		t.Fatal("a failed read changed the counter")
	}
	if err := counter.AddLog(strings.NewReader(""), SessionLogMeta{ID: "../t"}); err == nil {
		t.Fatal("AddLog accepted an invalid thread ID")
	}
}

func TestEachSessionLogLineSkipsOversizedLines(t *testing.T) {
	input := strings.Join([]string{"short", strings.Repeat("x", 100), "next", "cut"}, "\n")
	var got []string
	err := eachSessionLogLine(strings.NewReader(input), 10, func(line []byte, terminated bool) {
		got = append(got, string(line)+map[bool]string{true: "/", false: "."}[terminated])
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"short/", "next/", "cut."}; !reflect.DeepEqual(got, want) {
		t.Fatalf("lines = %q, want %q", got, want)
	}
}

func TestCodexUsageChecksEachResponseOncePerLog(t *testing.T) {
	for _, previousLog := range []bool{false, true} {
		for _, total := range []int64{150, 190} {
			first := codexTestCallAt("t", "r1", 1, 100, 100)
			middle := codexTestCallAt("t", "r2", 2, 40, 0)
			last := codexTestCallAt("t", "r3", 3, 10, total)
			counter := NewCodexUsageCounter()
			meta := SessionLogMeta{ID: "t"}
			if previousLog {
				addCodexTestLog(t, counter, meta, codexTestLog(t, first, middle))
			}
			addCodexTestLog(t, counter, meta, codexTestLog(t, first, middle, middle, last))
			if got := codexInputTotal(counter.Usage()); got != 150 || counter.Partial() != (total == 190) {
				t.Errorf("previous log %t, total %d: counted %d, partial %t", previousLog, total, got, counter.Partial())
			}
		}
	}
}

func TestCodexUsageChecksThreadInsteadOfTurn(t *testing.T) {
	call := codexTestCallAt("t", "r1", 1, 40, 140)
	call.fields = map[string]any{"turn_token_usage": map[string]int64{"input_tokens": 40, "output_tokens": 0}}
	counter := NewCodexUsageCounter()
	addCodexTestLog(t, counter, SessionLogMeta{ID: "t"}, codexTestLog(t, call))
	if got := codexInputTotal(counter.Usage()); got != 40 || !counter.Partial() {
		t.Errorf("input %d, partial %t, want 40 and partial", got, counter.Partial())
	}
}
