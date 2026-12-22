# Proposal

## Why

A harness can finish its work yet lose the result in free-form output. The factory needs one validated local handoff per attempt, independent of how it sends the task or receives progress.

## What Changes

- Add a small stdio child in the existing Go binary. Each invocation exposes exactly one role-specific submission tool.
- Deliver the channel and `submit_review` for the [opt-in Antigravity ACP reviewer](../antigravity-acp/proposal.md) in 0.0.7. That change owns large review inputs and session control.
- Define and test the `submit_result` contract for the subsequent ACP coder. Keep current headless roles, archive behavior and default transports unchanged.
- Store temporary configuration and results in a private runtime directory per attempt. Leave worktree allocation and cleanup to the existing manager.

## Capabilities

### New Capabilities
- `stdio-result-handoff` — dual MCP discovery, typed submission and validated consumption.

### Modified Capabilities
- `runtime-workspace` — isolate temporary result state from checkout and durable history.
- `multi-harness-coder` — protect existing result contracts when the reviewer uses MCP.

## Impact

Affects child dispatch, runner validation, runtime storage and adapter tests. No provider SDK, new login, global config edits, daemon or network listener. Enabling a role requires a separate integration and verified unattended operation.
