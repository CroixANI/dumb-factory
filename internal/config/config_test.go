package config

import (
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

func TestLoadSaveRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "nested", "config.json")

	got, err := Load(path)
	if err != nil {
		t.Fatalf("Load missing file error: %v", err)
	}
	if got != nil {
		t.Fatalf("expected nil config for missing file, got %+v", got)
	}

	want := &Config{
		Repo:  "CroixANI/dumb-factory",
		Coder: AgentConfig{Provider: "claude", Model: "sonnet", Effort: "high"},
		Reviewer: &ReviewerConfig{
			AgentConfig: AgentConfig{Provider: "antigravity", Model: "gemini-4-neon", Effort: "high", Skill: "review.md"},
			MaxRounds:   2,
		},
		WorkflowSkill:   ".agents/skills/implement-issue/SKILL.md",
		PollInterval:    45,
		IssueLabel:      "agent:ready",
		LogDir:          "/tmp/df-logs",
		Slots:           3,
		MaxOpenIssuePRs: 4,
		CoderTimeout:    60,

		AutoCloseFeatures:   true,
		AutoCloseMilestone:  true,
		AutoArchiveOpenSpec: true,
		ArchiveSkill:        ".agents/skills/custom-archive/SKILL.md",
	}
	if err := Save(path, want); err != nil {
		t.Fatalf("Save error: %v", err)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat saved file error: %v", err)
	}
	if perm := info.Mode().Perm(); runtime.GOOS != "windows" && perm != 0o600 {
		t.Errorf("expected file permissions 0600, got %o", perm)
	}

	loaded, err := Load(path)
	if err != nil {
		t.Fatalf("Load saved file error: %v", err)
	}
	if !reflect.DeepEqual(loaded, want) {
		t.Errorf("round-trip mismatch:\ngot:  %+v\nwant: %+v", loaded, want)
	}
}

func TestLoadMaxOpenIssuePRs(t *testing.T) {
	for _, tc := range []struct {
		name, json string
		want       int
		invalid    bool
	}{
		{"omitted", "{}", 0, false},
		{"disabled", `{"max_open_issue_prs":0}`, 0, false},
		{"enabled", `{"max_open_issue_prs":3}`, 3, false},
		{"negative", `{"max_open_issue_prs":-1}`, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.json")
			if err := os.WriteFile(path, []byte(tc.json), 0o600); err != nil {
				t.Fatal(err)
			}
			cfg, err := Load(path)
			if tc.invalid {
				if cfg != nil || err == nil || !strings.Contains(err.Error(), "max_open_issue_prs") {
					t.Fatalf("invalid limit loaded as %+v, error %v", cfg, err)
				}
				return
			}
			if err != nil || cfg == nil || cfg.MaxOpenIssuePRs != tc.want {
				t.Fatalf("loaded %+v, error %v, want limit %d", cfg, err, tc.want)
			}
		})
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
		if home, err := os.UserHomeDir(); err == nil && got != filepath.Join(home, DefaultLogDir[2:]) {
			t.Errorf("EffectiveLogDir() = %q, want under home %q", got, home)
		}
	}

	cfg.LogDir = "/var/tmp/custom-logs"
	if got := cfg.EffectiveLogDir(); got != "/var/tmp/custom-logs" {
		t.Errorf("EffectiveLogDir() = %q, want /var/tmp/custom-logs", got)
	}
}

func TestEffectiveSlots(t *testing.T) {
	tests := []struct {
		slots int
		want  int
	}{
		{0, DefaultSlots},
		{-2, DefaultSlots},
		{1, 1},
		{4, 4},
	}
	for _, tc := range tests {
		cfg := &Config{Slots: tc.slots}
		if got := cfg.EffectiveSlots(); got != tc.want {
			t.Errorf("EffectiveSlots() with Slots=%d = %d, want %d", tc.slots, got, tc.want)
		}
	}
}

func TestLoadWithoutSlotsIsBackwardsCompatible(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	legacy := `{"repo":"o/r","coder":"claude","workflow_skill":"s.md","poll_interval":30}`
	if err := os.WriteFile(path, []byte(legacy), 0o600); err != nil {
		t.Fatalf("write legacy config: %v", err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load legacy config: %v", err)
	}
	if cfg.Slots != 0 {
		t.Errorf("Slots = %d, want 0 when omitted", cfg.Slots)
	}
	if got := cfg.EffectiveSlots(); got != DefaultSlots {
		t.Errorf("EffectiveSlots() = %d, want %d", got, DefaultSlots)
	}

	out := filepath.Join(t.TempDir(), "out.json")
	if err := Save(out, &Config{Repo: "o/r"}); err != nil {
		t.Fatalf("Save: %v", err)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("read saved config: %v", err)
	}
	if strings.Contains(string(data), "slots") {
		t.Errorf("expected slots to be omitted, got:\n%s", data)
	}
}

func TestArchiveSkillRef(t *testing.T) {
	tests := []struct {
		name  string
		skill string
		want  string
	}{
		{"empty", "", ""},
		{"whitespace", "  \t\n", ""},
		{"custom", "skills/archive.md", "skills/archive.md"},
		{"trimmed", "  skills/archive.md  ", "skills/archive.md"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &Config{ArchiveSkill: tc.skill}
			archive, ok := cfg.Worker(RoleArchive)
			if !ok || archive.Skill != (SkillRef{Name: SkillArchiveMilestone, Path: tc.want}) {
				t.Errorf("Worker(archive).Skill = %+v, %v, want path %q", archive.Skill, ok, tc.want)
			}
		})
	}
}

func TestLifecycleFlagsDefaultFalse(t *testing.T) {
	cfg := &Config{}
	if cfg.AutoCloseFeatures || cfg.AutoCloseMilestone || cfg.AutoArchiveOpenSpec {
		t.Errorf("expected lifecycle flags to default to false, got %+v", cfg)
	}
}

func TestLoadWithoutLifecycleFieldsIsBackwardsCompatible(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	legacy := `{"repo":"o/r","coder":"claude","workflow_skill":"s.md","poll_interval":30,"slots":2}`
	if err := os.WriteFile(path, []byte(legacy), 0o600); err != nil {
		t.Fatalf("write legacy config: %v", err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load legacy config: %v", err)
	}
	if cfg.AutoCloseFeatures || cfg.AutoCloseMilestone || cfg.AutoArchiveOpenSpec || cfg.CompareArchivePlans {
		t.Errorf("expected lifecycle flags false when omitted, got %+v", cfg)
	}
	if cfg.ArchiveSkill != "" {
		t.Errorf("ArchiveSkill = %q, want empty when omitted", cfg.ArchiveSkill)
	}
	if archive, _ := cfg.Worker(RoleArchive); archive.Skill.Explicit() {
		t.Errorf("Worker(archive).Skill = %+v, want an omitted path", archive.Skill)
	}

	out := filepath.Join(t.TempDir(), "out.json")
	if err := Save(out, &Config{Repo: "o/r"}); err != nil {
		t.Fatalf("Save: %v", err)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("read saved config: %v", err)
	}
	for _, key := range []string{"auto_close_features", "auto_close_milestone", "auto_archive_openspec", "archive_skill", "compare_archive_plans"} {
		if strings.Contains(string(data), key) {
			t.Errorf("expected %s to be omitted, got:\n%s", key, data)
		}
	}
}

func TestCompareArchivePlansRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	data := `{"repo":"o/r","coder":"claude","workflow_skill":"s.md","auto_archive_openspec":true,"compare_archive_plans":true}`
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.CompareArchivePlans {
		t.Fatal("compare_archive_plans was not loaded")
	}
	if err := Save(path, cfg); err != nil {
		t.Fatal(err)
	}
	saved, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(saved), `"compare_archive_plans": true`) {
		t.Fatalf("compare_archive_plans was not saved: %s (%v)", saved, err)
	}
}

func TestObsoleteHostCommitOption(t *testing.T) {
	for _, value := range []string{"true", "false"} {
		path := filepath.Join(t.TempDir(), "config.json")
		data := `{"repo":"o/r","coder":"codex","workflow_skill":"skill.md","codex_host_commit":` + value + `}`
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		cfg, err := Load(path)
		if err != nil {
			t.Fatal(err)
		}
		if err = Save(path, cfg); err != nil {
			t.Fatal(err)
		}
		saved, err := os.ReadFile(path)
		if err != nil || strings.Contains(string(saved), "codex_host_commit") {
			t.Fatalf("obsolete option persisted: %s (%v)", saved, err)
		}
	}
}
