package main

import (
	"io"
	"log/slog"
	"reflect"
	"testing"
	"time"

	"dumb-factory/internal/config"
	"dumb-factory/internal/store"
)

func TestConfiguredProvidersListsCoderAndReviewerOnce(t *testing.T) {
	cases := []struct {
		name string
		cfg  config.Config
		want []string
	}{
		{"coder only", config.Config{Coder: config.AgentConfig{Provider: "codex"}}, []string{"codex"}},
		{"default coder", config.Config{}, []string{config.ProviderClaude}},
		{"distinct reviewer", config.Config{
			Coder:    config.AgentConfig{Provider: "codex"},
			Reviewer: &config.ReviewerConfig{AgentConfig: config.AgentConfig{Provider: "claude"}},
		}, []string{"claude", "codex"}},
		{"shared provider", config.Config{
			Coder:    config.AgentConfig{Provider: "claude"},
			Reviewer: &config.ReviewerConfig{AgentConfig: config.AgentConfig{Provider: "claude"}},
		}, []string{"claude"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.cfg.RoleProviders(); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("role providers = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestStartTelemetryReportsConfiguredProvidersAsUnknown(t *testing.T) {
	root := t.TempDir()
	cfg := &config.Config{
		Coder:    config.AgentConfig{Provider: "claude"},
		Reviewer: &config.ReviewerConfig{AgentConfig: config.AgentConfig{Provider: "codex"}},
	}
	tele := startTelemetry(slog.New(slog.NewTextHandler(io.Discard, nil)), stateRootFunc(root), "o", "r", testFolder, 1, false, cfg, nil, "", time.Now, nil)
	if tele == nil {
		t.Fatal("telemetry did not start")
	}
	defer tele.close(5 * time.Second)
	snap := tele.w.Snapshot()
	if len(snap.Availability) != 2 {
		t.Fatalf("availability = %+v, want both configured providers", snap.Availability)
	}
	for _, a := range snap.Availability {
		if a.Status != store.ProviderUnknown {
			t.Errorf("%s = %q, want unknown before any evidence", a.Provider, a.Status)
		}
	}
	if snap.UpdatedAt.IsZero() {
		t.Error("snapshot has no last data change")
	}
}
