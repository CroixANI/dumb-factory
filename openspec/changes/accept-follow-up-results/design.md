# Design

## Context

Implementation, review, fixes, conflict repair and archive share one Claude decoder. Claude Code documents that background work [can add a further result](https://code.claude.com/docs/en/agent-sdk/cost-tracking#understand-token-usage) in single message mode, and that a run [waits for background work](https://code.claude.com/docs/en/headless#background-tasks-at-exit) and takes one more turn with its outcome. Such a result carries an [`origin`](https://code.claude.com/docs/en/agent-sdk/typescript#sdkresultmessage), usually `task-notification`. When several completions share one turn, all but the last produce empty results.

## Goals / Non-Goals

Accept documented follow-up turns without accepting an ambiguous stream. Retrying a failed review, keeping coder work after an invalid output and limiting background work stay outside this change.

## Decisions

- The last result decides, also when results disagree. A follow-up turn sees the whole session, including the earlier answer and the background outcome, so it replaces that answer. This holds for `approve` followed by `request_changes` and for the reverse. Taking the strictest verdict was rejected because it would act on a provisional answer, such as findings about a test that was still running, and it has no equivalent for coder results. An approval with blocking findings still fails validation.
- Never fall back to an earlier result. After several results the last one must carry `structured_output`. The fallback that reads JSON from the result text remains for single results only, because a follow-up may quote the earlier answer.
- Treat an `init` event, a main-loop assistant message, an oversized assistant record or an unreadable JSON record after a result as an unfinished turn until a new result arrives. This prevents a truncated or lost result from restoring an earlier approval. Subagent messages and task events do not start a main turn.
- Keep the contradiction check for successful results without an origin, with a `human` origin or from another session. The factory sends one prompt, so nothing explains them. Other origins are accepted instead of being listed, since Claude Code may start a follow-up turn for a subagent report or an automatic continuation. A last result that is an error skips this check, because it fails anyway and may carry a quota limit.
- Keep the check for an oversized record that may be a result. Its content is unknown wherever it appears.
- Sum `usage`, `num_turns` and `duration_ms`, which cover one turn. Take `total_cost_usd` from the last result because it is a running total, and keep the earlier value when a crash reports zero. In the observed run the token sums equal the cumulative `modelUsage`. A counter missing from one result makes the total unknown, not too low.
- Clear a rejected rate limit event after a successful result. The turn it belonged to has recovered.

## Risks / Trade-offs

A follow-up turn can withdraw correct findings. The transcript keeps every result, and the log reports how many there were. `usage` still excludes subagents, as it does for single results. Work that Claude Code stops at its wait cap may be missing from the last cost.

Headless Antigravity still rejects any event after its result. Codex takes its result from a file and reads cumulative usage. ACP roles accept one submission per attempt. No evidence shows that these need the same change.
