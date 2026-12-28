# Proposal

## Why

The first Ctrl+C stops every agent at once. Paid turns are lost, and nothing on GitHub shows that the work was started. Operators need to stop accepting work immediately while running agents finish and deliver what they produced.

## What Changes

- **BREAKING** The first interrupt or termination request no longer stops running agent turns. The factory waits for them, within their usual time limits. A second request forces cancellation.
- Stop scheduling, retries and waits for merge or quota immediately. Start no new agent turn.
- Deliver the result of a finished turn before exit. Finished code becomes a Draft pull request, a finished review becomes its comment, and a finished fix is pushed.
- Save a review record with an unreviewed Draft, so that `dumb-factory resume --pr <number>` can start its review.
- Run agents outside the terminal's foreground process group, so that Ctrl+C reaches only the factory.
- Show a stopping factory in logs, on the dashboard and in the hub.

## Capabilities

### New Capabilities

### Modified Capabilities

- `worker-pool` replaces immediate cancellation with a two-step shutdown.
- `pr-review-resume` accepts a Draft whose review has not started because of a shutdown.
- `run-telemetry-store` publishes a draining process status.
- `progress-dashboard` and `fleet-hub` show a stopping factory.

## Impact

Release 0.0.11 affects the CLI, resume, scheduler, delivery, runners, telemetry, the dashboard and the hub. CI gains a shutdown check on macOS and Windows. A service manager must signal only the factory process first and allow enough time for a turn to finish.

Recovery commands and automatic continuation after restart are deferred. See "Deferred work" in `design.md`.
