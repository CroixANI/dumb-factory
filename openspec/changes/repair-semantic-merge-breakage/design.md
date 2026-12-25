# Design

## Context

The host starts a non-committing merge, the coder edits the worktree and the host validates, stages and commits. Conflict repair always uses a headless coder. Claude runs with edit permissions, Codex with a workspace-write sandbox and Antigravity with its sandbox. Each allows writes in the whole worktree, so the host check before staging is the only per-file limit.

## Goals / Non-Goals

Repair a semantic break that accompanies a textual conflict, and name the cause of a stop. A merge without any textual conflict stays outside this change, as do retries after a rejected edit, a persistent repair budget and recovery of a conflicting Draft after a restart.

## Decisions

- Accept content edits to files whose blobs differ between the previous head and the pinned base. A semantic break comes from combining these two versions, so the declaration or its caller is in this set. The alternatives were files changed by both sides, which misses a renamed function with a new caller in another file, and any tracked file, which lets unrelated edits into the merge.
- Require an accepted file outside the conflict to be a regular file in the recorded index. It must keep its path, mode and index flags. The host compares the staged index with the recorded one and permits only a new blob for these files.
- Keep the remaining checks: registration, origin, branch, HEAD, MERGE_HEAD, index, untracked files, protected paths, parents, tree, conflict markers and OpenSpec completions.
- Log the adjusted files that were outside the conflict.
- Return typed Git errors for unsupported conflicts and rejected edits. A local change found before the coder starts keeps the outside-change reason. A state change found later has a neutral reason because the host cannot tell who made it.
- Leave the new reasons in the default `handoff` class. The outside-change reason was already a handoff, so resume never retries these stops. Stored records keep their text and class. Unsupported conflicts move from `technical` to `handoff` because a retry gives the same result.

## Risks / Trade-offs

The coder can now change code that Git merged cleanly, including code from the other PR. The resolution of a conflicted file already carries this risk. Configured review of the new head, CI and the human merge remain the safeguards. A repair that needs a new file or a file neither side changed still stops for a person.
