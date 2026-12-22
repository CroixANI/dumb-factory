# Proposal

## Why

Antigravity review can stop before the reviewer sees a large patch. Moving a long argument to stdin still leaves a single prompt, a 1 MiB host budget and the model's own context limit.

## What Changes

- Target 0.0.7 with an opt-in read-only `agy acp` reviewer. Keep existing headless configurations working.
- Give one reviewer a short assignment and access to a verified local checkout. Let it inspect Git and read files on demand. Require evidence of inspection and reject incomplete reviews.
- Use the [per-attempt MCP result channel](../ephemeral-stdio-mcp/proposal.md) for typed review submissions. Separate transport failures from findings and quota pauses.
- Measure where headless and ACP fail on the same fixtures, including a defect beyond the original host limit. Keep the ACP coder for 0.0.8.

## Capabilities

### New Capabilities
- `antigravity-acp-review` — local inspection, scoped permission decisions and one verified verdict per round.

### Modified Capabilities
- `automated-pr-review` — select the ACP reviewer without changing the existing headless path.
- `run-telemetry-store` — distinguish ACP attempts and completion from streamed headless output.

## Impact

Affects reviewer configuration, runner, delivery revision verification, review recovery, telemetry and operator documentation. Depends on the MCP child for final results. The factory uses installed Git, gh and the selected harness through its CLI or supported protocols. ACP requires no extra sandbox program, Go module or global setup. The harness owns its sandbox. The factory checks permissions, evidence and revisions. Merge authority stays with the human and transport fallback remains explicit.
