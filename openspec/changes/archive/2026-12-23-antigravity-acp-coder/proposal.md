## Why

Antigravity currently starts a headless coder process for each fix. A managed ACP session can retain the issue context through review while the factory keeps control of commits and PR state.

## What Changes

- Opt in per coder with `transport: acp` for Antigravity. Keep the existing defaults and archive workflow.
- Bind edits and one structured result to each turn. Reuse a verified live session for review fixes and recover interrupted work from durable evidence.
- Test independent reviewers, quota waits, cancellation and restart with offline peers. Document a separate live qualification procedure.

## Capabilities

### New Capabilities

- `antigravity-acp-coder`: issue coding, review fixes and safe recovery through ACP.

### Modified Capabilities

None.

## Impact

Configuration, runner, MCP result handling, delivery checkpoints, operator documentation and offline tests. No new runtime dependency for existing configurations.
