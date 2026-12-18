# Spec Delta

## Purpose

Allow a configured factory to use embedded skills with optional local overrides and no repository scaffolding.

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
