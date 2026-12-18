# Spec Delta

## Purpose

Allow a configured factory to use embedded skills with optional local overrides and no repository scaffolding. Allow maintainers to select approved coder settings per issue.

## ADDED Requirements

### Requirement: Zero repository footprint during onboarding
The factory SHALL start with valid user configuration and host tools without requiring an initialization command, installed skills, OpenSpec or a repository workflow file.

#### Scenario: First and subsequent launches
- **WHEN** a configured factory starts twice in succession against a repository without factory assets
- **THEN** both launches use built-in defaults without installing files, changing GitHub templates or provisioning labels during setup

### Requirement: Predictable skill resolution
The host SHALL prefer explicit configured paths, then `.dumb-factory/skills/<name>.md`, then `.agents/skills/<name>/SKILL.md`, then the embedded instruction.

#### Scenario: Local customization
- **WHEN** both implicit repository candidates exist and no explicit path is set
- **THEN** the dedicated factory override wins and the selected source is logged

#### Scenario: Legacy or embedded fallback
- **WHEN** no dedicated override or explicit path exists
- **THEN** the existing agent skill is used if present and otherwise the host loads the embedded Markdown directly

#### Scenario: Broken override
- **WHEN** an explicit file is missing or a selected override is unreadable, empty or escapes the trusted repository root
- **THEN** resolution fails before invoking the corresponding harness with a diagnostic identifying the path

### Requirement: Worker role bindings
The factory SHALL preserve configured harness settings and separate skill instructions from host-controlled response contracts and permissions.

#### Scenario: Different workers and procedures
- **WHEN** Claude implements an issue, Antigravity reviews it and Claude resolves findings
- **THEN** each invocation receives its role settings, stage instructions and matching output contract while review remains read-only

#### Scenario: Optional procedures
- **WHEN** review and archival are disabled
- **THEN** the host can implement an issue without resolving review or archive instructions

### Requirement: Optional issue labels for coder model and effort
The host SHALL support independent `model:<name>` and `effort:<level>` GitHub issue labels when a local allowlist is configured. It SHALL restrict overrides to approved pairs for the configured coder provider and preserve all other worker settings.

#### Scenario: Existing configuration or unlabeled issue
- **WHEN** label overrides are disabled or neither label is present
- **THEN** the coder uses its configured defaults, including any omitted CLI options, and unrelated labels have no effect on model or effort

#### Scenario: Only one field changes
- **WHEN** the default is `sonnet` with `high` effort and an issue requests only `effort:medium` or only `model:opus`
- **THEN** the respective approved result is `sonnet` with `medium` effort or `opus` with `high` effort

#### Scenario: Two slots and subsequent attempts
- **WHEN** one issue requests an approved `model:haiku` and `effort:low` while a second issue has no overrides
- **THEN** the first assignment retains that pair across implementation, retries, quota recovery, review fixes and conflict repairs even if labels change mid-run
- **AND** the second issue, reviewer and archive worker retain their own settings
- **AND** telemetry and the dashboard show each attempt's effective model and effort, identifying CLI defaults when unspecified

#### Scenario: Invalid request
- **WHEN** overrides are enabled and a field has multiple distinct values, an empty or unknown value, or the resolved pair is disallowed
- **THEN** the host skips that issue before coder invocation, identifies the issue and invalid setting, and continues processing other eligible work
- **AND** corrected labels can take effect on a subsequent selection
