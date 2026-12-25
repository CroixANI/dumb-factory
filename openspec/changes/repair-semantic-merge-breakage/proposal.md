# Proposal

## Why

Two slots can finish overlapping tasks in parallel. When one PR merges, the other can conflict with main. Git may also merge a further file cleanly and still leave code that does not compile. The coder could fix that file, but the host accepted edits only to conflicted files. It refused the finished repair of PR #445 and reported that the branch or PR had changed outside dumb-factory, which was false.

## What Changes

- Accept content edits to existing regular files that differ between the previous head and the pinned base, in addition to the conflicted files.
- Keep refusing other files, additions, deletions, mode changes and protected paths outside the conflicted files.
- Refuse to restore a cleanly merged file to an earlier version, and list adjusted files in the merge commit message.
- Report rejected edits, a local checkout that was not ready, a changed local merge state, a failed verification, an unsupported conflict, diverged branches and an unknown issue with their own escalation reasons.
- Tell the coder the same limits in the conflict and resume prompts.

## Capabilities

### New Capabilities

None.

### Modified Capabilities

- `multi-harness-coder` widens the accepted edits of a conflict merge.
- `issue-claim-tracking` requires conflict escalations to name the actual cause.

## Impact

Conflict repair in `internal/git` and `internal/delivery`, its prompts and documentation change. Provider permissions, the repair budget, publication guards and stored record formats stay unchanged.
