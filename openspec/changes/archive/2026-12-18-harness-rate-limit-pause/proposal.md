# Proposal

Planned for `release/0.0.6` alongside [progress-and-cost-dashboard](../progress-and-cost-dashboard/proposal.md).

## Why

Two slots retried the same exhausted Claude quota hundreds of times before the reported reset. A quota pause should preserve the current work and keep unrelated PR monitoring running.

## What Changes

- Recognize verified harness quota errors and wait until the reported reset. Use bounded backoff when the deadline is unknown.
- Coordinate coder, review, fix and archive calls sharing a provider. Resume on the configured provider and preserve the logical review round.
- Retain conflict repair work across a pause and recheck ownership before resuming.
- Emit safe provider transitions for the 0.0.6 dashboard. Keep scheduling independent of the telemetry writer.
- Under `--once`, fail the batch without waiting for quota recovery and print the final summary after cleanup.

## Capabilities

### New Capabilities
- `harness-rate-limit-pause` — quota detection, provider availability, timed recovery and notification events.

### Modified Capabilities
- `worker-pool` — distinguish a paused operation from an ordinary failed issue.
- `automated-pr-review` — retain a Draft across quota waits without consuming review rounds or requesting human review.

## Impact

Affects the runner adapters, scheduler, review loop, archive runner and structured logs. Keep the existing configuration and stdlib constraint. No automatic provider switching or permission changes.
