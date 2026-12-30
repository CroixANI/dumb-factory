package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func workerRolesOf(bindings []WorkerBinding) []WorkerRole {
	roles := []WorkerRole{}
	for _, b := range bindings {
		roles = append(roles, b.Role)
	}
	return roles
}

func readConfigText(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	return string(raw)
}

func mustWorker(t *testing.T, cfg *Config, role WorkerRole) WorkerBinding {
	t.Helper()
	binding, ok := cfg.Worker(role)
	if !ok {
		t.Fatalf("Worker(%s) disabled, want a binding", role)
	}
	return binding
}

func TestWorkersLegacyStringConfig(t *testing.T) {
	cfg := loadFromString(t, `{"repo":"o/r","coder":"claude","workflow_skill":".agents/skills/implement-issue/SKILL.md"}`)
	coder := AgentConfig{Provider: ProviderClaude, Binary: "claude"}
	want := []WorkerBinding{
		{Role: RoleImplement, Agent: coder, Skill: SkillRef{Name: SkillImplementIssue, Path: DefaultWorkflowSkill}, Contract: ContractCoder},
		{Role: RoleConflict, Agent: coder, Skill: SkillRef{Name: SkillResolveConflict}, Contract: ContractCoder},
	}
	if got := cfg.Workers(); !reflect.DeepEqual(got, want) {
		t.Errorf("Workers() = %+v, want %+v", got, want)
	}
	if got := cfg.EffectiveWorkflowSkill(); got != DefaultWorkflowSkill {
		t.Errorf("EffectiveWorkflowSkill() = %q, want %q", got, DefaultWorkflowSkill)
	}
}

func TestWorkersLegacyNestedConfig(t *testing.T) {
	cfg := loadFromString(t, `{"repo":"o/r","coder":{"binary":"/opt/bin/codex","model":"gpt","effort":"high","skill":"ignored.md"},
		"reviewer":"agy","workflow_skill":"w.md","archive_skill":"a.md","auto_archive_openspec":true,"auto_close_milestone":true}`)
	if got, want := workerRolesOf(cfg.Workers()), []WorkerRole{RoleImplement, RoleReview, RoleFix, RoleConflict, RoleArchive}; !reflect.DeepEqual(got, want) {
		t.Fatalf("Workers() roles = %v, want %v", got, want)
	}
	coder := AgentConfig{Provider: ProviderCodex, Binary: "/opt/bin/codex", Model: "gpt", Effort: "high"}
	for role, skill := range map[WorkerRole]SkillRef{
		RoleImplement: {Name: SkillImplementIssue, Path: "w.md"},
		RoleFix:       {Name: SkillFixReview},
		RoleConflict:  {Name: SkillResolveConflict},
		RoleArchive:   {Name: SkillArchiveMilestone, Path: "a.md"},
	} {
		want := WorkerBinding{Role: role, Agent: coder, Skill: skill, Contract: ContractCoder}
		if got := mustWorker(t, cfg, role); got != want {
			t.Errorf("Worker(%s) = %+v, want %+v", role, got, want)
		}
	}
	review := mustWorker(t, cfg, RoleReview)
	want := WorkerBinding{Role: RoleReview, Agent: AgentConfig{Provider: ProviderAntigravity, Binary: "agy"},
		Skill: SkillRef{Name: SkillReviewPR}, Contract: ContractReviewer}
	if review != want {
		t.Errorf("Worker(review) = %+v, want %+v", review, want)
	}
	if !review.ReadOnly() || mustWorker(t, cfg, RoleFix).ReadOnly() {
		t.Error("ReadOnly() must hold for review only")
	}
}

func TestWorkersDisabled(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  string
		want []WorkerRole
	}{
		{"no reviewer or archive", `{"repo":"o/r","coder":"claude"}`, []WorkerRole{RoleImplement, RoleConflict}},
		{"empty reviewer", `{"repo":"o/r","coder":"claude","reviewer":{"model":"m","skill":"r.md"}}`, []WorkerRole{RoleImplement, RoleConflict}},
		{"empty reviewer string", `{"repo":"o/r","coder":"claude","reviewer":""}`, []WorkerRole{RoleImplement, RoleConflict}},
		{"archive without milestone close", `{"repo":"o/r","coder":"claude","auto_archive_openspec":true}`, []WorkerRole{RoleImplement, RoleConflict}},
		{"milestone close without archive", `{"repo":"o/r","coder":"claude","auto_close_milestone":true}`, []WorkerRole{RoleImplement, RoleConflict}},
		{"archive only", `{"repo":"o/r","coder":"claude","auto_archive_openspec":true,"auto_close_milestone":true}`, []WorkerRole{RoleImplement, RoleConflict, RoleArchive}},
		{"review only", `{"repo":"o/r","coder":"claude","reviewer":{"provider":"claude"}}`, []WorkerRole{RoleImplement, RoleReview, RoleFix, RoleConflict}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := loadFromString(t, tc.raw)
			if got := workerRolesOf(cfg.Workers()); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("Workers() roles = %v, want %v", got, tc.want)
			}
			if !cfg.Reviewer.Enabled() {
				for _, role := range []WorkerRole{RoleReview, RoleFix} {
					if binding, ok := cfg.Worker(role); ok || binding != (WorkerBinding{}) {
						t.Errorf("Worker(%s) = (%+v, %v), want disabled", role, binding, ok)
					}
				}
			}
			if _, ok := cfg.Worker(RoleArchive); !ok {
				t.Error("Worker(archive) disabled, want a binding for explicit archive commands")
			}
		})
	}
}

func TestWorkerUnknownRole(t *testing.T) {
	cfg := &Config{Coder: AgentConfig{Provider: ProviderClaude}}
	if binding, ok := cfg.Worker("deploy"); ok || binding != (WorkerBinding{}) {
		t.Errorf("Worker(deploy) = (%+v, %v), want disabled", binding, ok)
	}
}

func TestWorkersDistinctModelSettings(t *testing.T) {
	cfg := loadFromString(t, nestedAgentsJSON)
	cfg.AutoArchiveOpenSpec, cfg.AutoCloseMilestone = true, true
	coder := AgentConfig{Provider: ProviderClaude, Binary: "claude", Model: "sonnet", Effort: "high"}
	reviewer := AgentConfig{Provider: ProviderAntigravity, Binary: "agy", Model: "gemini-4-neon", Effort: "high"}
	for _, binding := range cfg.Workers() {
		want := coder
		if binding.Role == RoleReview {
			want = reviewer
		}
		if binding.Agent != want {
			t.Errorf("Worker(%s).Agent = %+v, want %+v", binding.Role, binding.Agent, want)
		}
	}
	if got := mustWorker(t, cfg, RoleReview).Skill; got != (SkillRef{Name: SkillReviewPR, Path: "r.md"}) {
		t.Errorf("review skill = %+v, want explicit r.md", got)
	}

	implement := mustWorker(t, cfg, RoleImplement)
	implement.Agent.Model = "opus"
	if got := mustWorker(t, cfg, RoleFix).Agent.Model; got != "sonnet" {
		t.Errorf("fix model after changing an implement binding = %q, want sonnet", got)
	}
	if cfg.Coder.Model != "sonnet" {
		t.Errorf("Coder.Model after changing a binding = %q, want sonnet", cfg.Coder.Model)
	}
}

func TestWorkersOmittedCLIOptions(t *testing.T) {
	cfg := loadFromString(t, `{"repo":"o/r","coder":{"provider":"claude"},"reviewer":{"provider":"codex","model":"gpt"}}`)
	if got := mustWorker(t, cfg, RoleImplement).Agent; got.Model != "" || got.Effort != "" {
		t.Errorf("implement agent = %+v, want omitted model and effort", got)
	}
	if got := mustWorker(t, cfg, RoleReview).Agent; got.Model != "gpt" || got.Effort != "" {
		t.Errorf("review agent = %+v, want model gpt and omitted effort", got)
	}
}

func TestSkillPathsOmittedAndExplicit(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  string
		want map[WorkerRole]SkillRef
	}{
		{
			name: "omitted",
			raw:  `{"repo":"o/r","coder":"claude","reviewer":"claude"}`,
			want: map[WorkerRole]SkillRef{
				RoleImplement: {Name: SkillImplementIssue},
				RoleReview:    {Name: SkillReviewPR},
				RoleArchive:   {Name: SkillArchiveMilestone},
			},
		},
		{
			name: "blank",
			raw:  `{"repo":"o/r","coder":"claude","reviewer":{"provider":"claude","skill":"  "},"workflow_skill":" ","archive_skill":"\t"}`,
			want: map[WorkerRole]SkillRef{
				RoleImplement: {Name: SkillImplementIssue},
				RoleReview:    {Name: SkillReviewPR},
				RoleArchive:   {Name: SkillArchiveMilestone},
			},
		},
		{
			name: "explicit defaults",
			raw: `{"repo":"o/r","coder":"claude","reviewer":{"provider":"claude","skill":".agents/skills/review-pr/SKILL.md"},
				"workflow_skill":".agents/skills/implement-issue/SKILL.md","archive_skill":".agents/skills/archive-milestone/SKILL.md"}`,
			want: map[WorkerRole]SkillRef{
				RoleImplement: {Name: SkillImplementIssue, Path: DefaultWorkflowSkill},
				RoleReview:    {Name: SkillReviewPR, Path: DefaultReviewSkill},
				RoleArchive:   {Name: SkillArchiveMilestone, Path: DefaultArchiveSkill},
			},
		},
		{
			name: "explicit custom",
			raw:  `{"repo":"o/r","coder":"claude","reviewer":{"provider":"claude","skill":" r.md "},"workflow_skill":"docs/w.md","archive_skill":"a.md"}`,
			want: map[WorkerRole]SkillRef{
				RoleImplement: {Name: SkillImplementIssue, Path: "docs/w.md"},
				RoleReview:    {Name: SkillReviewPR, Path: "r.md"},
				RoleArchive:   {Name: SkillArchiveMilestone, Path: "a.md"},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := loadFromString(t, tc.raw)
			for role, want := range tc.want {
				got := mustWorker(t, cfg, role).Skill
				if got != want {
					t.Errorf("Worker(%s).Skill = %+v, want %+v", role, got, want)
				}
				if got.Explicit() != (want.Path != "") {
					t.Errorf("Worker(%s).Skill.Explicit() = %v", role, got.Explicit())
				}
			}
			for _, role := range []WorkerRole{RoleFix, RoleConflict} {
				if got := mustWorker(t, cfg, role).Skill; got.Explicit() {
					t.Errorf("Worker(%s).Skill = %+v, want omitted path", role, got)
				}
			}
		})
	}
}

func TestSkillPathsSurviveSave(t *testing.T) {
	for _, tc := range []struct {
		name    string
		cfg     Config
		present []string
		absent  []string
	}{
		{
			name:   "omitted",
			cfg:    Config{Repo: "o/r", Coder: AgentConfig{Provider: ProviderClaude}, Reviewer: &ReviewerConfig{AgentConfig: AgentConfig{Provider: ProviderCodex}}},
			absent: []string{`"workflow_skill"`, `"archive_skill"`, `"skill"`},
		},
		{
			name: "explicit defaults",
			cfg: Config{Repo: "o/r", Coder: AgentConfig{Provider: ProviderClaude}, WorkflowSkill: DefaultWorkflowSkill, ArchiveSkill: DefaultArchiveSkill,
				Reviewer: &ReviewerConfig{AgentConfig: AgentConfig{Provider: ProviderCodex, Skill: DefaultReviewSkill}}},
			present: []string{`"workflow_skill": "` + DefaultWorkflowSkill, `"archive_skill": "` + DefaultArchiveSkill, `"skill": "` + DefaultReviewSkill},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.json")
			if err := Save(path, &tc.cfg); err != nil {
				t.Fatalf("Save: %v", err)
			}
			raw := readConfigText(t, path)
			for _, s := range tc.present {
				if !strings.Contains(raw, s) {
					t.Errorf("saved config lacks %s:\n%s", s, raw)
				}
			}
			for _, s := range tc.absent {
				if strings.Contains(raw, s) {
					t.Errorf("saved config has %s:\n%s", s, raw)
				}
			}
			loaded := loadFromString(t, raw)
			if !reflect.DeepEqual(loaded.Workers(), tc.cfg.Workers()) {
				t.Errorf("Workers() after reload = %+v, want %+v", loaded.Workers(), tc.cfg.Workers())
			}
		})
	}
}

func TestSkillRefLegacyPath(t *testing.T) {
	for _, tc := range []struct {
		ref  SkillRef
		want string
	}{
		{SkillRef{Name: SkillImplementIssue}, DefaultWorkflowSkill},
		{SkillRef{Name: SkillReviewPR}, DefaultReviewSkill},
		{SkillRef{Name: SkillArchiveMilestone}, DefaultArchiveSkill},
		{SkillRef{Name: SkillFixReview}, ".agents/skills/fix-review/SKILL.md"},
		{SkillRef{Name: SkillImplementIssue, Path: "custom.md"}, "custom.md"},
	} {
		if got := tc.ref.LegacyPath(); got != tc.want {
			t.Errorf("%+v.LegacyPath() = %q, want %q", tc.ref, got, tc.want)
		}
	}
}
