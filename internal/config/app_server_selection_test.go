package config

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestDocumentedAppServerReviewExample(t *testing.T) {
	cfg := loadDocumented(t, filepath.Join("docs", "tool-setup.md"), "\n#### Opt-in Codex App Server review\n")
	reviewer := cfg.Reviewer.ResolvedReviewer()
	if reviewer.Provider != ProviderCodex || reviewer.EffectiveTransport() != "app-server" || reviewer.Effort != "high" || cfg.Reviewer.EffectiveMaxRounds() != 3 {
		t.Errorf("reviewer = %+v, rounds %d", reviewer, cfg.Reviewer.EffectiveMaxRounds())
	}
	if coder := cfg.Coder.ResolvedCoder(); coder.Provider != ProviderClaude || coder.EffectiveTransport() != "headless" {
		t.Errorf("coder = %+v", coder)
	}
	if err := agentSettingsFrom(reviewer).validate(AgentReviewer); err != nil {
		t.Errorf("documented reviewer: %v", err)
	}
}

var claudeCoder = AgentSettings{Provider: ProviderClaude, Binary: "claude", Transport: "headless"}

func TestAppServerReviewerSelection(t *testing.T) {
	for raw, want := range map[string]AgentSettings{
		`{"provider":"codex","transport":"app-server"}`:                                                              {Provider: ProviderCodex, Binary: "codex", Transport: "app-server"},
		`{"provider":" Codex ","binary":"/opt/bin/codex-next","transport":"app-server","model":"m","effort":"high"}`: {Provider: ProviderCodex, Binary: "/opt/bin/codex-next", Transport: "app-server", Model: "m", Effort: "high"},
		`{"binary":"/opt/Codex.Exe","transport":"app-server"}`:                                                       {Provider: ProviderCodex, Binary: "/opt/Codex.Exe", Transport: "app-server"},
		`"codex"`:                                     {Provider: ProviderCodex, Binary: "codex", Transport: "headless"},
		`{"provider":"codex"}`:                        {Provider: ProviderCodex, Binary: "codex", Transport: "headless"},
		`{"provider":"codex","transport":""}`:         {Provider: ProviderCodex, Binary: "codex", Transport: "headless"},
		`{"provider":"codex","transport":"headless"}`: {Provider: ProviderCodex, Binary: "codex", Transport: "headless"},
	} {
		cfg := loadFromString(t, `{"repo":"o/r","coder":"claude","reviewer":`+raw+`}`)
		snapshot := NewLiveAgents(cfg).Snapshot()
		if got := snapshot.Reviewer; got != baselineRole(want) {
			t.Errorf("%s selected %+v, want %+v", raw, got.Settings, want)
		}
		binding, ok := cfg.Worker(RoleReview)
		if !ok || binding.Agent.EffectiveTransport() != want.Transport || !binding.ReadOnly() {
			t.Errorf("%s review binding = %+v, %v", raw, binding, ok)
		}
		if got := cfg.Coder.ResolvedCoder().EffectiveTransport(); got != "headless" {
			t.Errorf("%s changed the coder transport to %q", raw, got)
		}
	}
}

func TestAppServerRejectsOtherProvidersAndTheCoder(t *testing.T) {
	for _, tc := range []struct{ raw, want string }{
		{`"reviewer":{"provider":"claude","transport":"app-server"}`, `unsupported reviewer transport "app-server" for provider "claude"`},
		{`"reviewer":{"provider":"agy","transport":"app-server"}`, `unsupported reviewer transport "app-server" for provider "antigravity"`},
		{`"reviewer":{"binary":"/opt/claude","transport":"app-server"}`, "unsupported reviewer transport"},
		{`"reviewer":{"binary":"custom","transport":"app-server"}`, "unsupported reviewer transport"},
		{`"reviewer":{"transport":"app-server"}`, "unsupported reviewer transport"},
		{`"reviewer":{"provider":"codex","transport":"App-Server"}`, "unsupported reviewer transport"},
		{`"reviewer":{"provider":"codex","transport":"appserver"}`, "unsupported reviewer transport"},
		{`"coder":{"provider":"codex","transport":"app-server"}`, `unsupported coder transport "app-server" for provider "codex"`},
		{`"coder":{"binary":"/opt/codex","transport":"app-server"},"reviewer":{"provider":"codex","transport":"app-server"}`, "unsupported coder transport"},
	} {
		err := loadError(t, `{"repo":"o/r","coder":"claude",`+tc.raw+`}`)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s returned %v, want %q", tc.raw, err, tc.want)
		}
	}
}

func TestAppServerReviewerWithOtherCoders(t *testing.T) {
	const reviewer = `"reviewer":{"provider":"codex","transport":"app-server","max_rounds":4}`
	for coder, want := range map[string]AgentSettings{
		`"claude"`:                                     {Provider: ProviderClaude, Binary: "claude", Transport: "headless"},
		`{"provider":"codex","model":"m"}`:             {Provider: ProviderCodex, Binary: "codex", Transport: "headless", Model: "m"},
		`{"provider":"antigravity","transport":"acp"}`: {Provider: ProviderAntigravity, Binary: "agy", Transport: "acp"},
	} {
		cfg := loadFromString(t, `{"repo":"o/r","coder":`+coder+`,`+reviewer+`}`)
		checkRoles(t, NewLiveAgents(cfg).Snapshot(), baselineRole(want),
			baselineRole(AgentSettings{Provider: ProviderCodex, Binary: "codex", Transport: "app-server"}))
		for _, role := range []WorkerRole{RoleImplement, RoleFix, RoleConflict} {
			binding, ok := cfg.Worker(role)
			if !ok || binding.Agent.EffectiveTransport() != want.Transport || binding.ReadOnly() {
				t.Errorf("%s %s binding = %+v, %v", coder, role, binding, ok)
			}
		}
		if got := cfg.Reviewer.EffectiveMaxRounds(); got != 4 {
			t.Errorf("%s review rounds = %d", coder, got)
		}
	}
	cfg := loadFromString(t, `{"repo":"o/r","coder":"claude","reviewer":{"provider":"antigravity","transport":"acp"}}`)
	if got := cfg.Reviewer.EffectiveTransport(); got != "acp" {
		t.Errorf("ACP reviewer selected %q", got)
	}
}

func TestAppServerReviewerSwitchAndRollback(t *testing.T) {
	const startup = `{"repo":"o/r","coder":"claude","reviewer":{"provider":"codex","transport":"app-server","model":"m"}}`
	live := NewLiveAgents(loadFromString(t, startup))
	appServer := AgentSettings{Provider: ProviderCodex, Binary: "codex", Transport: "app-server", Model: "m"}
	headless := appServer
	headless.Transport = "headless"

	update := mustSwitch(t, live, AgentReviewer, AgentChange{Transport: set("headless")})
	checkRoles(t, update.After, baselineRole(claudeCoder), temporaryRole(headless))
	mustSwitch(t, live, AgentReviewer, AgentChange{Transport: set("app-server")})
	checkRoles(t, live.Snapshot(), baselineRole(claudeCoder), baselineRole(appServer))
	mustSwitch(t, live, AgentReviewer, AgentChange{Transport: set("")})
	checkRoles(t, live.Snapshot(), baselineRole(claudeCoder), temporaryRole(headless))
	if _, err := live.Reset(AgentReviewer); err != nil {
		t.Fatalf("Reset: %v", err)
	}
	checkRoles(t, live.Snapshot(), baselineRole(claudeCoder), baselineRole(appServer))

	claude := AgentSettings{Provider: ProviderClaude, Binary: "claude", Transport: "headless"}
	mustSwitch(t, live, AgentReviewer, AgentChange{Provider: set("claude")})
	checkRoles(t, live.Snapshot(), baselineRole(claudeCoder), temporaryRole(claude))

	update = mustReload(t, live, `{"repo":"o/r","coder":"claude","reviewer":{"provider":"codex","model":"m"}}`)
	checkRoles(t, update.After, baselineRole(claudeCoder), baselineRole(headless))
	mustReload(t, live, startup)
	checkRoles(t, live.Snapshot(), baselineRole(claudeCoder), baselineRole(appServer))
}

func TestAppServerSwitchRejectsUnsupportedRoles(t *testing.T) {
	live := NewLiveAgents(loadFromString(t, `{"repo":"o/r","coder":{"provider":"codex"},"reviewer":{"provider":"agy","transport":"acp"}}`))
	before := live.Snapshot()
	for _, tc := range []struct {
		name   string
		role   AgentRole
		change AgentChange
		want   string
	}{
		{"Codex coder", AgentCoder, AgentChange{Transport: set("app-server")}, `unsupported coder transport "app-server"`},
		{"coder switched to Codex", AgentCoder, AgentChange{Provider: set("codex"), Transport: set("app-server"), Model: set("m")}, "unsupported coder transport"},
		{"Antigravity reviewer", AgentReviewer, AgentChange{Transport: set("app-server")}, `unsupported reviewer transport "app-server" for provider "antigravity"`},
		{"Claude reviewer", AgentReviewer, AgentChange{Provider: set("claude"), Transport: set("app-server")}, "unsupported reviewer transport"},
		{"ACP for Codex", AgentReviewer, AgentChange{Provider: set("codex"), Transport: set("acp")}, "unsupported reviewer transport"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := live.Switch(tc.role, tc.change); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("Switch error = %v, want %q", err, tc.want)
			}
			if got := live.Snapshot(); got != before {
				t.Errorf("snapshot = %+v, want %+v", got, before)
			}
		})
	}
	for _, cfg := range []*Config{
		{Repo: "o/r", Coder: AgentConfig{Provider: ProviderCodex, Transport: "app-server"}, Reviewer: &ReviewerConfig{AgentConfig: AgentConfig{Provider: "agy", Transport: "acp"}}},
		{Repo: "o/r", Coder: AgentConfig{Provider: ProviderCodex}, Reviewer: &ReviewerConfig{AgentConfig: AgentConfig{Provider: "agy", Transport: "app-server"}}},
	} {
		if _, err := live.Reload(cfg); err == nil || !strings.Contains(err.Error(), `transport "app-server"`) {
			t.Errorf("Reload error = %v, want a refused App Server role", err)
		}
	}
	if got := live.Snapshot(); got != before {
		t.Errorf("snapshot = %+v, want %+v", got, before)
	}
}
