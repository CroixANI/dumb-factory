# Proposal

## Why

A repository should be able to use the factory without copying instructions or accepting changes to its templates and labels. Keep project-specific skills usable and let an operator change the harness behind a role.

## What Changes

- Embed generic Markdown instructions for implementation, review, review fixes, conflict repair and optional OpenSpec archival.
- Resolve overrides in memory. Startup creates no skills, workflow files, GitHub templates or labels. No `init` command is required.
- Separate a worker's role, harness settings and skill. Preserve existing coder and reviewer configuration.
- In `release/0.0.14`, let maintainers choose a coder model and reasoning effort per GitHub issue using optional `model:<name>` and `effort:<level>` labels. This lets routine tasks use less expensive settings while complex work can use more reasoning. Show the effective settings in the dashboard.

## Capabilities

### New Capabilities

- `repo-onboarding-init`: automatic skill resolution and worker bindings with optional issue labels without repository setup. The historical capability name identifies this planning change.

### Modified Capabilities

None. Existing explicit paths and opt-in archive behavior remain supported.

## Impact

GitHub issue selection, configuration and prompt builders, telemetry, dashboard, embedded assets, runner adapters, tests and onboarding documentation. [Blueprints](../declarative-blueprints/proposal.md) will reuse these bindings in 0.1.0.
