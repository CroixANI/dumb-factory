# Proposal

## Why

The Now section draws the five-hour and weekly limits of each provider, but nothing fills them: every row reads `no data yet`. The operator cannot see that a provider is about to run out until a call is rejected and the factory pauses.

## What Changes

- Record the limit windows that Claude Code already reports in the stream of every factory run. This needs no extra call.
- Read limits in the background for providers without a recent reading: Codex through its App Server, Claude Code through its usage command and Antigravity through `agy usage --json`.
- Add an optional `provider_limits` configuration object that selects the providers to read and the interval. The default interval is 10 minutes. Antigravity is read only when it is listed.
- Keep the last reading in `limits.json` across restarts.
- Show on a row only the windows that its reading contains, because some accounts have only a weekly window.
- Mark a reading older than 30 minutes as stale. A stale reading never triggers needs attention or a projection.

Limits are display only. They never pause, resume or reorder work.

## Capabilities

### New Capabilities

- `provider-limits`: where limit windows come from, how often they are read, how readings are validated, stored and aged, and how the operator selects providers.

### Modified Capabilities

None. The rows, the pace projection and the API format are defined in `progress-dashboard` by the unarchived change `dashboard-sections`. That change is updated where it required both windows on every row.

## Impact

The runner reports limit readings from the Claude stream. A new package reads limits through provider programs. The telemetry writer gains an input and a file. The configuration gains an optional object, and older builds ignore it. The status API format stays unchanged: `provider_limits` is no longer always empty. Scheduling, quota pauses and stored run records do not change.

This change delivers item 1 of `docs/design/missing-data.md`. Item 2, pausing one model group, changes scheduling and stays out of scope.
