package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadSaveRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "nested", "config.json")

	// Missing file returns (nil, nil).
	got, err := Load(path)
	if err != nil {
		t.Fatalf("Load missing file error: %v", err)
	}
	if got != nil {
		t.Fatalf("expected nil config for missing file, got %+v", got)
	}

	want := &Config{
		Repo:          "CroixANI/dumb-factory",
		Coder:         "claude",
		WorkflowSkill: ".agents/skills/implement-issue/SKILL.md",
		PollInterval:  45,
		IssueLabel:    "agent:ready",
		LogDir:        "/tmp/df-logs",
	}
	if err := Save(path, want); err != nil {
		t.Fatalf("Save error: %v", err)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat saved file error: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("expected file permissions 0600, got %o", perm)
	}

	loaded, err := Load(path)
	if err != nil {
		t.Fatalf("Load saved file error: %v", err)
	}
	if *loaded != *want {
		t.Errorf("round-trip mismatch:\ngot:  %+v\nwant: %+v", loaded, want)
	}
}

func TestEffectiveDefaults(t *testing.T) {
	cfg := &Config{}
	if got := cfg.EffectivePollInterval(); got != DefaultPollInterval {
		t.Errorf("EffectivePollInterval() = %d, want %d", got, DefaultPollInterval)
	}

	cfg.PollInterval = 15
	if got := cfg.EffectivePollInterval(); got != 15 {
		t.Errorf("EffectivePollInterval() = %d, want 15", got)
	}

	if got := cfg.EffectiveLogDir(); got == "" || got == DefaultLogDir {
		// ExpandHome expands "~/" when UserHomeDir succeeds.
		if home, err := os.UserHomeDir(); err == nil && got != filepath.Join(home, DefaultLogDir[2:]) {
			t.Errorf("EffectiveLogDir() = %q, want under home %q", got, home)
		}
	}

	cfg.LogDir = "/var/tmp/custom-logs"
	if got := cfg.EffectiveLogDir(); got != "/var/tmp/custom-logs" {
		t.Errorf("EffectiveLogDir() = %q, want /var/tmp/custom-logs", got)
	}
}
