package main

import (
	"errors"
	"testing"

	"dumb-factory/internal/config"
	"dumb-factory/internal/github"
)

func TestCoderLabelCheckFollowsConfiguredAllowlist(t *testing.T) {
	if check := coderLabelCheck(&config.Config{Coder: config.AgentConfig{Provider: "claude"}}); check != nil {
		t.Fatal("label check enabled without an allowlist")
	}
	cfg := &config.Config{
		Coder:           config.AgentConfig{Provider: "claude", Model: "sonnet", Effort: "high"},
		CoderLabelPairs: []config.CoderPair{{Model: "sonnet", Effort: "high"}, {Model: "haiku", Effort: "low"}},
	}
	check := coderLabelCheck(cfg)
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
