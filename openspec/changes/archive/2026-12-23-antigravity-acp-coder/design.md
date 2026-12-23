# Design

## Context

The ACP reviewer has one read-only turn. The headless coder creates a process per invocation. Delivery owns the branch, review budget and recovery checkpoints. A retained coder process must never carry authority from one turn into the next.

## Goals / Non-Goals

Keep issue context across ordinary review fixes. Preserve independent review, existing headless configurations and the archive path. Exclude general session persistence, concurrent turns within a session and changes to slot scheduling.

## Decisions

1. Resolve transport per role. Introduce the coder adapter behind the existing delivery boundary before enabling configuration. Route archive jobs explicitly to the current headless path. Reject unsupported combinations before dispatch. Never downgrade a failed ACP issue turn to headless.
2. Share bounded framing and shutdown mechanics with review, keeping permission policies separate. Start the sandboxed CLI directly in a verified issue worktree. Check provider capabilities, edit mode, model and effort before prompting. Permit scoped file edits during the active turn only. Reject ambiguous paths, symlink escapes, Git metadata and arbitrary command permissions. The trusted harness and its sandbox remain responsible for native operations.
3. Give each turn a fresh submit_result endpoint tied to the current attempt. The host validates the edit result, successful completion and Git identity before committing through the existing host path. Revoke the endpoint and edit authority at turn end. Never let the model push, publish or mark Ready.
4. The delivery worker owns at most one live coder session. While reviewing, keep it quiescent and run the reviewer independently. Reuse only after confirming the same run, issue, checkout, branch, expected clean head and effective settings. Recheck the reviewed head and comment before a fix. Close before merge monitoring, worktree release or slot reuse.
5. On cancellation or quota interruption invalidate the turn, cancel with bounded shutdown and reap the process. Use existing provider gating. A new process may start a fresh turn only after durable checkpoint and Git readback prove it safe. Preserve uncertain work and stop for manual handling when proof fails. Never replay a completed commit or spend another review round for a transport retry.

## Risks / Trade-offs

A retained process consumes resources and may exit during review. A verified fresh session loses conversational context but can reconstruct the assignment from the issue and review evidence. Record sanitized attempt IDs, phase, continuation and usage when known. Keep raw frames, credentials and tool arguments out of shared telemetry. Use offline peers in CI. Qualify the installed CLI on disposable fixtures before recommending opt-in. Roll back by selecting headless for new work after resolving interrupted attempts.
