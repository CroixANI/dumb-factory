# Proposal

## Why

Stopping the factory can kill agents in every slot and discard results during cleanup. Operators need to stop accepting work immediately while letting paid turns finish safely.

## What Changes

- **BREAKING** The first interrupt or termination request waits without a deadline for active agent turns. A second request forces cancellation.
- Stop scheduling, retries and merge waits immediately. Validate and preserve completed work before releasing slots or removing worktrees.
- Allow operators to acknowledge manual custody of unpublished non-review work by pending ID, including before a PR exists or when a crash left no checkpoint.
- Report draining progress and keep unfinished delivery for explicit recovery after restart. Startup never continues or publishes it.

## Capabilities

### New Capabilities

### Modified Capabilities

- `worker-pool` replaces shared worker cancellation with coordinated shutdown across all agent transports.
- `runtime-workspace` protects unresolved checkouts across shutdown and restart.
- `pr-review-resume` defines interrupted standalone outcomes and explicit recovery.
- `run-telemetry-store` distinguishes a drained run from a crash.

## Impact

Release 0.0.11 affects the CLI, resume, scheduler, delivery, runners, workspace cleanup and telemetry. Supervisors must allow enough time and signal the factory first.
