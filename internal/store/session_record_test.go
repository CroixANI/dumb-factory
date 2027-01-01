package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

const sessionSecret = "sk-synthetic-secret-7f3a"

func sessionCost(v float64) *float64 { return &v }

func sampleSessionRecord() SessionRecord {
	return SessionRecord{
		Version:         SessionRecordVersion,
		Provider:        SessionProviderClaude,
		SessionID:       "0b5f6a2e-1c3d-4e5f-8a9b-0c1d2e3f4a5b",
		Category:        "orchestration",
		Tasks:           []string{"https://github.com/example/project/pull/12", "release 0.0.13"},
		Repository:      "example/project",
		RecordedAt:      time.Date(2027, 1, 2, 0, 15, 0, 0, time.UTC),
		Partial:         true,
		ApproximateDays: true,
		Usage: []SessionUsage{
			{Day: "2027-01-01", Model: "claude-opus-5-5", SessionTokens: SessionTokens{InputTokens: 240, OutputTokens: 50, CacheReadTokens: 200, CacheWriteTokens: 30}, CostUSD: sessionCost(3)},
			{Day: "2027-01-01", Model: "claude-sonnet-5-5", SessionTokens: SessionTokens{InputTokens: 10, OutputTokens: 5}, CostUSD: sessionCost(0)},
			{Day: "2027-01-02", Model: "claude-opus-5-5", SessionTokens: SessionTokens{InputTokens: 120, OutputTokens: 40, CacheReadTokens: 100}, CostUSD: sessionCost(2.5)},
		},
	}
}

func sampleCodexSessionRecord() SessionRecord {
	return SessionRecord{
		Version:    SessionRecordVersion,
		Provider:   SessionProviderCodex,
		SessionID:  "019b2c3d-4e5f-7a8b-9c0d-1e2f3a4b5c6d",
		Category:   "coding",
		Tasks:      []string{},
		RecordedAt: time.Date(2027, 1, 1, 9, 0, 0, 0, time.UTC),
		Usage: []SessionUsage{
			{Day: "2027-01-01", Model: "gpt-5.5-codex", SessionTokens: SessionTokens{InputTokens: 240, OutputTokens: 60, CacheReadTokens: 200, ReasoningTokens: 45}},
			{Day: "2027-01-01", Model: "gpt-5.5-mini", SessionTokens: SessionTokens{InputTokens: 30}},
		},
	}
}

func roundTripSessionRecord(t *testing.T, r SessionRecord) SessionRecord {
	t.Helper()
	data, err := EncodeSessionRecord(r)
	if err != nil {
		t.Fatalf("EncodeSessionRecord: %v", err)
	}
	got, err := DecodeSessionRecord(data)
	if err != nil {
		t.Fatalf("DecodeSessionRecord: %v", err)
	}
	if !reflect.DeepEqual(got, r) {
		t.Fatalf("round trip = %#v, want %#v", got, r)
	}
	return got
}

func mutateSessionJSON(t *testing.T, r SessionRecord, edit func(fields map[string]any)) []byte {
	t.Helper()
	data, err := EncodeSessionRecord(r)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	edit(fields)
	out, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func firstSessionUsage(fields map[string]any) map[string]any {
	return fields["usage"].([]any)[0].(map[string]any)
}

func TestSessionRecordRoundTripMatchesVersionOneFile(t *testing.T) {
	want, err := os.ReadFile(filepath.Join("testdata", "session-record-v1.json"))
	if err != nil {
		t.Fatal(err)
	}
	data, err := EncodeSessionRecord(sampleSessionRecord())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(data, want) {
		t.Fatalf("encoded record =\n%s\nwant\n%s", data, want)
	}
	got, err := DecodeSessionRecord(want)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, sampleSessionRecord()) {
		t.Fatalf("decoded = %#v", got)
	}
	roundTripSessionRecord(t, sampleCodexSessionRecord())
}

func TestSessionRecordNormalizesTimeAndTasksOnEncode(t *testing.T) {
	r := sampleCodexSessionRecord()
	r.Tasks = nil
	r.RecordedAt = time.Date(2027, 1, 1, 10, 0, 0, 0, time.FixedZone("CET", 3600))
	data, err := EncodeSessionRecord(r)
	if err != nil {
		t.Fatal(err)
	}
	got, err := DecodeSessionRecord(data)
	if err != nil {
		t.Fatal(err)
	}
	if got.Tasks == nil || len(got.Tasks) != 0 || !got.RecordedAt.Equal(r.RecordedAt) || got.RecordedAt.Location() != time.UTC {
		t.Fatalf("decoded tasks %#v at %v", got.Tasks, got.RecordedAt)
	}
	if SessionDay(time.Date(2027, 1, 1, 0, 30, 0, 0, time.FixedZone("CET", 3600))) != "2026-12-31" {
		t.Fatal("SessionDay does not use the UTC day")
	}
}

func TestSessionRecordTokenCategories(t *testing.T) {
	claude := roundTripSessionRecord(t, sampleSessionRecord()).Usage[0]
	codex := roundTripSessionRecord(t, sampleCodexSessionRecord()).Usage[0]
	if claude.InputTokens != 240 || codex.InputTokens != 240 || codex.ReasoningTokens != 45 || codex.OutputTokens != 60 {
		t.Fatalf("claude %#v codex %#v", claude.SessionTokens, codex.SessionTokens)
	}
	for name, tokens := range map[string]SessionTokens{
		"cache reads above input":       {InputTokens: 10, CacheReadTokens: 11},
		"cache writes above input":      {InputTokens: 10, CacheWriteTokens: 11},
		"both caches above input":       {InputTokens: 10, CacheReadTokens: 6, CacheWriteTokens: 5},
		"reasoning above output":        {OutputTokens: 4, ReasoningTokens: 5},
		"negative input":                {InputTokens: -1},
		"negative reasoning":            {OutputTokens: 1, ReasoningTokens: -1},
		"cache write with maximum read": {InputTokens: 1 << 62, CacheReadTokens: 1 << 62, CacheWriteTokens: 1},
	} {
		r := sampleCodexSessionRecord()
		r.Usage[0].SessionTokens = tokens
		if _, err := EncodeSessionRecord(r); !errors.Is(err, ErrInvalidSessionRecord) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

func TestSessionRecordKeepsUnknownAndZeroCostApart(t *testing.T) {
	data, err := EncodeSessionRecord(sampleCodexSessionRecord())
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(data, []byte("cost_usd")) {
		t.Fatalf("unknown cost is encoded:\n%s", data)
	}
	zero := roundTripSessionRecord(t, sampleSessionRecord()).Usage[1].CostUSD
	if zero == nil || *zero != 0 {
		t.Fatalf("zero cost = %v", zero)
	}
	for name, edit := range map[string]func(map[string]any){
		"null cost":     func(f map[string]any) { firstSessionUsage(f)["cost_usd"] = nil },
		"negative cost": func(f map[string]any) { firstSessionUsage(f)["cost_usd"] = -0.01 },
		"text cost":     func(f map[string]any) { firstSessionUsage(f)["cost_usd"] = "3" },
	} {
		if _, err := DecodeSessionRecord(mutateSessionJSON(t, sampleSessionRecord(), edit)); !errors.Is(err, ErrInvalidSessionRecord) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

func TestSessionRecordCoverageMarks(t *testing.T) {
	for _, marks := range [][2]bool{{false, false}, {true, false}, {false, true}, {true, true}} {
		r := sampleSessionRecord()
		r.Partial, r.ApproximateDays = marks[0], marks[1]
		got := roundTripSessionRecord(t, r)
		if got.Partial != marks[0] || got.ApproximateDays != marks[1] {
			t.Fatalf("marks %v decoded as %v %v", marks, got.Partial, got.ApproximateDays)
		}
	}
	for _, key := range []string{"partial", "approximate_days"} {
		data := mutateSessionJSON(t, sampleSessionRecord(), func(f map[string]any) { delete(f, key) })
		if _, err := DecodeSessionRecord(data); !errors.Is(err, ErrInvalidSessionRecord) {
			t.Errorf("missing %s: err = %v", key, err)
		}
	}
}

func TestSessionRecordRejectsInvalidIDs(t *testing.T) {
	for _, id := range []string{"", ".", "..", "../root", "a/b", `a\b`, "a.json", "-flag", "_x", "C:x", "a b", "séance", strings.Repeat("a", 129)} {
		if ValidSessionID(id) {
			t.Errorf("ValidSessionID(%q) = true", id)
		}
		r := sampleSessionRecord()
		r.SessionID = id
		if _, err := EncodeSessionRecord(r); !errors.Is(err, ErrInvalidSessionRecord) {
			t.Errorf("encode %q: err = %v", id, err)
		}
		data := mutateSessionJSON(t, sampleSessionRecord(), func(f map[string]any) { f["session_id"] = id })
		if _, err := DecodeSessionRecord(data); !errors.Is(err, ErrInvalidSessionRecord) {
			t.Errorf("decode %q: err = %v", id, err)
		}
	}
	if !ValidSessionID(strings.Repeat("a", 128)) || !ValidSessionID("019b2c3d_4e5f") {
		t.Fatal("valid IDs are rejected")
	}
}

func TestSessionRecordRejectsUnsupportedVersions(t *testing.T) {
	for _, version := range []int{0, 2, 99} {
		data := mutateSessionJSON(t, sampleSessionRecord(), func(f map[string]any) {
			f["version"] = version
			f["new_field"] = true
		})
		if _, err := DecodeSessionRecord(data); !errors.Is(err, ErrUnsupportedSessionRecord) {
			t.Errorf("version %d: err = %v", version, err)
		}
		r := sampleSessionRecord()
		r.Version = version
		if _, err := EncodeSessionRecord(r); !errors.Is(err, ErrUnsupportedSessionRecord) {
			t.Errorf("encode version %d: err = %v", version, err)
		}
	}
	for name, edit := range map[string]func(map[string]any){
		"missing": func(f map[string]any) { delete(f, "version") },
		"text":    func(f map[string]any) { f["version"] = "1" },
		"null":    func(f map[string]any) { f["version"] = nil },
	} {
		if _, err := DecodeSessionRecord(mutateSessionJSON(t, sampleSessionRecord(), edit)); !errors.Is(err, ErrInvalidSessionRecord) {
			t.Errorf("%s version: err = %v", name, err)
		}
	}
}

func TestSessionRecordRejectsInvalidFields(t *testing.T) {
	for name, edit := range map[string]func(*SessionRecord){
		"provider":          func(r *SessionRecord) { r.Provider = "agy" },
		"category":          func(r *SessionRecord) { r.Category = "testing" },
		"empty task":        func(r *SessionRecord) { r.Tasks = []string{""} },
		"duplicate task":    func(r *SessionRecord) { r.Tasks = []string{"a", "a"} },
		"unsorted tasks":    func(r *SessionRecord) { r.Tasks = []string{"b", "a"} },
		"repository":        func(r *SessionRecord) { r.Repository = "example" },
		"missing time":      func(r *SessionRecord) { r.RecordedAt = time.Time{} },
		"no usage":          func(r *SessionRecord) { r.Usage = nil },
		"day":               func(r *SessionRecord) { r.Usage[0].Day = "2027-1-1" },
		"empty model":       func(r *SessionRecord) { r.Usage[0].Model = "" },
		"duplicate entry":   func(r *SessionRecord) { r.Usage[1] = r.Usage[0] },
		"unsorted days":     func(r *SessionRecord) { r.Usage[0], r.Usage[2] = r.Usage[2], r.Usage[0] },
		"unsorted models":   func(r *SessionRecord) { r.Usage[0], r.Usage[1] = r.Usage[1], r.Usage[0] },
		"model with prompt": func(r *SessionRecord) { r.Usage[0].Model = "use " + sessionSecret },
	} {
		r := sampleSessionRecord()
		r.Usage = slices.Clone(r.Usage)
		edit(&r)
		if _, err := EncodeSessionRecord(r); !errors.Is(err, ErrInvalidSessionRecord) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	for name, data := range map[string]string{
		"not an object": `[1]`,
		"local time":    strings.Replace(mustReadSessionFixture(t), `00:15:00Z`, `01:15:00+01:00`, 1),
		"trailing data": mustReadSessionFixture(t) + `{}`,
		"invalid UTF-8": strings.Replace(mustReadSessionFixture(t), "release", "rel\xffease", 1),
		"missing model": strings.Replace(mustReadSessionFixture(t), `"model": "claude-sonnet-5-5",`, ``, 1),
	} {
		if _, err := DecodeSessionRecord([]byte(data)); !errors.Is(err, ErrInvalidSessionRecord) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

func mustReadSessionFixture(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "session-record-v1.json"))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func sortedSessionKeys(fields map[string]json.RawMessage) []string {
	keys := make([]string, 0, len(fields))
	for key := range fields {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

func TestSessionRecordHoldsNoPrivateContent(t *testing.T) {
	data, err := EncodeSessionRecord(sampleSessionRecord())
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	var usage []map[string]json.RawMessage
	if err := json.Unmarshal(fields["usage"], &usage); err != nil {
		t.Fatal(err)
	}
	wantRecord := append(slices.Clone(sessionRecordRequiredKeys), sessionRecordOptionalKeys...)
	wantUsage := append(slices.Clone(sessionUsageRequiredKeys), sessionUsageOptionalKeys...)
	slices.Sort(wantRecord)
	slices.Sort(wantUsage)
	if got := sortedSessionKeys(fields); !slices.Equal(got, wantRecord) {
		t.Fatalf("record keys = %v", got)
	}
	if got := sortedSessionKeys(usage[0]); !slices.Equal(got, wantUsage) {
		t.Fatalf("usage keys = %v", got)
	}
	for name, edit := range map[string]func(map[string]any){
		"prompt":          func(f map[string]any) { f["prompt"] = sessionSecret },
		"title case":      func(f map[string]any) { f["Prompt"] = sessionSecret },
		"file name":       func(f map[string]any) { firstSessionUsage(f)["file"] = sessionSecret + ".txt" },
		"tool result":     func(f map[string]any) { f["usage"] = append(f["usage"].([]any), sessionSecret) },
		"path in model":   func(f map[string]any) { firstSessionUsage(f)["model"] = "home/user/" + sessionSecret },
		"path in session": func(f map[string]any) { f["session_id"] = "../" + sessionSecret },
	} {
		_, err := DecodeSessionRecord(mutateSessionJSON(t, sampleSessionRecord(), edit))
		if !errors.Is(err, ErrInvalidSessionRecord) || strings.Contains(err.Error(), sessionSecret) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	duplicate := strings.Replace(mustReadSessionFixture(t), `"partial": true,`, `"partial": true, "partial": false,`, 1)
	if _, err := DecodeSessionRecord([]byte(duplicate)); !errors.Is(err, ErrInvalidSessionRecord) {
		t.Fatalf("duplicate key: err = %v", err)
	}
	if got := SessionCategories(); !slices.Equal(got, []string{"planning", "orchestration", "coding", "review", "operations", "other"}) {
		t.Fatalf("categories = %v", got)
	}
}
