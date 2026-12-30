# Proposal

## Why

A repository should be able to use the factory without copying instructions or accepting changes to its templates and labels. Keep project-specific skills usable and let an operator change the harness behind a role.

## What Changes

- Embed generic Markdown instructions for implementation, review, review fixes, conflict repair and optional OpenSpec archival.
- Resolve overrides in memory. Startup creates no skills, workflow files, GitHub templates or labels. No `init` command is required.
- Separate a worker's role, harness settings and skill. Preserve existing coder and reviewer configuration.
- In `release/0.0.12`, let maintainers choose a coder model and reasoning effort per GitHub issue using optional `model:<name>` and `effort:<level>` labels. This lets routine tasks use less expensive settings while complex work can use more reasoning. Show the effective settings in the dashboard.
- Let the operator declare the repository's setup and check commands in the factory configuration. The host reads them once at startup. It runs setup commands in each new worktree for issue work, allows the check programs for the Claude coder and names the checks in the prompt.
- Run setup and checks only in a verified checkout at the expected commit, with the issue approval that an agent launch needs. On recovery paths, read the approval again after the checks and before the push of a conflict repair or a CI fix.
- Run the declared checks on the host before it publishes an issue PR and before each push of a review fix, a CI fix or a conflict repair to it. A failed check returns its output to the coder for at most two repairs. Archive PRs are excluded.
- Allow ignored files that setup and checks leave in a worktree. Stop on any other change that they leave.
- **BREAKING** Remove the Go tools from the built-in Claude allowlist. A repository names its own tools.

A configuration file inside the main checkout stays supported. If it declares commands, the host runs them as the file stands at startup, whatever branch is checked out there. A configuration with commands inside a linked worktree, such as a task worktree, is refused.

## Capabilities

### New Capabilities

- `repo-onboarding-init`: automatic skill resolution and worker bindings with optional issue labels without repository setup, and declared repository commands with host checks before publication. The historical capability name identifies this planning change.

### Modified Capabilities

- `multi-harness-coder`: the Claude coder's allowed commands come from the declared checks. A check repair after a conflict merge replaces that merge under the same limits.
- `issue-claim-tracking`: check repairs after a CI fix do not use another CI attempt.
- `automated-pr-review`: headless Antigravity review evidence includes `AGENTS.md` and `openspec/config.yaml` only when the repository tracks them.

Existing explicit paths and opt-in archive behavior remain supported.

## Impact

GitHub issue selection, configuration and prompt builders, worktree verification and cleanup, publication, review, CI and conflict repair, explicit resume and its review record, telemetry, dashboard, embedded assets, runner adapters, tests and onboarding documentation. [Blueprints](../declarative-blueprints/proposal.md) will reuse these bindings in 0.1.0.
