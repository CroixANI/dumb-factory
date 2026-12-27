# Design

## Context

Implementation, review, fixes, conflict repair and archive share one Claude decoder. Claude Code documents that background work [can add a further result](https://code.claude.com/docs/en/agent-sdk/cost-tracking#understand-token-usage) in single message mode, and that a run [waits for background work](https://code.claude.com/docs/en/headless#background-tasks-at-exit) and takes one more turn with its outcome. Such a result carries an [`origin`](https://code.claude.com/docs/en/agent-sdk/typescript#sdkresultmessage), usually `task-notification`. When several completions share one turn, all but the last produce empty results.

## Goals / Non-Goals

Accept documented follow-up turns without accepting an ambiguous stream. Retrying a failed review, keeping coder work after an invalid output and limiting background work stay outside this change.

## Decisions

- The last result decides, also when results disagree. A follow-up turn sees the whole session, including the earlier answer and the background outcome, so it replaces that answer. This holds for `approve` followed by `request_changes` and for the reverse. Taking the strictest verdict was rejected because it would act on a provisional answer, such as findings about a test that was still running, and it has no equivalent for coder results. An approval with blocking findings still fails validation.
- Never fall back to an earlier result. After several results the last one must carry `structured_output`. The fallback that reads JSON from the result text remains for single results only, because a follow-up may quote the earlier answer.
- Fail if any result is an error, even when a later one succeeds. After `error_max_turns` the main work is incomplete, and a turn that only answers a notification does not complete it. The latest failed result is reported, so a usage limit still pauses the provider and the step is retried. This is the only exception.
- Treat an `init` event, a main-loop assistant message, an oversized assistant record or an unreadable JSON record after a result as an unfinished turn until a new result arrives. This prevents a truncated or lost result from restoring an earlier approval. Subagent messages and task events do not start a main turn.
- Accept only origins that the session creates itself: `task-notification` without a `subkind`, which marks a finished background task, and `auto-continuation`. A `subkind` marks a scheduled trigger, another session or an external event. Reports of the session's own subagents can arrive as `peer`. Claude Code sets `senderTaskId` on them and [leaves it out for other sessions](https://code.claude.com/docs/en/agent-sdk/typescript#peer-origin-fields), so a `peer` passes only with that field and without `fromSession` or `verifiedPeerPid`. Everything else is a contradiction, including kinds added later. The first result must answer the factory prompt.
- Require the same nonempty `session_id` and, when present, a `result_index` equal to the position of the result. The index counts every result the process writes, so a gap means that a result was lost. The lost result could have been an error.
- Start Claude with [`crossSessionInbound`](https://code.claude.com/docs/en/settings-reference#crosssessioninbound) set to `refuse`. A `claude -p` session accepts messages from other local sessions by default. A message delivered during a running turn leaves no origin on the result, so the origin check alone cannot detect it. The `--settings` value overrides user settings, and project settings can only be stricter. Managed settings take precedence, and the origin check remains for that case. The setting exists in the installed version 2.1.346. Versions before 2.1.224 have no such messages.
- Keep the check for an oversized record that may be a result. Its content is unknown wherever it appears.
- Sum `usage`, `num_turns` and `duration_ms`, which cover one turn. Take `total_cost_usd` from the last result because it is a running total, and keep the earlier value when a crash reports zero. In the observed run the token sums equal the cumulative `modelUsage`. A counter missing from one result makes the total unknown, not too low.
- Clear a rejected rate limit event after a successful result with at least one turn, because that turn has recovered. An empty result for a batched notification proves nothing and keeps the event.

## Risks / Trade-offs

A follow-up turn can withdraw correct findings. A follow-up turn that ends without structured output fails the run. In the observed run Claude Code itself prompted the follow-up turn to call the StructuredOutput tool, so this should be rare. The transcript keeps every result, and the log reports how many there were. `usage` still excludes subagents, as it does for single results. Work that Claude Code stops at its wait cap may be missing from the last cost.

Headless Antigravity still rejects any event after its result. Codex takes its result from a file and reads cumulative usage. ACP roles accept one submission per attempt. No evidence shows that these need the same change.
