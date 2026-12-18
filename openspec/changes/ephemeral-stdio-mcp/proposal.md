# Proposal

## Why

Today the Developer can finish a commit but lose the handoff because the CLI wraps its answer in prose or a provider-specific envelope. A typed tool call gives the host a single result contract while keeping progress, diagnostics and the human decision to merge separate.

## What Changes

- Add `dumb-factory mcp --issue <N>` to the Go binary. Each harness launches its own stdio child with exactly one tool, `submit_result`. Normal invocation continues to poll GitHub.
- **BREAKING** For Claude and Antigravity issue coding, review fixes and issue conflict repairs, require a valid submission and successful execution. A plausible answer on stdout cannot rescue a missing submission. Keep non-interactive CLI invocation, existing CLI logins and bounded streaming.
- Isolate each issue run in a uniquely named disposable worktree. Give every invocation fresh MCP configuration and a single-use `.dumb-factory-result.json`. Remove both before checking the checkout or publishing.
- Reuse provider quota handling, publication checks and review budgets. Preserve Codex, read-only reviewers and milestone archive workflows on their existing transports.
- Leave the release unassigned. Integrate after the streaming and quota contracts planned in 0.0.6. No global installation, new authentication, persistent daemon or listening port.

## Capabilities

### New Capabilities
- `stdio-result-handoff` — MCP lifecycle, typed submission, ephemeral configuration and safe result consumption.

### Modified Capabilities
- `multi-harness-coder` — choose the result transport by provider and workflow, preserve domain validation and classify execution failures before accepting a result.
- `runtime-workspace` — uniquely identify issue worktrees and separate invocation cleanup from issue cleanup.

## Impact

Affects CLI routing, `internal/runner`, `internal/git`, issue prompts and skills, repair wiring, tests and operator docs. Keep Go stdlib only. CLI versions must demonstrate unattended tool discovery and invocation before enabling the new path. No production changes or release assignments in this proposal.
