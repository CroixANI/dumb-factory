# Proposal

## Why

Today the factory reads progress from `codex exec` and collects the final result from a file. For [0.0.13](../../../docs/roadmap.md#0013--codex-app-server-and-usage-of-sessions-outside-factories), operators want to follow individual tools, interrupt a specific turn and attribute token counts to the right attempt.

## What Changes

- Offer `transport: "app-server"` independently for each Codex role. Qualify read-only review first, then issue implementation and review fixes.
- Give each attempt its own stdio process, ephemeral thread and single submission tool. Require a successful turn and the existing Git and delivery checks.
- Report tool progress and cumulative usage without storing message bodies. Bound cancellation and cleanup, including failures after submission.
- Keep headless execution as the default. Keep CI fixes, conflict repairs and archives headless. Never switch transports to repeat a failed invocation.

## Capabilities

### New Capabilities

- `codex-app-server` covers the lifetime, authority, results, observations and recovery of a Codex attempt.

### Modified Capabilities

- `automated-pr-review` adds explicit App Server review and distinguishes headless transcripts from session diagnostics.

## Impact

Configuration, runner, MCP handoff, delivery, telemetry, offline fixtures and operator documentation change. Operators who opt in need a qualified Codex CLI. No new runtime dependency or shared daemon is required.

[Session usage](../session-usage/proposal.md) measures work outside the factory independently. This change does not read personal session logs or change headless result parsing.
