# Agent runtime direction

This is a migration plan. See [architecture](architecture.md) for shipped behavior and the [roadmap](roadmap.md) for release order.

## Ownership

| Question | Authority |
| --- | --- |
| Which task, role and revision are running? | The factory owns the issue claim, logical stage, review round, checkout and verified Git identities. |
| How does the agent receive work? | The role's adapter controls configuration, permissions, session, prompts, cancellation and shutdown. |
| How does a result arrive? | A configured result channel provides a typed candidate. The host checks completion, schema and current revision before acting. |
| How much did it cost? | The existing telemetry writer consumes normalized observations with source and coverage. |
| Can a change merge? | Existing host checks and human merge authority remain in force. |

## Migration

1. **Review first.** [Antigravity ACP](../openspec/changes/antigravity-acp/proposal.md) lets the agent inspect a pinned checkout on demand. [Per-attempt MCP](../openspec/changes/ephemeral-stdio-mcp/proposal.md) delivers the verdict. A larger pipe alone cannot guarantee complete review.
2. **Coding next.** Exercise the same client with explicit edit permissions and submit_result. Compare fresh and continued sessions for fixes. Keep reviewer context independent. Do not offer a reviewer the coder's tools.
3. **Second protocol.** Use Codex App Server over stdio. Compare its turn, item, interrupt and usage semantics with ACP before extracting a common interface. Require an adapter compatibility test for each supported version.
4. **Claude.** Test session hooks and scoped MCP in trusted worktrees. Require reliable unattended prompts, cancellation, permissions and completion without terminal scraping or a required shared daemon. Keep the existing transport if these conditions fail.

Roll out per role. Unsupported combinations fail before dispatch. Allow an explicit operator rollback for future runs. Never replay a failed paid invocation on a different transport automatically. Keep transient state private to the attempt, independent of slot and checkout reuse.

## Measurements from the first adapter

Join repository, issue, PR head, run, stage, role, logical round and attempt to session and turn when known. A session can span attempts. A turn can contain several model requests. Record transport, harness version, effective model and effort, procedure digest, timing, outcome, retries and failure phase. Distinguish the supplied procedure from observed skill loading.

Keep input, output, cache, reasoning and reported cost separately with provider semantics. Derive deltas from cumulative counters only with a known baseline. Do not sum parent and child totals or count context occupancy as spend. Keep tariff estimates separate from reported cost. Report coverage alongside aggregates. Do not copy prompts, patches or tool arguments into shared metrics.

For delivery reports, retain claim, verified AI approval, Ready, human review and merge timestamps separately. Invalidate stale approval after a push. Report quota waits separately and label Ready-to-merge as elapsed wait, which may include CI. Later link issues to features and releases, confirmed regressions and observation windows. Compare versions on the same fixtures before attributing cost or quality differences to a skill.
