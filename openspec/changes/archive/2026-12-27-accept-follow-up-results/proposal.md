# Proposal

## Why

Claude Code can return several terminal results from one `claude -p` run. When a background command finishes after Claude has answered, Claude Code starts another turn and emits a further result. The factory treated any second result as a contradiction. The reviewer of PR #449 approved twice, yet the factory stopped automation and left the PR in Draft.

## What Changes

- Use the last terminal result of a Claude stream for every headless role.
- Fail when any result is an error, or when the last one lacks a valid structured output or is followed by a turn that never returned a result.
- Accept further results only from follow-up turns that the session started itself, in an unbroken sequence.
- Start Claude with messages from other sessions refused.
- Sum tokens, turns and duration across results and take the cost from the running total.
- Base quota detection on the latest failed result.

## Capabilities

### New Capabilities

None.

### Modified Capabilities

- `multi-harness-coder` defines which Claude result counts for coder roles.
- `automated-pr-review` defines the verdict when results disagree.
- `run-telemetry-store` defines usage across several results.
- `harness-rate-limit-pause` defines quota evidence across several results.

## Impact

The Claude stream decoder in `internal/runner` and its documentation change. Claude gets one more CLI argument. Other providers and stored record formats stay unchanged.
