package main

import (
	"errors"
	"strings"
	"testing"

	"dumb-factory/internal/config"
	"dumb-factory/internal/github"
)

func TestCoderLabelCheckFollowsConfiguredAllowlist(t *testing.T) {
	if check := coderLabelCheck(&config.Config{Coder: config.AgentConfig{Provider: "claude"}}, nil); check != nil {
		t.Fatal("label check enabled without an allowlist")
	}
	cfg := &config.Config{
		Coder:           config.AgentConfig{Provider: "claude", Model: "sonnet", Effort: "high"},
		CoderLabelPairs: []config.CoderPair{{Model: "sonnet", Effort: "high"}, {Model: "haiku", Effort: "low"}},
	}
	check := coderLabelCheck(cfg, nil)
	issue := func(labels ...string) github.Issue {
		i := github.Issue{Number: 7}
		for _, l := range labels {
			i.Labels = append(i.Labels, github.Label{Name: l})
		}
		return i
	}
	for _, valid := range []github.Issue{issue(), issue("bug"), issue("Model:Haiku", "effort:LOW")} {
		if err := check(valid); err != nil {
			t.Errorf("labels %v refused: %v", valid.LabelNames(), err)
		}
	}
	var labelErr *config.CoderLabelError
	for _, invalid := range []github.Issue{issue("model:haiku"), issue("effort:medium"), issue("model:haiku", "model:sonnet")} {
		if err := check(invalid); !errors.As(err, &labelErr) || labelErr.Issue != 7 {
			t.Errorf("labels %v: err = %v, want a coder label error for issue 7", invalid.LabelNames(), err)
		}
	}
}

func TestCoderLabelCheckUsesTheCurrentCoder(t *testing.T) {
	cfg := &config.Config{
		Repo:            "o/r",
		Coder:           config.AgentConfig{Provider: "claude", Model: "sonnet", Effort: "high"},
		CoderLabelPairs: []config.CoderPair{{Model: "sonnet", Effort: "high"}, {Model: "sonnet", Effort: "low"}, {Model: "haiku", Effort: "high"}},
	}
	live := config.NewLiveAgents(cfg)
	check := coderLabelCheck(cfg, live)
	plain := github.Issue{Number: 7}
	labelled := github.Issue{Number: 8, Labels: []github.Label{{Name: "effort:low"}}}
	change := func(c config.AgentChange) {
		t.Helper()
		if _, err := live.Switch(config.AgentCoder, c); err != nil {
			t.Fatal(err)
		}
	}
	if err := check(labelled); err != nil {
		t.Fatalf("approved pair refused: %v", err)
	}
	change(config.AgentChange{Model: controlValue("haiku")})
	if err := check(labelled); err == nil || !strings.Contains(err.Error(), `"haiku"`) {
		t.Errorf("unapproved pair of the current model = %v", err)
	}
	change(config.AgentChange{Provider: controlValue("codex")})
	if err := check(labelled); err == nil || !strings.Contains(err.Error(), `"codex"`) || !strings.Contains(err.Error(), `"claude"`) {
		t.Errorf("provider mismatch = %v", err)
	}
	if err := check(plain); err != nil {
		t.Errorf("issue without coder labels refused: %v", err)
	}
}
