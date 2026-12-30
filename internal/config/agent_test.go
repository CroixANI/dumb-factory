package config

import (
	_ "embed"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

//go:embed testdata/nested-agents.json
var nestedAgentsJSON string

func loadFromString(t *testing.T, raw string) *Config {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	return cfg
}

func TestLoadNestedCoderAndReviewer(t *testing.T) {
	cfg := loadFromString(t, nestedAgentsJSON)

	wantCoder := AgentConfig{Provider: "claude", Model: "sonnet", Effort: "high"}
	if cfg.Coder != wantCoder {
		t.Errorf("Coder = %+v, want %+v", cfg.Coder, wantCoder)
	}
	if got := cfg.Coder.EffectiveBinary(); got != "claude" {
		t.Errorf("Coder.EffectiveBinary() = %q, want claude", got)
	}
	if cfg.Reviewer == nil {
		t.Fatal("Reviewer = nil, want configured reviewer")
	}
	wantReviewer := ReviewerConfig{
		AgentConfig: AgentConfig{Provider: "antigravity", Model: "gemini-4-neon", Effort: "high", Skill: "r.md"},
		MaxRounds:   3,
	}
	if *cfg.Reviewer != wantReviewer {
		t.Errorf("Reviewer = %+v, want %+v", *cfg.Reviewer, wantReviewer)
	}
	if got := cfg.Reviewer.EffectiveBinary(); got != "agy" {
		t.Errorf("Reviewer.EffectiveBinary() = %q, want agy", got)
	}
	if !cfg.Reviewer.Enabled() {
		t.Error("Reviewer.Enabled() = false, want true")
	}
	if got := cfg.Reviewer.ReviewSkill(); got != (SkillRef{Name: SkillReviewPR, Path: "r.md"}) {
		t.Errorf("Reviewer.ReviewSkill() = %+v, want r.md", got)
	}
}

func TestLoadLegacyStringCoder(t *testing.T) {
	cfg := loadFromString(t, `{"repo":"o/r","coder":"claude","workflow_skill":"s.md"}`)
	want := AgentConfig{Provider: "claude", Binary: "claude"}
	if cfg.Coder != want {
		t.Errorf("Coder = %+v, want %+v", cfg.Coder, want)
	}
	if got := cfg.Coder.EffectiveBinary(); got != "claude" {
		t.Errorf("EffectiveBinary() = %q, want claude", got)
	}
	if cfg.Reviewer.Enabled() {
		t.Error("Reviewer.Enabled() = true, want false when reviewer omitted")
	}
}

func TestAgentConfigUnmarshalLegacyString(t *testing.T) {
	tests := []struct {
		raw          string
		want         AgentConfig
		wantProvider string
	}{
		{`"claude"`, AgentConfig{Provider: "claude", Binary: "claude"}, "claude"},
		{`"agy"`, AgentConfig{Provider: "antigravity", Binary: "agy"}, "antigravity"},
		{`"/usr/local/bin/codex"`, AgentConfig{Provider: "codex", Binary: "/usr/local/bin/codex"}, "codex"},
		{`"CODEX.EXE"`, AgentConfig{Provider: "codex", Binary: "CODEX.EXE"}, "codex"},
		{`"Agy.Exe"`, AgentConfig{Provider: "antigravity", Binary: "Agy.Exe"}, "antigravity"},
		{`"my-coder"`, AgentConfig{Binary: "my-coder"}, ""},
		{`""`, AgentConfig{}, ""},
		{`  "claude"  `, AgentConfig{Provider: "claude", Binary: "claude"}, "claude"},
	}
	for _, tc := range tests {
		t.Run(tc.raw, func(t *testing.T) {
			var a AgentConfig
			if err := json.Unmarshal([]byte(tc.raw), &a); err != nil {
				t.Fatalf("Unmarshal: %v", err)
			}
			if a != tc.want {
				t.Errorf("got %+v, want %+v", a, tc.want)
			}
			if got := a.EffectiveProvider(); got != tc.wantProvider {
				t.Errorf("EffectiveProvider() = %q, want %q", got, tc.wantProvider)
			}
		})
	}
}

func TestAgentConfigUnmarshalInvalid(t *testing.T) {
	for _, raw := range []string{`123`, `["claude"]`, `{"provider": 5}`} {
		var a AgentConfig
		if err := json.Unmarshal([]byte(raw), &a); err == nil {
			t.Errorf("Unmarshal(%s) error = nil, want error", raw)
		}
		var r ReviewerConfig
		if err := json.Unmarshal([]byte(raw), &r); err == nil {
			t.Errorf("ReviewerConfig Unmarshal(%s) error = nil, want error", raw)
		}
	}
}

func TestEffectiveProviderAndBinary(t *testing.T) {
	tests := []struct {
		name         string
		cfg          AgentConfig
		wantProvider string
		wantBinary   string
	}{
		{"claude", AgentConfig{Provider: "claude"}, "claude", "claude"},
		{"antigravity", AgentConfig{Provider: "antigravity"}, "antigravity", "agy"},
		{"agy", AgentConfig{Provider: "agy"}, "antigravity", "agy"},
		{"codex", AgentConfig{Provider: "codex"}, "codex", "codex"},
		{"case-insensitive", AgentConfig{Provider: " Claude "}, "claude", "claude"},
		{"upper agy", AgentConfig{Provider: "AGY"}, "antigravity", "agy"},
		{"explicit binary override", AgentConfig{Provider: "antigravity", Binary: "/custom/bin/agy"}, "antigravity", "/custom/bin/agy"},
		{"provider inferred from binary", AgentConfig{Binary: "/opt/bin/codex"}, "codex", "/opt/bin/codex"},
		{"agy inferred from binary", AgentConfig{Binary: "agy"}, "antigravity", "agy"},
		{"unknown binary", AgentConfig{Binary: "my-coder"}, "", "my-coder"},
		{"unknown provider", AgentConfig{Provider: "Other"}, "other", "Other"},
		{"empty", AgentConfig{}, "", ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.cfg.EffectiveProvider(); got != tc.wantProvider {
				t.Errorf("EffectiveProvider() = %q, want %q", got, tc.wantProvider)
			}
			if got := tc.cfg.EffectiveBinary(); got != tc.wantBinary {
				t.Errorf("EffectiveBinary() = %q, want %q", got, tc.wantBinary)
			}
		})
	}
}

func TestReviewerDefaultsAndDisabled(t *testing.T) {
	var nilReviewer *ReviewerConfig
	if nilReviewer.Enabled() {
		t.Error("nil reviewer Enabled() = true, want false")
	}
	if got := nilReviewer.ReviewSkill(); got != (SkillRef{Name: SkillReviewPR}) {
		t.Errorf("nil ReviewSkill() = %+v, want the omitted review-pr skill", got)
	}
	if got := nilReviewer.EffectiveMaxRounds(); got != DefaultMaxReviewRounds {
		t.Errorf("nil EffectiveMaxRounds() = %d, want %d", got, DefaultMaxReviewRounds)
	}

	empty := &ReviewerConfig{AgentConfig: AgentConfig{Model: "m", Skill: "  "}, MaxRounds: 5}
	if empty.Enabled() {
		t.Error("reviewer without provider/binary Enabled() = true, want false")
	}

	r := &ReviewerConfig{AgentConfig: AgentConfig{Provider: "codex", Skill: "  "}}
	if !r.Enabled() {
		t.Error("Enabled() = false, want true")
	}
	if got := r.ReviewSkill(); got != (SkillRef{Name: SkillReviewPR}) {
		t.Errorf("ReviewSkill() = %+v, want the omitted review-pr skill", got)
	}
	for _, rounds := range []int{0, -1} {
		r.MaxRounds = rounds
		if got := r.EffectiveMaxRounds(); got != DefaultMaxReviewRounds {
			t.Errorf("EffectiveMaxRounds() with %d = %d, want %d", rounds, got, DefaultMaxReviewRounds)
		}
	}
	r.MaxRounds = 7
	if got := r.EffectiveMaxRounds(); got != 7 {
		t.Errorf("EffectiveMaxRounds() = %d, want 7", got)
	}
	if !(&ReviewerConfig{AgentConfig: AgentConfig{Binary: "agy"}}).Enabled() {
		t.Error("reviewer with only binary Enabled() = false, want true")
	}
}

func TestLoadReviewerEmptyObjectDisabled(t *testing.T) {
	cfg := loadFromString(t, `{"repo":"o/r","coder":"claude","reviewer":{"provider":"","binary":"  "}}`)
	if cfg.Reviewer == nil {
		t.Fatal("Reviewer = nil, want non-nil empty reviewer")
	}
	if cfg.Reviewer.Enabled() {
		t.Error("Enabled() = true, want false for empty provider and binary")
	}
}

func TestReviewerUnmarshalLegacyString(t *testing.T) {
	var r ReviewerConfig
	if err := json.Unmarshal([]byte(`"agy"`), &r); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	want := ReviewerConfig{AgentConfig: AgentConfig{Provider: "antigravity", Binary: "agy"}}
	if r != want {
		t.Errorf("got %+v, want %+v", r, want)
	}
}

func TestSaveNestedOmitsEmptyFields(t *testing.T) {
	out := filepath.Join(t.TempDir(), "out.json")
	if err := Save(out, &Config{Repo: "o/r", Coder: AgentConfig{Provider: "claude"}}); err != nil {
		t.Fatalf("Save: %v", err)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("read saved config: %v", err)
	}
	s := string(data)
	if !strings.Contains(s, `"provider": "claude"`) {
		t.Errorf("expected nested coder provider, got:\n%s", s)
	}
	for _, key := range []string{"reviewer", "transport", "binary", "model", "effort", "max_rounds"} {
		if strings.Contains(s, `"`+key+`"`) {
			t.Errorf("expected %s to be omitted, got:\n%s", key, s)
		}
	}
}

func TestReviewTransportSelection(t *testing.T) {
	for raw, want := range map[string]string{
		`"agy"`: "headless", `{"provider":"codex","transport":"headless"}`: "headless",
		`{"provider":"antigravity","transport":"acp"}`: "acp", `{"binary":"/opt/agy","transport":"acp"}`: "acp",
	} {
		cfg := loadFromString(t, `{"reviewer":`+raw+`}`)
		if got := cfg.Reviewer.EffectiveTransport(); got != want {
			t.Errorf("%s selected %q", raw, got)
		}
	}
	for _, raw := range []string{
		`{"reviewer":{"provider":"claude","transport":"acp"}}`,
		`{"reviewer":{"provider":"codex","transport":"acp"}}`,
		`{"reviewer":{"transport":"acp"}}`,
		`{"reviewer":{"provider":"agy","transport":"auto"}}`,
	} {
		var cfg Config
		if err := json.Unmarshal([]byte(raw), &cfg); err == nil {
			t.Errorf("accepted %s", raw)
		}
	}
}

func TestCoderTransportSelection(t *testing.T) {
	for raw, want := range map[string]string{
		`"agy"`:                      "headless",
		`{"provider":"antigravity"}`: "headless",
		`{"provider":"codex","transport":"headless"}`:              "headless",
		`{"provider":" AGY ","binary":"custom","transport":"acp"}`: "acp",
		`{"binary":"/opt/Agy.Exe","transport":"acp"}`:              "acp",
	} {
		cfg := loadFromString(t, `{"coder":`+raw+`}`)
		if got := cfg.Coder.ResolvedCoder().EffectiveTransport(); got != want {
			t.Errorf("%s selected %q, want %q", raw, got, want)
		}
	}
	for _, raw := range []string{
		`{"provider":"claude","binary":"agy","transport":"acp"}`,
		`{"provider":"codex","transport":"acp"}`,
		`{"binary":"custom","transport":"acp"}`,
		`{"transport":"acp"}`,
		`{"provider":"agy","transport":"auto"}`,
	} {
		var cfg Config
		err := json.Unmarshal([]byte(`{"coder":`+raw+`}`), &cfg)
		if err == nil || !strings.Contains(err.Error(), "unsupported coder transport") {
			t.Errorf("%s returned %v, want unsupported coder transport", raw, err)
		}
	}
}
