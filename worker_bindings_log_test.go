package main

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"reflect"
	"strings"
	"testing"

	"dumb-factory/internal/config"
)

func TestLogWorkerBindings(t *testing.T) {
	cfg := &config.Config{
		Coder:         config.AgentConfig{Provider: config.ProviderClaude, Model: "sonnet", Effort: "high"},
		Reviewer:      &config.ReviewerConfig{AgentConfig: config.AgentConfig{Provider: config.ProviderCodex, Model: "gpt"}},
		WorkflowSkill: "w.md",
	}
	var out bytes.Buffer
	logWorkerBindings(slog.New(slog.NewJSONHandler(&out, nil)), cfg)

	var got []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		var entry map[string]any
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("decode %q: %v", line, err)
		}
		delete(entry, "time")
		got = append(got, entry)
	}
	coder := func(role, skill, path string) map[string]any {
		return map[string]any{"level": "INFO", "msg": "worker binding", "role": role, "provider": "claude", "binary": "claude",
			"model": "sonnet", "effort": "high", "skill": skill, "skill_path": path, "read_only": false}
	}
	want := []map[string]any{
		coder("implement", "implement-issue", "w.md"),
		{"level": "INFO", "msg": "worker binding", "role": "review", "provider": "codex", "binary": "codex",
			"model": "gpt", "effort": "", "skill": "review-pr", "skill_path": "", "read_only": true},
		coder("fix", "fix-review", ""),
		coder("conflict", "resolve-conflict", ""),
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("log entries = %v, want %v", got, want)
	}
}
