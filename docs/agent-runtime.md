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

## Verified ACP inspection

The installed Antigravity harness enforces its sandbox, uses the operator's login and can perform native reads without asking the factory. Use ACP with a trusted harness and checkout. Post-run Git checks can detect a dirty worktree or moved revision. External reads and transient side effects remain under harness control. Before sending the assignment, the factory confirms plan mode and the requested model and effort. It binds each permission decision to the session, request ID, tool identity, arguments and working directory.

| Requested operation | Factory decision |
| --- | --- |
| Read an allowlisted regular file in the checkout | Allow once after checking the literal path and excluding symlink traversal. |
| Inspect local Git state | Allow once for the exact supported forms of `status`, `ls-files`, pinned `log`, `show` and `diff`. The diff commands disable pagers, external diff helpers and text conversion. |
| Submit the verdict | Allow once for the current attempt's MCP server and validated `submit_review` arguments. |
| Write, use the network, read an external path, chain commands or request only a persistent grant | Reject or cancel the request and stop the attempt. |

For approval the host matches completed tool output against each full per-file text diff from merge base to head, including deletions, and the complete blobs at head for `AGENTS.md`, `openspec/config.yaml` and the referenced OpenSpec documents. Status, diff statistics, samples, truncated output and native reads without callbacks earn no inspection credit. A binary summary or mode-only diff cannot prove text coverage. An actionable `request_changes` can still be accepted with partial coverage. ACP frames are bounded to 1 MiB and the session to 30 minutes. A small assignment can still consume substantial model context. [Native qualification and usage](agy-acp-native-review.md)

## Migration

1. **Review first.** [Antigravity ACP](../openspec/changes/archive/2026-12-22-antigravity-acp/proposal.md) lets the agent inspect a pinned checkout on demand. [Per-attempt MCP](../openspec/changes/archive/2026-12-22-ephemeral-stdio-mcp/proposal.md) delivers the verdict. A larger pipe alone cannot guarantee complete review.
2. **Coding next.** Exercise the same client with explicit edit permissions and submit_result. Compare fresh and continued sessions for fixes. Keep reviewer context independent. Do not offer a reviewer the coder's tools.
3. **Second protocol.** Use Codex App Server over stdio. Compare its turn, item, interrupt and usage semantics with ACP before extracting a common interface. Require an adapter compatibility test for each supported version.
4. **Claude.** Test session hooks and scoped MCP in trusted worktrees. Require reliable unattended prompts, cancellation, permissions and completion without terminal scraping or a required shared daemon. Keep the existing transport if these conditions fail.

Roll out per role. Unsupported combinations fail before dispatch. Allow an explicit operator rollback for future runs. Never replay a failed paid invocation on a different transport automatically. Keep transient state private to the attempt, independent of slot and checkout reuse.

## Measurements from the first adapter

For an ACP review, the run history records the logical round and a separate attempt with the effective settings, instruction digest, session and turn IDs when available, prompt size, permission counts and failure phase. Use those fields to diagnose a stopped review. The headless transcript format applies only to headless invocations. ACP keeps raw protocol frames and tool arguments out of shared history.

Join repository, issue, PR head, run, stage, role, logical round and attempt to session and turn when known. A session can span attempts. A turn can contain several model requests. Record transport, harness version, effective model and effort, procedure digest, timing, outcome, retries and failure phase. Distinguish the supplied procedure from observed skill loading.

Keep input, output, cache, reasoning and reported cost separately with provider semantics. Derive deltas from cumulative counters only with a known baseline. Do not sum parent and child totals or count context occupancy as spend. Keep tariff estimates separate from reported cost. Report coverage alongside aggregates. Do not copy prompts, patches or tool arguments into shared metrics.

For delivery reports, retain claim, verified AI approval, Ready, human review and merge timestamps separately. Invalidate stale approval after a push. Report quota waits separately and label Ready-to-merge as elapsed wait, which may include CI. Later link issues to features and releases, confirmed regressions and observation windows. Compare versions on the same fixtures before attributing cost or quality differences to a skill.
