# Design

## Context

The host already reads Markdown into prompts and supplies an output schema to the harness. Ship instructions in the binary so each repository can start without installing agent-discovery files.

## Goals / Non-Goals

Provide generic skills and reusable worker bindings, retain explicit paths and leave the checkout unchanged during setup. Existing Git, GitHub CLI, harness and user configuration prerequisites still apply. No automatic provisioning, interactive skill registration, workflow graph execution or OpenSpec CLI installation.

## Decisions

### Skills

Embed plain Markdown using `go:embed`. A skill describes the procedure. The host supplies task context, permissions and the expected response contract independently. Read project checks from repository guidance. Keep OpenSpec conventions confined to workflows that use them.

Resolve a logical skill from the trusted repository root in order:

1. An explicit path from configuration (a future selected stage may provide its own explicit path).
2. `.dumb-factory/skills/<name>.md`.
3. Existing `.agents/skills/<name>/SKILL.md`.
4. The bundled instruction.

Keep omitted paths distinct from defaults during setup. Only absent implicit candidates allow fallback. Reject unreadable or empty overrides and paths escaping the root. Log the selected source without dumping prompt contents. Read from the trusted checkout before execution so a proposed change cannot replace its own reviewer instructions.

### Workers

Map current coder and reviewer settings to named worker roles with provider, binary, model and effort. Keep reviewer opt-in. Use coder settings for implementation, review fixes, conflict repair and archive work. Bind each to its own skill and existing coder response contract. Preserve project checks and original task context during repair. Review stays read-only and uses its reviewer contract.

### Per-issue coder settings for 0.0.13

Use existing GitHub issue labels so maintainers can choose settings during task decomposition. No Projects field or automatic label creation is required. An optional allowlist in local coder configuration defines permitted model and effort pairs for the selected provider. Omission disables label handling. A pair may explicitly allow an unset field to retain a CLI default.

Before dispatch, copy the configured coder settings for that issue. Match label prefixes and values case-insensitively against configured names, preserving canonical values for the CLI. Replace only the fields supplied and validate the resulting pair. For example, with `sonnet` and `high` configured, `effort:medium` requests `sonnet` and `medium`. Reject ambiguous, empty or disallowed requests before launching a coder. Identify the issue and invalid field in a diagnostic, continue selecting other work and reconsider corrected labels on a later poll.

Keep this binding through retries, quota pauses, review fixes and conflict repairs for the same assignment. A fresh assignment resolves labels again. Never pass raw label text to a shell or change the provider, binary, skill, reviewer, archive worker or another slot. Record the model and effort supplied to the CLI per attempt. Display omitted settings as CLI defaults and keep provider-reported usage separate.

### Repository footprint

A configured run needs no factory-owned repository files. Existing logs, locks and state stay outside the checkout. Normal issue work, PR publication and labels applied during processing remain possible. Archive only when enabled and applicable. A project without OpenSpec can use the default issue and review flow.

## Risks / Trade-offs

Embedded defaults change with the binary. Explicit overrides let repositories pin instructions. A missing explicitly configured path fails with an actionable diagnostic. A disabled reviewer or archive step does not require resolving its skill.
