# Proposal

## Why

Antigravity review can stop before the reviewer sees a large patch. Moving a long argument to stdin still leaves a single prompt, a 1 MiB host budget and the model's own context limit.

## What Changes

- Target 0.0.7 with an opt-in read-only `agy acp` reviewer. Keep existing headless configurations working.
- Split verified review evidence into bounded, independently reviewed parts. Require complete coverage and a final cross-file review before one round can approve the current head.
- Use the [per-attempt MCP result channel](../ephemeral-stdio-mcp/proposal.md) for typed review submissions. Separate transport failures from findings and quota pauses.
- Measure where headless and ACP fail on the same fixtures, including a defect beyond the original host limit. Keep the ACP coder for 0.0.8.

## Capabilities

### New Capabilities
- `antigravity-acp-review` — bounded evidence, isolated sessions and one verified verdict per round.

### Modified Capabilities
- `automated-pr-review` — select the ACP reviewer without changing the existing headless path.
- `run-telemetry-store` — distinguish ACP attempts and completion from streamed headless output.

## Impact

Affects reviewer configuration, runner, delivery evidence collection, review recovery, telemetry and operator documentation. Depends on the MCP child for final results. No new dependencies, global setup, automatic transport fallback or changes to merge authority.
