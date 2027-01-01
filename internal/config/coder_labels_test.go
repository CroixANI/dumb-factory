package config

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const labelPairsJSON = `{"repo":"o/r","coder":{"provider":"claude","model":"sonnet","effort":"high"},
	"reviewer":{"provider":"codex","model":"gpt","effort":"low"},
	"auto_archive_openspec":true,"auto_close_milestone":true,
	"coder_label_pairs":[
		{"model":"sonnet","effort":"high"},
		{"model":"sonnet","effort":"medium"},
		{"model":"opus","effort":"high"},
		{"model":"Haiku-4.5","effort":"low"}
	]}`

func loadError(t *testing.T, raw string) error {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	_, err := Load(path)
	return err
}

func mustCoderForIssue(t *testing.T, cfg *Config, labels ...string) AgentConfig {
	t.Helper()
	coder, err := cfg.CoderForIssue(7, labels)
	if err != nil {
		t.Fatalf("CoderForIssue(%q): %v", labels, err)
	}
	return coder
}

func coderLabelError(t *testing.T, cfg *Config, labels ...string) *CoderLabelError {
	t.Helper()
	_, err := cfg.CoderForIssue(42, labels)
	var labelErr *CoderLabelError
	if !errors.As(err, &labelErr) {
		t.Fatalf("CoderForIssue(%q) error = %v, want *CoderLabelError", labels, err)
	}
	if labelErr.Issue != 42 || !strings.Contains(err.Error(), "issue #42") {
		t.Errorf("error %q does not identify issue #42", err)
	}
	return labelErr
}

func TestCoderLabelsDisabledIgnoreLabels(t *testing.T) {
	cfg := loadFromString(t, `{"repo":"o/r","coder":{"provider":"claude","model":"sonnet","effort":"high"}}`)
	if cfg.CoderLabelsEnabled() {
		t.Fatal("CoderLabelsEnabled() = true without coder_label_pairs")
	}
	want := AgentConfig{Provider: ProviderClaude, Binary: "claude", Model: "sonnet", Effort: "high"}
	for _, labels := range [][]string{nil, {"model:opus", "effort:low"}, {"model:", "model:a", "model:b"}} {
		if got := mustCoderForIssue(t, cfg, labels...); got != want {
			t.Errorf("CoderForIssue(%q) = %+v, want %+v", labels, got, want)
		}
	}
}

func TestCoderLabelsDisabledKeepsOmittedCLIDefaults(t *testing.T) {
	cfg := loadFromString(t, `{"repo":"o/r","coder":"claude"}`)
	want := AgentConfig{Provider: ProviderClaude, Binary: "claude"}
	if got := mustCoderForIssue(t, cfg, "effort:high"); got != want {
		t.Errorf("CoderForIssue() = %+v, want %+v", got, want)
	}
}

func TestCoderLabelsUnlabeledAndUnrelatedLabelsKeepDefaults(t *testing.T) {
	cfg := loadFromString(t, labelPairsJSON)
	if !cfg.CoderLabelsEnabled() {
		t.Fatal("CoderLabelsEnabled() = false with coder_label_pairs")
	}
	want := AgentConfig{Provider: ProviderClaude, Binary: "claude", Model: "sonnet", Effort: "high"}
	for _, labels := range [][]string{nil, {"agent:ready", "type:task", "models:opus", "model", "efforts:low", "priority:high"}} {
		if got := mustCoderForIssue(t, cfg, labels...); got != want {
			t.Errorf("CoderForIssue(%q) = %+v, want %+v", labels, got, want)
		}
	}
}

func TestCoderLabelsUnlabeledIgnoresAnUnlistedDefaultPair(t *testing.T) {
	cfg := loadFromString(t, `{"repo":"o/r","coder":{"provider":"claude","model":"sonnet","effort":"max"},
		"coder_label_pairs":[{"model":"opus","effort":"high"}]}`)
	if got := mustCoderForIssue(t, cfg, "agent:ready"); got.Model != "sonnet" || got.Effort != "max" {
		t.Errorf("CoderForIssue() = %+v, want the configured sonnet and max", got)
	}
}

func TestCoderLabelsSingleOverride(t *testing.T) {
	cfg := loadFromString(t, labelPairsJSON)
	for _, c := range []struct {
		label         string
		model, effort string
	}{
		{"effort:medium", "sonnet", "medium"},
		{"model:opus", "opus", "high"},
		{"model:sonnet", "sonnet", "high"},
	} {
		got := mustCoderForIssue(t, cfg, c.label)
		want := AgentConfig{Provider: ProviderClaude, Binary: "claude", Model: c.model, Effort: c.effort}
		if got != want {
			t.Errorf("CoderForIssue(%q) = %+v, want %+v", c.label, got, want)
		}
	}
}

func TestCoderLabelsCombinedOverride(t *testing.T) {
	cfg := loadFromString(t, labelPairsJSON)
	got := mustCoderForIssue(t, cfg, "agent:ready", "effort:low", "model:haiku-4.5")
	want := AgentConfig{Provider: ProviderClaude, Binary: "claude", Model: "Haiku-4.5", Effort: "low"}
	if got != want {
		t.Errorf("CoderForIssue() = %+v, want %+v", got, want)
	}
}

func TestCoderLabelsMatchCaseInsensitivelyAndKeepCanonicalValues(t *testing.T) {
	cfg := loadFromString(t, labelPairsJSON)
	for _, labels := range [][]string{
		{"MODEL:HAIKU-4.5", "Effort:LOW"},
		{"Model: haiku-4.5 ", "eFFort:Low"},
		{"model:haiku-4.5", "model:HAIKU-4.5", "effort:low"},
	} {
		got := mustCoderForIssue(t, cfg, labels...)
		if got.Model != "Haiku-4.5" || got.Effort != "low" {
			t.Errorf("CoderForIssue(%q) = %q and %q, want Haiku-4.5 and low", labels, got.Model, got.Effort)
		}
	}
}

func TestCoderLabelsPreserveOtherWorkerSettings(t *testing.T) {
	cfg := loadFromString(t, `{"repo":"o/r","coder":{"provider":"codex","binary":"/opt/bin/codex","transport":"headless","model":"gpt","effort":"high"},
		"reviewer":{"provider":"antigravity","model":"gemini","effort":"high"},
		"coder_label_pairs":[{"model":"gpt-mini","effort":"low"}]}`)
	before := cfg.Workers()
	got := mustCoderForIssue(t, cfg, "model:gpt-mini", "effort:low")
	want := AgentConfig{Transport: "headless", Provider: ProviderCodex, Binary: "/opt/bin/codex", Model: "gpt-mini", Effort: "low"}
	if got != want {
		t.Errorf("CoderForIssue() = %+v, want %+v", got, want)
	}
	if after := cfg.Workers(); !reflect.DeepEqual(after, before) {
		t.Errorf("Workers() changed after resolution: %+v, want %+v", after, before)
	}
}

func TestCoderLabelsOmittedCLIDefaults(t *testing.T) {
	cfg := loadFromString(t, `{"repo":"o/r","coder":{"provider":"claude","model":"sonnet"},
		"coder_label_pairs":[{"model":"opus"},{"model":"sonnet","effort":"low"},{"effort":"high"}]}`)
	for _, c := range []struct {
		labels        []string
		model, effort string
	}{
		{nil, "sonnet", ""},
		{[]string{"model:opus"}, "opus", ""},
		{[]string{"effort:low"}, "sonnet", "low"},
	} {
		got := mustCoderForIssue(t, cfg, c.labels...)
		if got.Model != c.model || got.Effort != c.effort {
			t.Errorf("CoderForIssue(%q) = %q and %q, want %q and %q", c.labels, got.Model, got.Effort, c.model, c.effort)
		}
	}
	if err := coderLabelError(t, cfg, "effort:high"); err.Field != CoderLabelEffort {
		t.Errorf("effort:high with model sonnet: field = %q, want %q", err.Field, CoderLabelEffort)
	}

	bare := loadFromString(t, `{"repo":"o/r","coder":"claude","coder_label_pairs":[{"effort":"high"}]}`)
	if got := mustCoderForIssue(t, bare, "effort:HIGH"); got.Model != "" || got.Effort != "high" {
		t.Errorf("CoderForIssue() = %q and %q, want the CLI default model and high", got.Model, got.Effort)
	}
}

func TestCoderLabelsConflictingValues(t *testing.T) {
	cfg := loadFromString(t, labelPairsJSON)
	for _, c := range []struct {
		labels []string
		field  string
	}{
		{[]string{"model:opus", "model:sonnet"}, CoderLabelModel},
		{[]string{"effort:high", "agent:ready", "Effort:medium"}, CoderLabelEffort},
	} {
		err := coderLabelError(t, cfg, c.labels...)
		if err.Field != c.field || !strings.Contains(err.Reason, "conflicting") {
			t.Errorf("CoderForIssue(%q) = %+v, want a conflict on %s", c.labels, err, c.field)
		}
	}
}

func TestCoderLabelsInvalidRequests(t *testing.T) {
	cfg := loadFromString(t, labelPairsJSON)
	for _, c := range []struct {
		labels []string
		field  string
		reason string
	}{
		{[]string{"model:"}, CoderLabelModel, "empty value"},
		{[]string{"effort:  "}, CoderLabelEffort, "empty value"},
		{[]string{"model:gpt"}, CoderLabelModel, `unknown value "gpt"`},
		{[]string{"effort:max"}, CoderLabelEffort, `unknown value "max"`},
		{[]string{"model:opus; rm -rf"}, CoderLabelModel, "unknown value"},
		{[]string{"model:opus", "effort:low"}, "model and effort", `pair model "opus" and effort "low"`},
		{[]string{"model:haiku-4.5"}, CoderLabelModel, `pair model "Haiku-4.5" and effort "high"`},
		{[]string{"effort:low"}, CoderLabelEffort, `pair model "sonnet" and effort "low"`},
	} {
		err := coderLabelError(t, cfg, c.labels...)
		if err.Field != c.field || !strings.Contains(err.Reason, c.reason) {
			t.Errorf("CoderForIssue(%q) = field %q reason %q, want field %q reason containing %q", c.labels, err.Field, err.Reason, c.field, c.reason)
		}
		if !strings.Contains(err.Error(), c.field) {
			t.Errorf("error %q does not name the %s setting", err, c.field)
		}
	}
}

func TestCoderLabelsCorrectedLabelsResolveOnALaterCall(t *testing.T) {
	cfg := loadFromString(t, labelPairsJSON)
	if err := coderLabelError(t, cfg, "model:opus", "effort:low"); err.Field != "model and effort" {
		t.Errorf("disallowed pair field = %q, want model and effort", err.Field)
	}
	if err := coderLabelError(t, cfg, "effort:high", "effort:medium"); err.Field != CoderLabelEffort {
		t.Errorf("conflicting effort field = %q, want %q", err.Field, CoderLabelEffort)
	}
	got := mustCoderForIssue(t, cfg, "model:opus", "effort:high")
	if got.Model != "opus" || got.Effort != "high" {
		t.Errorf("corrected labels resolved to %q and %q, want opus and high", got.Model, got.Effort)
	}
}

func TestCoderLabelPairsValidation(t *testing.T) {
	base := `{"repo":"o/r","coder":"claude","coder_label_pairs":%s}`
	long := strings.Repeat("a", maxCoderLabelLength-len("model:")+1)
	for _, c := range []struct {
		pairs string
		want  string
	}{
		{`[]`, "at least one pair"},
		{`[{}]`, "coder_label_pairs[0] must set model, effort or both"},
		{`[{"model":"opus"},{"effort":""}]`, "coder_label_pairs[1] must set"},
		{`[{"model":" opus"}]`, `model " opus" cannot form`},
		{`[{"effort":"high level"}]`, `effort "high level" cannot form`},
		{`[{"model":"-opus"}]`, "cannot form"},
		{`[{"model":"opus;x"}]`, "cannot form"},
		{`[{"model":"` + long + `"}]`, "cannot form"},
		{`[{"model":"opus","effort":"high"},{"model":"opus","effort":"high"}]`, "coder_label_pairs[1] repeats"},
		{`[{"model":"opus","effort":"high"},{"model":"Opus","effort":"low"}]`, `model values "opus" and "Opus" differ only in letter case`},
		{`[{"effort":"High"},{"model":"x","effort":"high"}]`, `effort values "High" and "high"`},
		{`{"model":"opus"}`, "coder_label_pairs"},
	} {
		err := loadError(t, strings.Replace(base, "%s", c.pairs, 1))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("Load(coder_label_pairs=%s) error = %v, want containing %q", c.pairs, err, c.want)
		}
	}
	limit := strings.Repeat("a", maxCoderLabelLength-len("model:"))
	cfg := loadFromString(t, strings.Replace(base, "%s", `[{"model":"`+limit+`"},{"model":"a.b/c:d+e_f-1"}]`, 1))
	if len(cfg.CoderLabelPairs) != 2 {
		t.Errorf("CoderLabelPairs = %+v, want two pairs", cfg.CoderLabelPairs)
	}
}

func TestCoderLabelPairsSaveRoundTrip(t *testing.T) {
	cfg := loadFromString(t, labelPairsJSON)
	path := filepath.Join(t.TempDir(), "config.json")
	if err := Save(path, cfg); err != nil {
		t.Fatalf("Save: %v", err)
	}
	loaded, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !reflect.DeepEqual(loaded.CoderLabelPairs, cfg.CoderLabelPairs) {
		t.Errorf("CoderLabelPairs = %+v, want %+v", loaded.CoderLabelPairs, cfg.CoderLabelPairs)
	}
	if !strings.Contains(readConfigText(t, path), `"effort": "medium"`) {
		t.Error("saved config lacks the medium pair")
	}

	plain := loadFromString(t, `{"repo":"o/r","coder":"claude"}`)
	if err := Save(path, plain); err != nil {
		t.Fatalf("Save: %v", err)
	}
	if strings.Contains(readConfigText(t, path), "coder_label_pairs") {
		t.Error("saved config without pairs writes coder_label_pairs")
	}
}

func TestAssignCoderCombinesLabelsWithTheCurrentCoder(t *testing.T) {
	cfg := &Config{Repo: "o/r", Coder: AgentConfig{Provider: "claude", Model: "sonnet", Effort: "high"},
		CoderLabelPairs: []CoderPair{{Model: "sonnet", Effort: "high"}, {Model: "opus", Effort: "medium"}}}
	current := AgentConfig{Provider: "claude", Binary: "claude", Transport: "headless", Model: "sonnet", Effort: "medium"}
	want := current
	want.Model = "opus"
	if got, labelled, err := cfg.AssignCoder(current, 7, []string{"model:opus"}); err != nil || !labelled || got != want {
		t.Fatalf("labelled coder = %+v, %t, %v", got, labelled, err)
	}
	if got, labelled, err := cfg.AssignCoder(current, 7, nil); err != nil || labelled || got != current {
		t.Fatalf("coder without labels = %+v, %t, %v", got, labelled, err)
	}
	other := AgentConfig{Provider: "codex", Binary: "codex", Transport: "headless"}
	var labelErr *CoderLabelError
	if _, _, err := cfg.AssignCoder(other, 7, []string{"model:opus"}); !errors.As(err, &labelErr) || !strings.Contains(err.Error(), "startup provider") {
		t.Fatalf("labels with another provider = %v", err)
	}
	if got, labelled, err := cfg.AssignCoder(other, 7, nil); err != nil || labelled || got != other {
		t.Fatalf("other provider without labels = %+v, %t, %v", got, labelled, err)
	}
}
