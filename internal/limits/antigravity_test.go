package limits

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/dashboard"
	"dumb-factory/internal/store"
	"dumb-factory/internal/testcmd"
)

const agySignedOutError = "Error: Please sign in to view account usage. Launch the CLI without arguments to sign in."

func runAgy(c testcmd.Command, call programCall) int {
	call.Requests = c.Input()
	record(c, call)
	switch c.Data[0] {
	case "signed out":
		fmt.Fprintln(os.Stderr, agySignedOutError)
		return 1
	case "signed out after noise":
		fmt.Fprint(os.Stderr, strings.Repeat("MARKER-NOISE\n", maxDiagnosticTail/4))
		fmt.Fprintln(os.Stderr, agySignedOutError)
		return 1
	case "exit":
		return 1
	case "flood":
		return flood(c)
	case "too long after the answer":
		fmt.Println(c.Data[1])
		fmt.Print(strings.Repeat(" ", maxProgramOutput))
	case "hang after the answer":
		fmt.Println(c.Data[1])
		testcmd.Write(c.File("answered"), "")
		time.Sleep(time.Minute)
	default:
		fmt.Println(c.Data[0])
	}
	return 0
}

func installAgy(t *testing.T, data ...string) Program {
	t.Helper()
	return Program{Binary: testcmd.Install(t, filepath.Join(t.TempDir(), "agy"), "agy", data...)}
}

func readAgy(t *testing.T, program Program) ([]store.ProviderLimits, Reason) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), patience)
	defer cancel()
	return readAntigravity(ctx, program)
}

func agyEntry(group, label string, windows ...store.LimitWindow) store.ProviderLimits {
	return store.ProviderLimits{Group: group, Label: label, Source: "agy_usage", Windows: windows}
}

func agyAnswer(buckets ...string) string {
	return `{"command":{"data":{"groups":[{"buckets":[` + strings.Join(buckets, ",") + `]}]}}}`
}

func agyBucketJSON(id, window, fields string) string {
	if fields != "" {
		fields = "," + fields
	}
	return `{"id":"` + id + `","window":"` + window + `"` + fields + `}`
}

func TestAntigravityReadsLimits(t *testing.T) {
	const reset = `"reset_time":"2026-12-27T13:00:00Z"`
	resetsAt := time.Date(2026, 12, 27, 13, 0, 0, 0, time.UTC).Unix()
	unused := usedWindow(store.LimitWindow5h, 0, 0)
	unknownShare := usedWindow(store.LimitWindow5h, 0, resetsAt)
	unknownShare.UsedPercent = nil
	only5h := func(fields string) string { return agyAnswer(agyBucketJSON("gemini-5h", "5h", fields)) }
	gemini := func(windows ...store.LimitWindow) []store.ProviderLimits {
		return []store.ProviderLimits{agyEntry("gemini", "Gemini", windows...)}
	}
	for name, tc := range map[string]struct {
		answer string
		want   []store.ProviderLimits
	}{
		"both groups": {fixture(t, "agy-usage.json"), []store.ProviderLimits{
			agyEntry("gemini", "Gemini",
				usedWindow(store.LimitWindowWeekly, 25, time.Date(2026, 12, 29, 11, 0, 0, 0, time.UTC).Unix()),
				usedWindow(store.LimitWindow5h, 60, resetsAt)),
			agyEntry("claude-gpt", "Claude/GPT",
				usedWindow(store.LimitWindowWeekly, 50, time.Date(2026, 12, 30, 11, 0, 0, 0, time.UTC).Unix()),
				unused),
		}},
		"only a weekly window": {agyAnswer(agyBucketJSON("3p-weekly", "weekly", `"remaining_fraction":0.93`)),
			[]store.ProviderLimits{agyEntry("claude-gpt", "Claude/GPT", usedWindow(store.LimitWindowWeekly, 7, 0))}},
		"nothing left":   {only5h(`"remaining_fraction":0,` + reset), gemini(usedWindow(store.LimitWindow5h, 100, resetsAt))},
		"small share":    {only5h(`"remaining_fraction":0.999`), gemini(usedWindow(store.LimitWindow5h, 0.1, 0))},
		"missing share":  {only5h(reset), gemini(unknownShare)},
		"null share":     {only5h(`"remaining_fraction":null,` + reset), gemini(unknownShare)},
		"missing reset":  {only5h(`"remaining_fraction":1`), gemini(unused)},
		"null reset":     {only5h(`"remaining_fraction":1,"reset_time":null`), gemini(unused)},
		"epoch reset":    {only5h(`"remaining_fraction":1,"reset_time":"1970-01-01T00:00:00Z"`), gemini(unused)},
		"zoned reset":    {only5h(`"remaining_fraction":1,"reset_time":"2026-12-27T15:00:00+02:00"`), gemini(usedWindow(store.LimitWindow5h, 0, resetsAt))},
		"unknown window": {agyAnswer(agyBucketJSON("gemini-daily", "daily", `"remaining_fraction":5`), agyBucketJSON("gemini-5h", "5h", `"remaining_fraction":1`)), gemini(unused)},
		"empty window":   {agyAnswer(agyBucketJSON("gemini-weekly", "weekly", ""), agyBucketJSON("gemini-5h", "5h", `"remaining_fraction":1`)), gemini(unused)},
		"empty group":    {agyAnswer(agyBucketJSON("3p-5h", "5h", ""), agyBucketJSON("gemini-5h", "5h", `"remaining_fraction":1`)), gemini(unused)},
	} {
		t.Run(name, func(t *testing.T) {
			requireEmpty := isolateTemporaryFiles(t)
			program := installAgy(t, tc.answer)
			got, reason := readAgy(t, program)
			if reason != "" || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("limits = %+v, %q, want %+v", got, reason, tc.want)
			}
			data, err := json.Marshal(got)
			if err != nil || strings.Contains(string(data), markerPrefix) {
				t.Errorf("limits contain private data: %s, %v", data, err)
			}
			call := recordedCall(t, program)
			if !slices.Equal(call.Args, []string{"usage", "--json"}) || call.Requests != "" {
				t.Errorf("call = %+v", call)
			}
			if call.Entries != 0 || !strings.HasPrefix(filepath.Base(call.Dir), workingDirectoryTag) {
				t.Errorf("agy ran in %s with %d entries, want an empty temporary directory", call.Dir, call.Entries)
			}
			requireEmpty()
		})
	}
}

func TestAntigravityReportsAReason(t *testing.T) {
	window := func(fields string) string { return agyAnswer(agyBucketJSON("gemini-5h", "5h", fields)) }
	full := agyBucketJSON("gemini-5h", "5h", `"remaining_fraction":1`)
	for name, tc := range map[string]struct {
		answer string
		want   Reason
	}{
		"trailing text":          {window(`"remaining_fraction":1`) + "\nMARKER-TRAILING", ReasonMalformed},
		"two documents":          {window(`"remaining_fraction":1`) + "\n" + window(`"remaining_fraction":1`), ReasonMalformed},
		"signed out":             {"signed out", ReasonNotSignedIn},
		"signed out after noise": {"signed out after noise", ReasonNotSignedIn},
		"silent exit":            {"exit", ReasonError},
		"not JSON":               {"MARKER-TEXT", ReasonMalformed},
		"cut off":                {`{"command":{"data":`, ReasonMalformed},
		"null":                   {`null`, ReasonMalformed},
		"list":                   {`[]`, ReasonMalformed},
		"flood":                  {"flood", ReasonMalformed},
		"too long":               {"too long after the answer", ReasonMalformed},
		"text share":             {window(`"remaining_fraction":"MARKER-SHARE"`), ReasonMalformed},
		"negative share":         {window(`"remaining_fraction":-0.01`), ReasonMalformed},
		"share above 1":          {window(`"remaining_fraction":1.01`), ReasonMalformed},
		"text reset":             {window(`"reset_time":"MARKER-RESET"`), ReasonMalformed},
		"reset out of range":     {window(`"reset_time":"9999-12-31T23:00:00-05:00"`), ReasonMalformed},
		"two windows of a kind":  {agyAnswer(full, full), ReasonMalformed},
		"an empty second window": {agyAnswer(agyBucketJSON("gemini-other", "5h", ""), full), ReasonMalformed},
		"two kinds across groups": {
			`{"command":{"data":{"groups":[{"buckets":[` + full + `]},{"buckets":[` + full + `]}]}}}`, ReasonMalformed},
		"empty object":   {`{"account":"MARKER-ACCOUNT"}`, ReasonUnsupported},
		"no groups":      {`{"command":{"data":{"groups":[]}}}`, ReasonUnsupported},
		"other prefix":   {agyAnswer(agyBucketJSON("other-5h", "5h", `"remaining_fraction":1`)), ReasonUnsupported},
		"unknown window": {agyAnswer(agyBucketJSON("gemini-daily", "daily", `"remaining_fraction":1`)), ReasonUnsupported},
		"no values":      {window(""), ReasonUnsupported},
	} {
		t.Run(name, func(t *testing.T) {
			requireEmpty := isolateTemporaryFiles(t)
			program := installAgy(t, tc.answer, window(`"remaining_fraction":1`))
			got, reason := readAgy(t, program)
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

func TestAntigravityProgramThatNeverExitsTimesOut(t *testing.T) {
	requireEmpty := isolateTemporaryFiles(t)
	h, program := newHarness(t), installAgy(t, "hang after the answer", agyAnswer(agyBucketJSON("gemini-5h", "5h", `"remaining_fraction":1`)))
	h.start(10*time.Minute, map[string]Program{config.ProviderAntigravity: program}, adapters)
	h.requireWait("reading", readTimeout)
	deadline := time.Now().Add(patience)
	for !testcmd.Exists(filepath.Join(filepath.Dir(program.Binary), "answered")) {
		if time.Now().After(deadline) {
			t.Fatal("agy did not answer")
		}
		time.Sleep(time.Millisecond)
	}
	h.clock.advance(readTimeout)
	h.requireWait("stopping", 10*time.Minute)
	h.requireWait("stopped", 10*time.Minute)
	h.stop()
	closeWriter(t, h.writer)
	if got := h.writer.Snapshot().ProviderLimits; len(got) != 0 {
		t.Errorf("limits = %+v, want none", got)
	}
	if logs := h.logs.String(); !strings.Contains(logs, "reason=timeout") {
		t.Errorf("logs = %q, want a timeout", logs)
	}
	requireEmpty()
}

func TestAntigravityIsNotInstalled(t *testing.T) {
	requireEmpty := isolateTemporaryFiles(t)
	for _, binary := range []string{"dumb-factory-missing-program", filepath.Join(t.TempDir(), "agy")} {
		if got, reason := readAgy(t, Program{Binary: binary}); got != nil || reason != ReasonNotInstalled {
			t.Errorf("limits = %+v, %q, want %q", got, reason, ReasonNotInstalled)
		}
	}
	requireEmpty()
}

func TestAntigravityLimitsReachThePage(t *testing.T) {
	for name, tc := range map[string]struct {
		answer string
		rows   map[string][]string
		log    string
	}{
		"both groups": {fixture(t, "agy-usage.json"), map[string][]string{
			"gemini":     {"antigravity · Gemini<", `<span>5h 60%</span> · <span>wk 25%</span></span>`, `aria-valuenow="60"`},
			"claude-gpt": {"antigravity · Claude/GPT<", `<span>5h 0%</span> · <span>wk 50%</span></span>`, `aria-valuetext="0% used"`},
		}, ""},
		"signed out": {"signed out", nil, "reason=not_signed_in"},
		"failed":     {"MARKER-TEXT", nil, "reason=malformed"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.start(10*time.Minute, map[string]Program{config.ProviderAntigravity: installAgy(t, tc.answer)}, adapters)
			h.requireWait("reading", readTimeout)
			h.requireWait("answered", 10*time.Minute)
			h.stop()
			closeWriter(t, h.writer)
			page, err := os.ReadFile(h.page)
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Count(string(page), ` data-provider="antigravity"`); got != len(tc.rows) {
				t.Errorf("antigravity rows = %d, want %d", got, len(tc.rows))
			}
			for group, want := range tc.rows {
				_, row, _ := strings.Cut(string(page), ` data-provider="antigravity" data-group="`+group+`"`)
				row, _, _ = strings.Cut(row, "</li>")
				for _, part := range want {
					if !strings.Contains(row, part) {
						t.Errorf("%s row lacks %q:\n%s", group, part, row)
					}
				}
				if strings.Contains(row, "no data yet") {
					t.Errorf("%s row labels a measured share:\n%s", group, row)
				}
			}
			server := dashboard.NewServer(dashboard.ServerOptions{Repository: "o/r", Slots: 1})
			server.Publish(h.writer.Snapshot())
			response := httptest.NewRecorder()
			server.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/status", nil))
			api, err := io.ReadAll(response.Body)
			if err != nil || response.Code != http.StatusOK || strings.Contains(string(api), `"source":"agy_usage"`) != (tc.rows != nil) {
				t.Errorf("status = %d, %s, %v", response.Code, api, err)
			}
			limits, err := os.ReadFile(h.st.LimitsPath())
			if failed := tc.rows == nil; failed != os.IsNotExist(err) {
				t.Errorf("limits file: %v", err)
			}
			logs := h.logs.String()
			if !strings.Contains(logs, tc.log) || tc.log == "" && logs != "" {
				t.Errorf("logs = %q, want %q", logs, tc.log)
			}
			for where, text := range map[string]string{"page": string(page), "API": string(api), "limits.json": string(limits), "log": logs} {
				if strings.Contains(text, markerPrefix) || strings.Contains(text, "sign in to view") {
					t.Errorf("%s contains private provider data:\n%s", where, text)
				}
			}
		})
	}
}
