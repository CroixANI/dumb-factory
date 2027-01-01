package main

import (
	"bytes"
	"context"
	"log/slog"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/store"
	"dumb-factory/internal/testcmd"
)

func TestStartupRecordsToolVersions(t *testing.T) {
	bin := t.TempDir()
	testcmd.Install(t, filepath.Join(bin, "git"), "tool-version", "git version 2.56.1\n")
	testcmd.Install(t, filepath.Join(bin, "gh"), "fail")
	claude := testcmd.Install(t, filepath.Join(bin, "claude-coder"), "tool-version", "2.1.346 (Claude Code)\n")
	codex := testcmd.Install(t, filepath.Join(bin, "codex-reviewer"), "tool-version", "codex-cli 0.177.3\n")
	t.Setenv("PATH", bin)
	cfg := &config.Config{
		Coder:    config.AgentConfig{Provider: config.ProviderClaude, Binary: claude},
		Reviewer: &config.ReviewerConfig{AgentConfig: config.AgentConfig{Provider: config.ProviderCodex, Binary: codex}},
	}

	versions := readToolVersions(context.Background(), cfg, 30*time.Second)

	want := []store.ToolVersion{
		{Name: "git", Version: "git version 2.56.1"},
		{Name: "gh", Version: "unknown"},
		{Name: claude, Version: "2.1.346 (Claude Code)"},
		{Name: codex, Version: "codex-cli 0.177.3"},
	}
	if !reflect.DeepEqual(versions, want) {
		t.Fatalf("versions = %+v, want %+v", versions, want)
	}

	var logs bytes.Buffer
	slog.New(slog.NewTextHandler(&logs, nil)).Info("dumb-factory started", toolVersionsAttr(versions))
	for _, field := range []string{`versions.git="git version 2.56.1"`, "versions.gh=unknown", `="2.1.346 (Claude Code)"`, `="codex-cli 0.177.3"`} {
		if !strings.Contains(logs.String(), field) {
			t.Errorf("startup log %q lacks %s", logs.String(), field)
		}
	}
}

func TestStartupReadsEachAgentBinaryOnce(t *testing.T) {
	bin := t.TempDir()
	testcmd.Install(t, filepath.Join(bin, "git"), "tool-version", "git version 2.56.1\n")
	testcmd.Install(t, filepath.Join(bin, "gh"), "tool-version", "gh version 2.106.0 (2026-11-25)\n")
	claude := testcmd.Install(t, filepath.Join(bin, "claude"), "tool-version", "2.1.346 (Claude Code)\n")
	t.Setenv("PATH", bin)
	agent := config.AgentConfig{Provider: config.ProviderClaude, Binary: claude}
	cfg := &config.Config{Coder: agent, Reviewer: &config.ReviewerConfig{AgentConfig: agent}}

	versions := readToolVersions(context.Background(), cfg, 30*time.Second)

	names := make([]string, 0, len(versions))
	for _, v := range versions {
		names = append(names, v.Name)
	}
	if !reflect.DeepEqual(names, []string{"git", "gh", claude}) {
		t.Fatalf("tools = %v, want git, gh and the shared agent binary", names)
	}
}
