# Proposal

## Why

Completed Features without a release milestone leave their OpenSpec changes active until someone archives them manually. Give maintainers a way to ask the factory to open that archive PR without starting a release.

## What Changes

- Add an explicit command to archive the referenced OpenSpec changes of a completed Feature without a milestone.
- Verify completion and maintainer authority, then reuse the existing archive coder and host publication checks.
- Reuse an existing verified archive PR and compare new archive commits when archive plan comparison is enabled.

## Capabilities

### New Capabilities

- `feature-openspec-archive` defines the explicit command and its delivery behavior.

### Modified Capabilities

- `public-issue-approval` defines scoped authorization for explicit archive requests against completed Features.
- `run-telemetry-store` tracks Feature archive cycles through verified merge.

## Impact

The command affects the CLI, GitHub evidence, archive delivery and run telemetry. It returns after publishing or finding the PR. Automatic Feature discovery, release actions and applying plans without a coder belong to later changes.
