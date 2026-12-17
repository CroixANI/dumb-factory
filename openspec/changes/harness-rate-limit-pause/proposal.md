# Proposal

## Why

Two slots retried the same exhausted Claude quota hundreds of times before the reported reset. A quota pause should preserve the current work and keep unrelated PR monitoring running.

## What Changes

- Recognize verified harness quota errors and wait until the reported reset. Use bounded backoff when the deadline is unknown.
- Coordinate coder, review, fix and archive calls sharing a provider. Resume on the configured provider and preserve the logical review round.
- Record safe pause and recovery events for operators. A future HTML dashboard can display those transitions.

## Capabilities

### New Capabilities
- `harness-rate-limit-pause` — quota detection, provider availability, timed recovery and notification events.

### Modified Capabilities
- `worker-pool` — distinguish a paused operation from an ordinary failed issue.
- `automated-pr-review` — retain a Draft across quota waits without consuming review rounds or requesting human review.

## Impact

Affects the runner adapters, scheduler, review loop, archive runner and structured logs. Keep the existing configuration and stdlib constraint. No automatic provider switching or permission changes.
