# Proposal

## Why

Phase 2A can compute an archive plan from a repository snapshot. Historical replay establishes a baseline. Running the comparison during real milestone archives will reveal how often the planner and the deployed workflow produce the same result.

## What Changes

- Add an opt-in comparison for new automatic milestone archives.
- Compare the expected plan with the host-verified archive commit using the same source revision, change list and archive date.
- Persist a bounded outcome for each eligible archive comparison. Keep the existing coder, verification, publication and milestone closure workflow in charge.

## Capabilities

### New Capabilities

### Modified Capabilities

- `milestone-auto-release` gains an opt-in archive plan comparison and observable outcomes.

## Impact

The change affects archive delivery, Git snapshot collection, configuration and run telemetry. This is the first increment of Phase 2B. Writing a plan to a worktree and publishing Go-generated archives depend on a later design for authorization and isolated project checks.
