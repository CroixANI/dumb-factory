package config

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func documentedJSON(t *testing.T, file, marker string) string {
	t.Helper()
	doc, err := os.ReadFile(filepath.Join("..", "..", file))
	if err != nil {
		t.Fatal(err)
	}
	_, section, found := strings.Cut(strings.ReplaceAll(string(doc), "\r\n", "\n"), marker)
	if !found {
		t.Fatalf("%s has no %q", file, marker)
	}
	_, example, found := strings.Cut(section, "```json\n")
	if !found {
		t.Fatalf("%s has no JSON example after %q", file, marker)
	}
	example, _, _ = strings.Cut(example, "```")
	return example
}

func loadDocumented(t *testing.T, file, marker string) *Config {
	t.Helper()
	cfg, err := loadJSON(t, documentedJSON(t, file, marker))
	if err != nil {
		t.Fatalf("documented example in %s: %v", file, err)
	}
	return cfg
}

func TestDocumentedRepositoryCommandsExample(t *testing.T) {
	cfg := loadDocumented(t, filepath.Join("docs", "tool-setup.md"), "\n### Repository commands\n")
	want := &RepositoryConfig{
		SetupCommands: [][]string{{"npm", "ci"}},
		Checks: []Check{
			{Name: "lint", Run: []string{"npm", "run", "lint"}},
			{Name: "test", Run: []string{"npm", "test"}},
			{Name: "build", Run: []string{"npm", "run", "build"}},
		},
		CheckTimeout: 900,
	}
	if !reflect.DeepEqual(cfg.Repository, want) {
		t.Fatalf("repository = %+v, want %+v", cfg.Repository, want)
	}
	if got := cfg.Repository.CheckPrograms(); !reflect.DeepEqual(got, []string{"npm"}) {
		t.Errorf("check programs = %v, want [npm]", got)
	}
	if got := cfg.Repository.EffectiveCheckTimeout(); got != 900*time.Second {
		t.Errorf("check timeout = %s, want 15m", got)
	}
	if cfg.Repo != "owner/web-app" || cfg.Coder.ResolvedCoder().Provider != ProviderClaude || !cfg.Reviewer.Enabled() {
		t.Errorf("repo = %q, coder = %+v, reviewer = %+v", cfg.Repo, cfg.Coder, cfg.Reviewer)
	}
	for _, binding := range cfg.Workers() {
		if binding.Skill.Explicit() {
			t.Errorf("worker %s has explicit skill path %q, want the resolved default", binding.Role, binding.Skill.Path)
		}
	}
}

func TestDocumentedReadmeRepositoryExample(t *testing.T) {
	cfg := loadDocumented(t, "README.md", "Add the repository's own commands")
	want := &RepositoryConfig{
		SetupCommands: [][]string{{"npm", "ci"}},
		Checks: []Check{
			{Name: "lint", Run: []string{"npm", "run", "lint"}},
			{Name: "test", Run: []string{"npm", "test"}},
		},
	}
	if !reflect.DeepEqual(cfg.Repository, want) {
		t.Fatalf("repository = %+v, want %+v", cfg.Repository, want)
	}
	if got := cfg.Repository.EffectiveCheckTimeout(); got != DefaultCheckTimeout {
		t.Errorf("check timeout = %s, want the default", got)
	}
}

func TestDocumentedCoderLabelPairsExample(t *testing.T) {
	cfg := loadDocumented(t, filepath.Join("docs", "tool-setup.md"), "\n### Coder settings per issue\n")
	if !cfg.CoderLabelsEnabled() || len(cfg.CoderLabelPairs) != 4 {
		t.Fatalf("coder label pairs = %+v", cfg.CoderLabelPairs)
	}
	cases := []struct {
		labels        []string
		model, effort string
	}{
		{labels: nil, model: "sonnet", effort: "high"},
		{labels: []string{"type:task", "agent:ready"}, model: "sonnet", effort: "high"},
		{labels: []string{"effort:medium"}, model: "sonnet", effort: "medium"},
		{labels: []string{"model:opus"}, model: "opus", effort: "high"},
		{labels: []string{"Model:OPUS"}, model: "opus", effort: "high"},
		{labels: []string{"model:haiku", "effort:low"}, model: "haiku", effort: "low"},
	}
	for _, tc := range cases {
		coder, err := cfg.CoderForIssue(7, tc.labels)
		if err != nil {
			t.Errorf("labels %v: %v", tc.labels, err)
			continue
		}
		if coder.Model != tc.model || coder.Effort != tc.effort || coder.Provider != ProviderClaude {
			t.Errorf("labels %v: coder = %+v, want %s with %s", tc.labels, coder, tc.model, tc.effort)
		}
	}
	for _, labels := range [][]string{{"model:haiku"}, {"effort:max"}, {"model:opus", "model:sonnet"}} {
		var labelErr *CoderLabelError
		if _, err := cfg.CoderForIssue(7, labels); !errors.As(err, &labelErr) || labelErr.Issue != 7 {
			t.Errorf("labels %v: err = %v, want a coder label error for issue #7", labels, err)
		}
	}
}
