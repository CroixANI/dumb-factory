## Why

A dashboard tab can keep showing old runs after a restart reuses the same version. A stalled status or page response can also stop polling indefinitely.

## What Changes

- Give each live dashboard server a stable instance ID and expose it in the page and status JSON.
- Refresh the repository heading, tab title and data together on a change of instance, repository or version.
- Bound the entire poll and retry failures while keeping the last snapshot visible.

## Capabilities

### Modified Capabilities

- `progress-dashboard` gains restart detection and bounded live polling.

## Impact

The embedded live page and `GET /api/status` gain matching instance metadata. The offline file and stored telemetry remain unchanged.
