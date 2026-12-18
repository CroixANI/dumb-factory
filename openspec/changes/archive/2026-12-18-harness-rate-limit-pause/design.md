# Design

## Context

The scheduler in main.go backs off per issue. A failed subprocess can cause the issue worktree to be removed, or the review loop to escalate. The observed Claude response had is_error=true and a success subtype. Both workers kept trying until the quota reset.

## Goals / Non-Goals

Preserve in-process progress, suppress redundant calls and resume automatically. No provider switching, additional credentials, new dependencies, durable session recovery or browser implementation in this change.

## Decisions

1. Normalize quota errors in internal/runner before generic exit or parse errors. Prefer machine-readable quota and reset fields when present. Match only anchored, provider-specific diagnostics from confirmed failures. Require captured or documented fixtures before enabling formats for agy or Codex. Never search arbitrary model text. Keep raw errors local.
2. Parse absolute deadlines and relative retry durations first. For the Claude time-only message use the named zone, account for midnight, noon and DST, and choose the next credible occurrence. Treat invalid zones, ambiguous local times, stale timestamps and implausible dates as unknown. Use stdlib time/tzdata for portable zone lookup. Reject accidental day-long delays at the reset minute.
3. Share one in-memory coordinator keyed by canonical provider across implementation, review, fix and archive calls. Protect state with a mutex and wake waiters on changes. Use injectable clocks and cancellable timers. Never hold the lock during waits or subprocess execution. Track a generation so stale results cannot lift a newer pause. At expiry admit one waiting call. A canceled probe releases its reservation. Non-quota failures follow the ordinary error path without stranding waiters.
4. Pause outside the subprocess timeout. Recheck availability before dispatch and at invocation. Keep independent GitHub polling active for existing PRs. When no useful work is possible, select on cancellation, completion, state changes or the next deadline. Keep the existing worktree alive in the worker and retry with a continuation instruction to inspect status and existing commits before editing. Verify ownership and issue state again. Never reset partial edits or blindly repeat host writes. Stop safely if the published head changed.
5. Under --once preserve single-batch semantics. Do not retry or wait for reset. Report failure and skip further calls to the exhausted provider. Ordinary shutdown and cleanup still apply.
6. Emit transition events with UTC timestamps, provider, role, reason category, next attempt and known reset time where available. Send the same sanitized transitions to the 0.0.6 telemetry writer through an optional observer. Emit once per provider transition, outside the coordinator lock. Only the coordinator controls retries. A lost notification cannot release a waiter. The dashboard owns timestamps, countdown and recovery display.
7. For conflict repair before publication, during review, during merge waiting or on idle reconciliation, retain the worktree and any merge in progress. Recheck the issue or milestone, branch, expected local state, current base and any published PR head before continuing. Preserve the repair budget across quota retries. Stop on a terminal PR and escalate unsafe divergence. Recompute the merge check when main advances before publishing. Never repeat a completed push, comment or Draft transition.
8. Keep quota failure sticky for the entire `--once` batch, including idle reconciliation. Skip subsequent calls to that provider and drain independent work. Report the known reset and return exit code 1. The dashboard integration owns final summary ordering.

## Risks / Trade-offs

Retaining worktrees occupies slots and disk during sleep. Pauses are process-local and restart loses the timer. A shared provider key conservatively pauses models that may have separate quotas. Prefer an occasional bounded probe over guessing when a provider response is ambiguous.
