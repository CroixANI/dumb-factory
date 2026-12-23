# Proposal

## Why

One milestone archive took 26 failed runs and a successful retry. Counting each run as a separate outcome buried other work in history. Establish consistent totals before the 0.0.10 Factory Panel redesign.

## What Changes

- Count one outcome per issue or archive cycle and per logical workflow step. Keep physical runs visible separately.
- Show a single expandable row per cycle with a run count only for repeated work.
- Include all actual executions in usage and infer groups from existing summaries.
- Explain retries and distinguish worker time, quota pauses and PR waits. Attribute measured spend to tasks and PRs.
- Surface cache reads, cache writes and reasoning token counts when reported, with independent coverage.
- Report published and failed release versions separately from GitHub Actions attempts. Keep incomplete coverage visible.

## Capabilities

### New Capabilities

None.

### Modified Capabilities

- `run-telemetry-store` tracks cycles and step occurrences across retries and rebuilds grouped totals.
- `progress-dashboard` presents grouped outcomes and attempt details in live and offline views.

## Impact

Read-only GitHub Releases and Actions queries, delivery and release tracing, durable summaries, store snapshots, the status API and both dashboard renderers change together. Preserve existing run records and API fields. Scheduling, retry policy and visual redesign remain outside this change.
