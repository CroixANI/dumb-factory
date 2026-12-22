## Why

A positive `poll_interval` can overflow when converted from seconds to nanoseconds. A wrapped interval can cause immediate retries or an unintended polling cadence.

## What Changes

Reject intervals above 9,223,372,036 seconds during startup, resume and interactive setup. Preserve the existing defaults.

## Capabilities

### Modified Capabilities

- `worker-pool` checks the polling interval before starting work.

## Impact

Only previously overflowing values require configuration changes.
