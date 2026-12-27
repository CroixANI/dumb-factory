# Proposal

## Why

One milestone archive took 26 failed runs and a successful retry. Counting each run as a separate outcome buried other work in history. Establish consistent totals before the 0.0.10 Factory Panel redesign.

## What Changes

- Count one outcome per issue or archive cycle and per logical workflow step. Keep physical runs visible separately.
- Show a single expandable row per cycle with a run count only for repeated work.
- Include all actual executions in usage and infer groups from existing summaries.
- Explain retries and distinguish worker time, quota pauses and PR waits. Attribute measured spend to tasks and PRs.
- Surface cache reads, cache writes and reasoning token counts when reported, with independent coverage.
- Report published and failed release versions separately from GitHub Actions attempts. Add a structured release workflow run name for future attribution and flag incomplete historical coverage.
- Capture active work, provider availability, review history and observed workflow transitions before the redesign.
- Support detailed slot cards and a stable task page with fixed built-in stage sequences in 0.0.10.
- Move task history, 10 tasks per page, and release outcomes from the main screen to their own pages in both views.
- Redesign the live dashboard and offline report with the Factory Panel design system, including light and dark themes, narrow layouts and view state that survives live updates.

## Capabilities

### New Capabilities

None.

### Modified Capabilities

- `release-publication` identifies milestone and tag runs before jobs start.
- `run-telemetry-store` tracks cycles and step occurrences across retries and rebuilds grouped totals.
- `progress-dashboard` presents grouped outcomes and attempt details in live and offline views using the Factory Panel design system.

## Impact

Release workflow naming, optional human reviewer configuration, read-only GitHub Releases, Actions, PR and review queries, delivery and release tracing, durable summaries, store snapshots, the status API and both dashboard renderers change together. Preserve existing run records and API fields. Plan both phases together in release/0.0.10 before dispatch. Merge telemetry first without intermediate archiving, milestone closure or tagging. Ship it with Factory Panel in 0.0.10. This change defines the data contracts, view contracts and the Factory Panel redesign based on `docs/design`. Scheduling and retry policy stay unchanged. Dynamic blueprint rendering follows in 0.1.0.
