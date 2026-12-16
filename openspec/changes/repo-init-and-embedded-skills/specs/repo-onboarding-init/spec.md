# Spec Delta

## Purpose

Defines the `dumb-factory init` onboarding subcommand and embedded default workflow skills/templates (`go:embed`) so any repository can adopt `dumb-factory` in one command with optional local overrides.

## ADDED Requirements

### Requirement: `dumb-factory init` repository scaffolding subcommand
The system SHALL provide a `dumb-factory init` subcommand that scaffolds standard workflow skills and GitHub Issue/PR templates into the current repository without overwriting existing files unless `--force` is specified.

#### Scenario: First-time initialization in a fresh repository
- **WHEN** the user runs `dumb-factory init` inside a git repository
- **THEN** it creates `.agents/skills/implement-issue/SKILL.md`, `.agents/skills/review-pr/SKILL.md`, `.agents/skills/archive-milestone/SKILL.md`, `.github/ISSUE_TEMPLATE/{config,feature,task,bug}.yml`, and `.github/PULL_REQUEST_TEMPLATE.md`, provisions standard GitHub labels via `gh` (unless `--skip-labels` is passed), and prints a summary of created vs skipped files

#### Scenario: Safe non-destructive re-run without `--force`
- **WHEN** the user runs `dumb-factory init` in a repository that already has customized `.agents/skills/implement-issue/SKILL.md`
- **THEN** `dumb-factory init` skips overwriting existing files and reports them as skipped; passing `--force` overwrites them with the bundled defaults

### Requirement: Embedded skill fallback when repo or config omits skill paths
The system SHALL bundle default `implement-issue`, `review-pr`, and `archive-milestone` skills via `go:embed` and resolve skills in precedence order: explicit configured path -> repository default `.agents/skills/<name>/SKILL.md` -> embedded binary default.

#### Scenario: Explicit repository skill overrides embedded default
- **WHEN** the target repository contains `.agents/skills/implement-issue/SKILL.md` (or `config.json` sets an explicit `workflow_skill` path)
- **THEN** `dumb-factory` reads and uses the repository file on disk

#### Scenario: Zero-config fallback to embedded skill
- **WHEN** `config.json` omits `workflow_skill` (or `reviewer.skill` / `archive_skill`) and the target repository does not contain the default file on disk
- **THEN** `dumb-factory` loads the corresponding embedded skill from the binary and logs that the embedded default was used

#### Scenario: Explicit missing configured skill path still fails loudly
- **WHEN** `config.json` explicitly configures a non-empty `workflow_skill` path that does not exist on disk
- **THEN** `dumb-factory` returns an error rather than silently ignoring the user's explicit path
