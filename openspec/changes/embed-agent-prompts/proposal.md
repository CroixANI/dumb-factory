# Proposal

## Why

Factory instructions are spread across Go string builders. Editing Markdown requires escaping backticks and tracking whitespace across calls, while the CI prompt repeats the attempt limit.

## What Changes

- Embed factory-owned Markdown for implementation, review, fixes, conflict and CI repair, archival, quota recovery, ACP, AGY and host commits.
- Preserve the exact prompt bytes for identical inputs and keep repository skills as literal input.
- Cover composition and provider constraints with regression tests.

## Capabilities

### New Capabilities

None.

### Modified Capabilities

None. This refactor preserves the existing agent contracts.

## Impact

Delivery and runner prompt construction, internal resources and tests. No configuration, runtime dependency, skill resolution or PR comment format changes.
