package config

import (
	"path"
	"strings"
)

const (
	SkillImplementIssue   = "implement-issue"
	SkillReviewPR         = "review-pr"
	SkillFixReview        = "fix-review"
	SkillResolveConflict  = "resolve-conflict"
	SkillArchiveMilestone = "archive-milestone"
)

type WorkerRole string

const (
	RoleImplement WorkerRole = "implement"
	RoleReview    WorkerRole = "review"
	RoleFix       WorkerRole = "fix"
	RoleConflict  WorkerRole = "conflict"
	RoleArchive   WorkerRole = "archive"
)

var workerRoles = []WorkerRole{RoleImplement, RoleReview, RoleFix, RoleConflict, RoleArchive}

type WorkerContract string

const (
	ContractCoder    WorkerContract = "coder"
	ContractReviewer WorkerContract = "reviewer"
)

type SkillRef struct {
	Name string
	Path string
}

func newSkillRef(name, explicitPath string) SkillRef {
	return SkillRef{Name: name, Path: strings.TrimSpace(explicitPath)}
}

func (s SkillRef) Explicit() bool {
	return s.Path != ""
}

func (s SkillRef) LegacyPath() string {
	if s.Explicit() {
		return s.Path
	}
	return path.Join(".agents", "skills", s.Name, "SKILL.md")
}

type WorkerBinding struct {
	Role     WorkerRole
	Agent    AgentConfig
	Skill    SkillRef
	Contract WorkerContract
}

func (b WorkerBinding) ReadOnly() bool {
	return b.Contract == ContractReviewer
}

func (c *Config) Worker(role WorkerRole) (WorkerBinding, bool) {
	switch role {
	case RoleImplement:
		return c.coderBinding(role, newSkillRef(SkillImplementIssue, c.WorkflowSkill)), true
	case RoleConflict:
		return c.coderBinding(role, newSkillRef(SkillResolveConflict, "")), true
	case RoleArchive:
		return c.coderBinding(role, newSkillRef(SkillArchiveMilestone, c.ArchiveSkill)), true
	case RoleFix:
		if !c.Reviewer.Enabled() {
			return WorkerBinding{}, false
		}
		return c.coderBinding(role, newSkillRef(SkillFixReview, "")), true
	case RoleReview:
		if !c.Reviewer.Enabled() {
			return WorkerBinding{}, false
		}
		agent := c.Reviewer.ResolvedReviewer()
		agent.Skill = ""
		return WorkerBinding{Role: role, Agent: agent, Skill: c.Reviewer.skillRef(), Contract: ContractReviewer}, true
	}
	return WorkerBinding{}, false
}

func (c *Config) Workers() []WorkerBinding {
	var bindings []WorkerBinding
	for _, role := range workerRoles {
		if role == RoleArchive && !c.MilestoneArchiveEnabled() {
			continue
		}
		if binding, ok := c.Worker(role); ok {
			bindings = append(bindings, binding)
		}
	}
	return bindings
}

func (c *Config) MilestoneArchiveEnabled() bool {
	return c.AutoArchiveOpenSpec && c.AutoCloseMilestone
}

func (c *Config) coderBinding(role WorkerRole, skill SkillRef) WorkerBinding {
	agent := c.Coder.ResolvedCoder()
	agent.Skill = ""
	return WorkerBinding{Role: role, Agent: agent, Skill: skill, Contract: ContractCoder}
}

func (r *ReviewerConfig) skillRef() SkillRef {
	if r == nil {
		return newSkillRef(SkillReviewPR, "")
	}
	return newSkillRef(SkillReviewPR, r.Skill)
}
