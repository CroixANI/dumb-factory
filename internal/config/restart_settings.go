package config

import (
	"reflect"
	"strings"
)

func RestartSettings(running, loaded *Config) []string {
	before, after := reflect.ValueOf(fixedSettings(running)), reflect.ValueOf(fixedSettings(loaded))
	var changed []string
	for i := 0; i < before.NumField(); i++ {
		if reflect.DeepEqual(before.Field(i).Interface(), after.Field(i).Interface()) {
			continue
		}
		name, _, _ := strings.Cut(before.Type().Field(i).Tag.Get("json"), ",")
		switch name {
		case "coder":
			name = "coder.skill"
		case "reviewer":
			changed = append(changed, reviewerRestartSettings(running.Reviewer, loaded.Reviewer)...)
			continue
		}
		changed = append(changed, name)
	}
	return changed
}

func reviewerRestartSettings(running, loaded *ReviewerConfig) []string {
	if !running.Enabled() || !loaded.Enabled() {
		return []string{"reviewer"}
	}
	var changed []string
	if running.Skill != loaded.Skill {
		changed = append(changed, "reviewer.skill")
	}
	if running.EffectiveMaxRounds() != loaded.EffectiveMaxRounds() {
		changed = append(changed, "reviewer.max_rounds")
	}
	return changed
}

func fixedSettings(cfg *Config) Config {
	fixed := *cfg
	fixed.Repo = strings.ToLower(cfg.Repo)
	fixed.Coder = AgentConfig{Skill: cfg.Coder.Skill}
	if cfg.Reviewer.Enabled() {
		fixed.Reviewer = &ReviewerConfig{AgentConfig: AgentConfig{Skill: cfg.Reviewer.Skill}, MaxRounds: cfg.Reviewer.EffectiveMaxRounds()}
	} else {
		fixed.Reviewer = nil
	}
	fixed.PollInterval = cfg.EffectivePollInterval()
	fixed.LogDir = cfg.EffectiveLogDir()
	fixed.Slots = cfg.EffectiveSlots()
	fixed.CoderTimeout = int(cfg.EffectiveCoderTimeout().Minutes())
	return fixed
}
