# pr-attribution Specification

## Purpose

Defines clear visual attribution on GitHub PR lists and commit history so humans can immediately tell which PRs and commits were produced by an autonomous coding harness.

## Requirements

### Requirement: Automatic `agent:<provider>` PR label
The system SHALL apply an `agent:<provider>` label (such as `agent:claude`, `agent:antigravity`, or `agent:codex`) to every pull request published from the host when a coder provider is known.

#### Scenario: Labeling PR published by host
- **WHEN** `PublishPR` creates a pull request after a coder with effective provider `antigravity` commits a branch
- **THEN** the host ensures label `agent:antigravity` exists (best-effort) and attaches it to the created PR without failing PR publication if labeling fails transiently

#### Scenario: Omitting label when provider is empty
- **WHEN** `PublishOptions.CoderProvider` is empty
- **THEN** `PublishPR` creates the PR normally without attempting to add an `agent:` label

### Requirement: Commit `Co-Authored-By` attribution in workflow skills
The repository workflow skills (`.agents/skills/implement-issue/SKILL.md` and `.agents/skills/archive-milestone/SKILL.md`) SHALL instruct the coder to append an appropriate `Co-Authored-By` trailer to its git commit messages.

#### Scenario: Skill includes Co-Authored-By commit convention
- **WHEN** the coder commits changes following `implement-issue/SKILL.md` or `archive-milestone/SKILL.md`
- **THEN** the skill instructs appending a `Co-Authored-By` trailer identifying the coding assistant so GitHub renders dual-author attribution on commits

### Requirement: Preserve existing repository labels
The host SHALL preserve existing label metadata for attribution and human escalation.

#### Scenario: Existing or concurrently created label
- **WHEN** the target label already exists or another worker creates it concurrently
- **THEN** the host attempts attachment without overwriting its name, color or description and warns if attachment fails

### Requirement: Coder settings on published PRs
The host SHALL independently attach `model:<name>` and `effort:<level>` for explicit settings forwarded to the publishing coder CLI on issue and archive PRs. It SHALL omit missing, unsupported or invalid settings and preserve the published PR if labeling fails.

#### Scenario: Explicit settings
- **WHEN** the Claude coder publishes with model `sonnet` and effort `high`
- **THEN** the PR receives `agent:claude`, `model:sonnet` and `effort:high` regardless of reviewer settings

#### Scenario: Only model forwarded
- **WHEN** the coder CLI receives a model and no effort option
- **THEN** the host adds the model label alongside the provider label and omits the effort label
