package limits

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/store"
	"dumb-factory/internal/testcmd"
)

func usedWindow(kind string, used float64, resetsAt int64) store.LimitWindow {
	w := store.LimitWindow{Kind: kind, UsedPercent: &used, DurationSeconds: store.LimitWindow5hSeconds}
	if kind == store.LimitWindowWeekly {
		w.DurationSeconds = store.LimitWindowWeeklySeconds
	}
	if resetsAt != 0 {
		reset := time.Unix(resetsAt, 0).UTC()
		w.ResetsAt = &reset
	}
	return w
}

func codexEntry(group, label string, windows ...store.LimitWindow) store.ProviderLimits {
	return store.ProviderLimits{Group: group, Label: label, Source: "codex_rate_limits", Windows: windows}
}

func TestCodexReadsLimits(t *testing.T) {
	weekly := usedWindow(store.LimitWindowWeekly, 12, 1798932000)
	window := func(fields string) string {
		return `{"id":2,"result":{"rateLimits":{"primary":{` + fields + `}}}}`
	}
	for name, tc := range map[string]struct {
		answer string
		want   []store.ProviderLimits
	}{
		"weekly window as primary": {fixture(t, "codex-weekly.json"), []store.ProviderLimits{codexEntry("", "", weekly)}},
		"both windows": {fixture(t, "codex-both.json"), []store.ProviderLimits{
			codexEntry("", "", usedWindow(store.LimitWindow5h, 0, 1798423200), usedWindow(store.LimitWindowWeekly, 34, 1798932000))}},
		"several buckets": {fixture(t, "codex-buckets.json"), []store.ProviderLimits{
			codexEntry("", "", weekly), codexEntry("codex_example", "Example Model", usedWindow(store.LimitWindow5h, 50, 0))}},
		"without buckets": {window(`"usedPercent":100,"windowDurationMins":300,"resetsAt":1798423200`),
			[]store.ProviderLimits{codexEntry("", "", usedWindow(store.LimitWindow5h, 100, 1798423200))}},
		"without a reset": {window(`"usedPercent":1,"windowDurationMins":300,"resetsAt":null`),
			[]store.ProviderLimits{codexEntry("", "", usedWindow(store.LimitWindow5h, 1, 0))}},
		"other window beside a known one": {
			`{"id":2,"result":{"rateLimits":{"primary":{"usedPercent":80,"windowDurationMins":15},"secondary":{"usedPercent":12,"windowDurationMins":10080,"resetsAt":1798932000}}}}`,
			[]store.ProviderLimits{codexEntry("", "", weekly)}},
	} {
		t.Run(name, func(t *testing.T) {
			requireEmpty := isolateTemporaryFiles(t)
			program := installCodex(t, tc.answer)
			got, reason := readCodex(context.Background(), program)
			slices.SortFunc(got, func(a, b store.ProviderLimits) int { return strings.Compare(a.Group, b.Group) })
			if reason != "" || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("limits = %+v, %q, want %+v", got, reason, tc.want)
			}
			data, err := json.Marshal(got)
			if err != nil || strings.Contains(string(data), markerPrefix) {
				t.Errorf("limits contain private data: %s, %v", data, err)
			}
			call := recordedCall(t, program)
			if !slices.Equal(call.Args, []string{"app-server"}) || call.Requests != fixture(t, "codex-requests.jsonl") {
				t.Errorf("call = %+v", call)
			}
			if call.Entries != 0 || !strings.HasPrefix(filepath.Base(call.Dir), workingDirectoryTag) {
				t.Errorf("codex ran in %s with %d entries, want an empty temporary directory", call.Dir, call.Entries)
			}
			requireEmpty()
		})
	}
}

func TestCodexReportsAReason(t *testing.T) {
	window := func(fields string) string {
		return fmt.Sprintf(`{"id":2,"result":{"rateLimits":{"primary":{%s}},"accountId":"MARKER-ACCOUNT"}}`, fields)
	}
	for name, tc := range map[string]struct {
		answer string
		want   Reason
	}{
		"signed out":           {`{"id":2,"error":{"code":-32600,"message":"codex account authentication required to read rate limits"}}`, ReasonNotSignedIn},
		"unknown method":       {`{"id":2,"error":{"code":-32601,"message":"MARKER-METHOD"}}`, ReasonUnsupported},
		"other error":          {`{"id":2,"error":{"code":-32603,"message":"MARKER-FAILURE"}}`, ReasonError},
		"failed handshake":     {`{"id":1,"error":{"code":-32600,"message":"MARKER-HANDSHAKE"}}`, ReasonError},
		"exit before answer":   {"exit", ReasonError},
		"not JSON":             {"MARKER-TEXT", ReasonMalformed},
		"no result":            {`{"id":2}`, ReasonMalformed},
		"null result":          {`{"id":2,"result":null}`, ReasonMalformed},
		"empty result":         {`{"id":2,"result":{}}`, ReasonMalformed},
		"list result":          {`{"id":2,"result":[]}`, ReasonMalformed},
		"flood":                {"flood", ReasonMalformed},
		"long line":            {"long line", ReasonMalformed},
		"missing share":        {window(`"windowDurationMins":300`), ReasonMalformed},
		"text share":           {window(`"usedPercent":"12","windowDurationMins":300`), ReasonMalformed},
		"negative share":       {window(`"usedPercent":-1,"windowDurationMins":300`), ReasonMalformed},
		"share above 100":      {window(`"usedPercent":101,"windowDurationMins":300`), ReasonMalformed},
		"reset out of range":   {window(`"usedPercent":1,"windowDurationMins":300,"resetsAt":1798932000000`), ReasonMalformed},
		"other window length":  {window(`"usedPercent":80,"windowDurationMins":15`), ReasonUnsupported},
		"unknown window":       {window(`"usedPercent":80,"windowDurationMins":null`), ReasonUnsupported},
		"no windows":           {`{"id":2,"result":{"rateLimits":{"primary":null,"secondary":null}}}`, ReasonUnsupported},
		"contradictory window": {`{"id":2,"result":{"rateLimits":{"primary":{"usedPercent":1,"windowDurationMins":300},"secondary":{"usedPercent":2,"windowDurationMins":300}}}}`, ReasonMalformed},
	} {
		t.Run(name, func(t *testing.T) {
			requireEmpty := isolateTemporaryFiles(t)
			program := installCodex(t, tc.answer)
			got, reason := readCodex(context.Background(), program)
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

func TestCodexIsNotInstalled(t *testing.T) {
	requireEmpty := isolateTemporaryFiles(t)
	for _, binary := range []string{"dumb-factory-missing-program", filepath.Join(t.TempDir(), "codex")} {
		if got, reason := readCodex(context.Background(), Program{Binary: binary}); got != nil || reason != ReasonNotInstalled {
			t.Errorf("limits = %+v, %q, want %q", got, reason, ReasonNotInstalled)
		}
	}
	requireEmpty()
}

func TestGroupLabelIsBounded(t *testing.T) {
	for name, want := range map[string]string{
		" Example ": "Example", "": "", "line\nbreak": "", strings.Repeat("x", 65): "", strings.Repeat("é", 64): strings.Repeat("é", 64),
	} {
		if got := displayName(name); got != want {
			t.Errorf("displayName(%q) = %q, want %q", name, got, want)
		}
	}
}
