# Proposal

## Why

Claude Code can return several terminal results from one `claude -p` run. When a background command finishes after Claude has answered, Claude Code starts another turn and emits a further result. The factory treated any second result as a contradiction. The reviewer of PR #449 approved twice, yet the factory stopped automation and left the PR in Draft.

## What Changes

- Use the last terminal result of a Claude stream for every headless role.
- Fail when the last result is an error, lacks a valid structured output, or is followed by a turn that never returned a result.
- Keep rejecting repeated results that Claude Code does not attribute to a follow-up turn of the same session.
- Sum tokens, turns and duration across results and take the cost from the running total.
- Base quota detection on the last result.

## Capabilities

### New Capabilities

None.

### Modified Capabilities

- `multi-harness-coder` defines which Claude result counts for coder roles.
- `automated-pr-review` defines the verdict when results disagree.
- `run-telemetry-store` defines usage across several results.
- `harness-rate-limit-pause` limits quota evidence to the last result.

## Impact

The Claude stream decoder in `internal/runner` and its documentation change. CLI arguments, other providers and stored record formats stay unchanged.
