package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func loadLimits(t *testing.T, object string) (*Config, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	content := `{"repo":"o/r","coder":"claude","reviewer":{"provider":"agy"}`
	if object != "" {
		content += `,"provider_limits":` + object
	}
	if err := os.WriteFile(path, []byte(content+"}"), 0o600); err != nil {
		t.Fatal(err)
	}
	return Load(path)
}

func TestProviderLimitsConfig(t *testing.T) {
	for name, tc := range map[string]struct {
		object    string
		providers []string
		minutes   int
	}{
		"absent object":      {"", []string{ProviderClaude}, 10},
		"null object":        {"null", []string{ProviderClaude}, 10},
		"empty object":       {"{}", []string{ProviderClaude}, 10},
		"null providers":     {`{"providers":null}`, []string{ProviderClaude}, 10},
		"no providers":       {`{"providers":[]}`, []string{}, 10},
		"listed":             {`{"providers":["codex","claude"]}`, []string{ProviderClaude, ProviderCodex}, 10},
		"alias and repeated": {`{"providers":["agy"," Antigravity ","CODEX"]}`, []string{ProviderAntigravity, ProviderCodex}, 10},
		"shortest interval":  {`{"poll_minutes":5}`, []string{ProviderClaude}, 5},
		"longest interval":   {`{"poll_minutes":15}`, []string{ProviderClaude}, 15},
	} {
		t.Run(name, func(t *testing.T) {
			cfg, err := loadLimits(t, tc.object)
			if err != nil {
				t.Fatal(err)
			}
			for _, stage := range []string{"loaded", "saved"} {
				if got := cfg.LimitProviders(); !reflect.DeepEqual(got, tc.providers) {
					t.Errorf("%s providers = %v, want %v", stage, got, tc.providers)
				}
				if got := cfg.LimitPollInterval(); got != time.Duration(tc.minutes)*time.Minute {
					t.Errorf("%s interval = %v, want %d minutes", stage, got, tc.minutes)
				}
				path := filepath.Join(t.TempDir(), "config.json")
				if err := Save(path, cfg); err != nil {
					t.Fatal(err)
				}
				if cfg, err = Load(path); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestProviderLimitsConfigRejectsInvalidValues(t *testing.T) {
	for name, tc := range map[string]struct{ object, want string }{
		"unknown provider": {`{"providers":["claude","gemini"]}`, `unknown provider "gemini"`},
		"empty provider":   {`{"providers":[""]}`, `unknown provider ""`},
		"zero interval":    {`{"poll_minutes":0}`, "between 5 and 15, got 0"},
		"short interval":   {`{"poll_minutes":4}`, "between 5 and 15, got 4"},
		"long interval":    {`{"poll_minutes":16}`, "between 5 and 15, got 16"},
		"fraction":         {`{"poll_minutes":7.5}`, "poll_minutes"},
		"provider string":  {`{"providers":"codex"}`, "providers"},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := loadLimits(t, tc.object); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestLimitProvidersFollowTheRoles(t *testing.T) {
	codex := AgentConfig{Provider: ProviderCodex}
	antigravity := AgentConfig{Provider: "agy"}
	for name, tc := range map[string]struct {
		cfg  Config
		want []string
	}{
		"both roles":        {Config{Coder: codex, Reviewer: &ReviewerConfig{AgentConfig: AgentConfig{Provider: ProviderClaude}}}, []string{ProviderClaude, ProviderCodex}},
		"disabled reviewer": {Config{Coder: codex, Reviewer: &ReviewerConfig{}}, []string{ProviderCodex}},
		"only Antigravity":  {Config{Coder: antigravity}, []string{}},
	} {
		t.Run(name, func(t *testing.T) {
			if got := tc.cfg.LimitProviders(); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("providers = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestProviderBinaryPrefersTheCoder(t *testing.T) {
	cfg := Config{
		Coder:    AgentConfig{Provider: ProviderCodex, Binary: "/coder/codex"},
		Reviewer: &ReviewerConfig{AgentConfig: AgentConfig{Provider: ProviderCodex, Binary: "/reviewer/codex"}},
	}
	if got := cfg.ProviderBinary(ProviderCodex); got != "/coder/codex" {
		t.Errorf("binary = %q, want the coder's", got)
	}
	cfg.Coder = AgentConfig{Provider: ProviderClaude}
	if got := cfg.ProviderBinary(ProviderCodex); got != "/reviewer/codex" {
		t.Errorf("binary = %q, want the reviewer's", got)
	}
	cfg.Reviewer = nil
	for provider, want := range map[string]string{ProviderCodex: "codex", ProviderAntigravity: "agy", ProviderClaude: "claude"} {
		if got := cfg.ProviderBinary(provider); got != want {
			t.Errorf("%s binary = %q, want %q", provider, got, want)
		}
	}
}

func TestDocumentedProviderLimitsExample(t *testing.T) {
	guide, err := os.ReadFile(filepath.Join("..", "..", "docs", "tool-setup.md"))
	if err != nil {
		t.Fatal(err)
	}
	_, section, _ := strings.Cut(string(guide), "\n### Provider limit reads\n")
	_, example, _ := strings.Cut(section, "```json\n")
	example, _, _ = strings.Cut(example, "```")
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(example), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil || cfg.ProviderLimits == nil {
		t.Fatalf("documented example = %+v, %v", cfg, err)
	}
	if got := cfg.LimitProviders(); !reflect.DeepEqual(got, []string{ProviderCodex}) || cfg.LimitPollInterval() != 10*time.Minute {
		t.Errorf("documented example reads %v every %s", got, cfg.LimitPollInterval())
	}
}
