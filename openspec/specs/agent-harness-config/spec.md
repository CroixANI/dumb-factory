# agent-harness-config Specification

## Purpose

Defines structured nested JSON configuration for `coder` and optional `reviewer` agents (`provider`, `binary`, `model`, `effort`, `skill`, `max_rounds`) with backwards compatibility for legacy string `"coder"` configurations and zero external Go dependencies.

## Requirements

### Requirement: Structured nested agent configuration in `config.json`
The system SHALL support nested JSON objects for `coder` and optional `reviewer` in `config.json` with fields `provider`, `binary`, `model`, `effort`, and `skill` (plus `max_rounds` on `reviewer`), using only the Go standard library `encoding/json` package.

#### Scenario: Nested coder and reviewer configuration
- **WHEN** `config.json` specifies `"coder": {"provider": "claude", "model": "sonnet", "effort": "high"}` and `"reviewer": {"provider": "antigravity", "model": "gemini-4-neon", "effort": "high", "max_rounds": 3}`
- **THEN** `config.Load` populates `cfg.Coder` and `cfg.Reviewer` with all configured fields and resolves the default executable names (`claude` and `agy`)

#### Scenario: Backwards compatibility with legacy string coder config
- **WHEN** an existing `config.json` specifies `"coder": "claude"` as a JSON string
- **THEN** `config.Load` parses it cleanly into `AgentConfig` with `Provider: "claude"` and `Binary: "claude"` without requiring manual migration

#### Scenario: Reviewer omitted disables review cycle
- **WHEN** `config.json` omits `reviewer` or sets `reviewer` with empty `provider` and `binary`
- **THEN** `dumb-factory` treats automated review as disabled and opens non-draft PRs directly as before

### Requirement: Provider normalization and defaults
The system SHALL map supported harness provider names to their canonical CLI binaries and apply safe defaults for review skill and maximum rounds.

#### Scenario: Supported provider-to-binary mappings
- **WHEN** `provider` is `"claude"`, `"antigravity"` (or `"agy"`), or `"codex"` (case-insensitive) and `binary` is omitted
- **THEN** the effective binary resolves to `"claude"`, `"agy"`, or `"codex"` respectively

#### Scenario: Explicit binary path overrides provider default
- **WHEN** `binary` is explicitly set (e.g. `"/custom/bin/agy"`)
- **THEN** the effective binary returns the explicit `binary` path while preserving `provider` for CLI flag selection

#### Scenario: Default review skill and max rounds
- **WHEN** `reviewer` is enabled and omits `skill` or sets `max_rounds <= 0`
- **THEN** the effective review skill defaults to `.agents/skills/review-pr/SKILL.md` and effective max review rounds defaults to `3`
