package delivery

import (
	"errors"
	"fmt"
	"log/slog"

	"dumb-factory/internal/config"
	"dumb-factory/internal/github"
	"dumb-factory/internal/skills"
)

type taskPrompts struct {
	implement, fix, conflict string
	archive                  bool
}

func archiveTaskPrompts(prompt string) taskPrompts {
	return taskPrompts{implement: prompt, conflict: prompt, archive: true}
}

func resolveProcedure(logger *slog.Logger, cfg *config.Config, repoRoot string, role config.WorkerRole) (string, error) {
	if cfg == nil {
		return "", errors.New("resolve procedure: nil config")
	}
	binding, ok := cfg.Worker(role)
	if !ok {
		return "", fmt.Errorf("resolve procedure: worker %s is disabled", role)
	}
	skill, err := skills.Resolve(logger, repoRoot, skills.Name(binding.Skill.Name), binding.Skill.Path)
	if err != nil {
		return "", err
	}
	return skill.Content, nil
}

func buildRolePrompt(logger *slog.Logger, cfg *config.Config, repoRoot string, role config.WorkerRole, issue *github.Issue) (string, error) {
	if cfg == nil || issue == nil {
		return "", errors.New("build prompt: nil config or issue")
	}
	skill, err := resolveProcedure(logger, cfg, repoRoot, role)
	if err != nil {
		return "", fmt.Errorf("read skill file: %w", err)
	}
	data := promptIssue(skill, issue)
	data.Checks = promptChecks(cfg.Repository)
	return data.Render(), nil
}

func buildPrompt(logger *slog.Logger, cfg *config.Config, repoRoot string, issue *github.Issue) (string, error) {
	return buildRolePrompt(logger, cfg, repoRoot, config.RoleImplement, issue)
}

func buildTaskPrompts(logger *slog.Logger, cfg *config.Config, repoRoot string, issue *github.Issue) (taskPrompts, error) {
	implement, err := buildPrompt(logger, cfg, repoRoot, issue)
	if err != nil {
		return taskPrompts{}, err
	}
	conflict, err := buildRolePrompt(logger, cfg, repoRoot, config.RoleConflict, issue)
	if err != nil {
		return taskPrompts{}, err
	}
	task := taskPrompts{implement: implement, conflict: conflict}
	if reviewEnabled(cfg) {
		if task.fix, err = buildRolePrompt(logger, cfg, repoRoot, config.RoleFix, issue); err != nil {
			return taskPrompts{}, err
		}
	}
	return task, nil
}
