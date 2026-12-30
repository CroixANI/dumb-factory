# Design

## Context

The host already reads Markdown into prompts and supplies an output schema to the harness. Ship instructions in the binary so each repository can start without installing agent-discovery files.

## Goals / Non-Goals

Provide generic skills and reusable worker bindings, retain explicit paths and leave the checkout unchanged during setup. Existing Git, GitHub CLI, harness and user configuration prerequisites still apply. No automatic provisioning, interactive skill registration, workflow graph execution or OpenSpec CLI installation.

## Decisions

### Skills

Embed plain Markdown using `go:embed`. A skill describes the procedure. The host supplies task context, permissions and the expected response contract independently. The host supplies the project checks from [repository commands](#repository-commands). Keep OpenSpec conventions confined to workflows that use them.

Resolve a logical skill from the trusted repository root in order:

1. An explicit path from configuration (a future selected stage may provide its own explicit path).
2. `.dumb-factory/skills/<name>.md`.
3. Existing `.agents/skills/<name>/SKILL.md`.
4. The bundled instruction.

Keep omitted paths distinct from defaults during setup. Only absent implicit candidates allow fallback. Reject unreadable or empty overrides and paths escaping the root. Log the selected source without dumping prompt contents. Read from the trusted checkout before execution so a proposed change cannot replace its own reviewer instructions.

### Workers

Map current coder and reviewer settings to named worker roles with provider, binary, model and effort. Keep reviewer opt-in. Use coder settings for implementation, review fixes, conflict repair and archive work. Bind each to its own skill and existing coder response contract. Preserve project checks and original task context during repair. Review stays read-only and uses its reviewer contract.

### Per-issue coder settings for 0.0.12

Use existing GitHub issue labels so maintainers can choose settings during task decomposition. No Projects field or automatic label creation is required. An optional allowlist in local coder configuration defines permitted model and effort pairs for the selected provider. Omission disables label handling. A pair may explicitly allow an unset field to retain a CLI default.

Before dispatch, copy the configured coder settings for that issue. Match label prefixes and values case-insensitively against configured names, preserving canonical values for the CLI. Replace only the fields supplied and validate the resulting pair. For example, with `sonnet` and `high` configured, `effort:medium` requests `sonnet` and `medium`. Reject ambiguous, empty or disallowed requests before launching a coder. Identify the issue and invalid field in a diagnostic, continue selecting other work and reconsider corrected labels on a later poll.

Keep this binding through retries, quota pauses, review fixes and conflict repairs for the same assignment. A fresh assignment resolves labels again. Never pass raw label text to a shell or change the provider, binary, skill, reviewer, archive worker or another slot. Record the model and effort supplied to the CLI per attempt. Display omitted settings as CLI defaults and keep provider-reported usage separate.

### Repository commands

The factory configuration holds an optional `repository` block: `setup_commands`, `checks` and `check_timeout`. Each command is an argument list. The host starts the program directly and never through a shell. A check has a name and a command.

- Setup. After the host prepares a worktree and before the first agent starts, it runs the setup commands in order in that worktree. The first failure ends the attempt as a preparation failure.
- Permissions and prompt. For the Claude coder the host derives the allowed commands from the first argument of each check. The built-in list keeps file tools and Git inspection only. A check cannot start `git` or `gh`, so it cannot widen the coder's Git or GitHub access. Every coder prompt lists the declared checks, so a skill need not repeat them.
- Host check step. After the host commits the coder's edits and before it publishes or pushes, it runs every check in order in the worktree, each in its own process group with a time limit and bounded output. A failure starts a coder repair with the check name and the end of its output. Two repairs are allowed per publication or push. After that the host withholds the publication and keeps the work.
- Without declared checks the step is skipped and the log says so at startup.

The commands come from the operator's configuration, outside the checkout. A change under review cannot alter them. Checks run the repository's own code with the operator's account, as the agent already does. The factory adds no sandbox.

The names follow `setupCommands` in the [Open Factory Spec](../../../docs/open-factory-spec.md). That spec has no field for checks. In a blueprint the check step is a host action.

Headless Antigravity review collects `AGENTS.md` and `openspec/config.yaml` only when the repository tracks them, so a repository without OpenSpec can use that reviewer.

### Repository footprint

A configured run needs no factory-owned repository files. Existing logs, locks and state stay outside the checkout. Normal issue work, PR publication and labels applied during processing remain possible. Archive only when enabled and applicable. A project without OpenSpec can use the default issue and review flow.

## Risks / Trade-offs

Embedded defaults change with the binary. Explicit overrides let repositories pin instructions. A missing explicitly configured path fails with an actionable diagnostic. A disabled reviewer or archive step does not require resolving its skill.

An existing Claude configuration loses `go`, `gofmt` and `golangci-lint` from the allowed commands until its operator declares checks. The startup log names the missing declaration. Host checks add their run time to every publication and push. A check that fails for a reason outside the change, such as a network outage, spends repairs and can withhold a correct change.
