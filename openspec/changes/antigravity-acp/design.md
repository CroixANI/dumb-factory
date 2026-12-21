# Design

## Context

Both ordinary review and resume call `agyReviewPrompt` in delivery. Headless switches from argv to stdin above 120 KiB (12 KiB on Windows). Collection independently rejects prompts over 1 MiB. Neither threshold establishes the provider's limit. The earlier ACP probe verified session creation and MCP discovery only.

## Goals / Non-Goals

Deliver a review larger than today's host budget under explicit bounds. Keep one review comment and one round per verified revision. Defer coder migration, session reuse across revisions, automatic provider switching and dashboard redesign.

## Decisions

1. **Compare before rollout.** Replay identical sanitized fixtures via current print mode and [ACP](https://antigravity.google/docs/cli/acp/). Record bytes before encoding, transport, CLI version, model, effort, phase reached and error category. Distinguish collection, OS spawn, framing, provider context, permission and missing verdict failures. A local rejection incurs no model call.
2. **Select early.** Default to headless. For `reviewer.transport: "acp"` on agy, branch before building the legacy prompt in both delivery paths. Keep the existing Reviewer contract for other adapters. Capture immutable base, merge base and verified head. Stream the same evidence sources into a bounded private manifest outside the checkout. Use tracked blobs at the pinned revision and treat repository content as data.
3. **Bound each request.** Start with 4 MiB total source evidence and at most 32 parts of up to 256 KiB each including instructions and repeated context. Validate actual encoded frame size separately. Split along file then hunk boundaries, retaining paths, headers, line ranges and a coverage map. Split long hunks on whole UTF-8 lines with surrounding context. Include issue requirements and rules in every part. Refuse an indivisible oversized line, oversized shared context, missing required document, binary or empty diff, or budget overflow. Never omit content to fit. Byte limits do not guarantee that the model accepts a turn.
4. **Review independently.** Use a fresh sandboxed `agy acp` process and session per part. Negotiate capabilities and verify effective model, effort and read-only restrictions before sending data. Supply only the attempt's MCP entry via [session/new](https://agentclientprotocol.com/protocol/session-setup). Reject permission escalation, shell, writes and unrelated tools. If native tools or inherited servers cannot be constrained, keep this adapter unavailable. Use a single bounded round deadline, drain stderr concurrently and enforce frame limits. Cancel via session/cancel, close and reap with a bounded shutdown.
5. **Combine conservatively.** Require end_turn and exactly one valid submit_review per part. For multiple parts use one further bounded synthesis turn over the change map, summaries and findings to check cross-file effects. Fail on synthesis overflow. Preserve all blocking findings, deduplicate identical comments and never upgrade a request_changes. Route one verdict through existing severity, head, mergeability and Draft gates. A changed base or head invalidates the batch. Retain the logical round on a verified quota pause, discard incomplete coverage and rebuild with fresh attempt IDs on retry.
6. **Measure separately.** Correlate transport, CLI version, effective settings, skill digest, round, part, attempt, session and turn with the existing writer. Record evidence bytes, timings, failures and reported usage once per attempt, including unsuccessful work. Context occupancy is not billable usage. Keep missing costs unknown. Keep raw evidence out of shared metrics.

## Risks / Trade-offs

A split review costs more and can miss interactions. Test a defect spanning files and one near the end. Coverage proves delivery, not comprehension. A single part needs no synthesis. Disable ACP explicitly to return to headless for future runs. Never replay a paid turn on a different transport after failure.
