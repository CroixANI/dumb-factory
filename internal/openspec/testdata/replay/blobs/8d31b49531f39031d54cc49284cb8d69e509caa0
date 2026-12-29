# Proposal

## Why

A failed milestone completion is retried after a fixed `poll_interval`. An archive that could not be authorized ran again about every 40 seconds until the cause was fixed. Repeated attempts fill the run history and can spend agent tokens when the failure happens after the coder starts.

## What Changes

- Double the retry delay of a milestone after each consecutive failure, starting at `poll_interval` and capped at one hour.
- Reset the delay when the milestone is closed by the factory or by hand, and on restart.

## Capabilities

### New Capabilities

None.

### Modified Capabilities

- `milestone-auto-release` delays repeated failed completion attempts progressively.

## Impact

Idle milestone reconciliation in `internal/release` and the operator documentation change. Configuration, quota pauses, issue scheduling and release publication stay unchanged.
