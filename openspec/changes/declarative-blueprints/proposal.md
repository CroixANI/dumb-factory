# Proposal

## Why

Today the PR lifecycle determines when to run an agent and how to interpret its response. Operators need to vary workers and review routes without granting a model control over publication or requiring new repository files.

## What Changes

- Offer an opt-in, versioned JSON blueprint with named stages, workers, typed results and bounded transitions. Keep the existing workflow as the default.
- Run agent stages through the existing harness adapters. Go executes host actions and waits for human decisions.
- Reuse the [embedded skills](../archive/2026-12-30-repo-init-and-embedded-skills/proposal.md) and [telemetry identifiers](../archive/2026-12-18-progress-and-cost-dashboard/proposal.md). Follow the [Open Factory design notes](../../../docs/open-factory-spec.md).

## Capabilities

### New Capabilities

- `declarative-blueprints`: validate and execute local workflow graphs using deterministic routing and host-enforced safeguards.

### Modified Capabilities

None. The new entry point preserves existing PR, review and slot guarantees.

## Impact

Configuration, worker dispatch, review orchestration, host actions and telemetry. Use only Go's standard library. No Warp service, YAML loader, downloaded schemas or repository initialization.
