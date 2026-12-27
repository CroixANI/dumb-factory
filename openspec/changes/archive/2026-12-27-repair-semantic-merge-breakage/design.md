# Design

## Context

The host starts a non-committing merge, the coder edits the worktree and the host validates, stages and commits. Conflict repair always uses a headless coder. Claude runs with edit permissions, Codex with a workspace-write sandbox and Antigravity with its sandbox. Each allows writes in the whole worktree, so the host check before staging is the only per-file limit.

## Goals / Non-Goals

Repair a semantic break that accompanies a textual conflict, and name the cause of a stop. A merge without any textual conflict stays outside this change, as do retries after a rejected edit, a persistent repair budget and recovery of a conflicting Draft after a restart.

## Decisions

- Accept content edits to files whose blobs differ between the previous head and the pinned base. A semantic break comes from combining these two versions, so the declaration or its caller is in this set. The alternatives were files changed by both sides, which misses a renamed function with a new caller in another file, and any tracked file, which lets unrelated edits into the merge.
- Require an accepted file outside the conflict to be a regular file in the recorded index. It must keep its path, mode and index flags. The host compares the staged index with the recorded one and permits only a new blob for these files.
- Keep the remaining checks: registration, origin, branch, HEAD, MERGE_HEAD, index, untracked files, protected paths, parents, tree, conflict markers and OpenSpec completions.
- Reject an accepted file whose staged blob equals its version at the previous head, the pinned base or any merge base. Restoring one of these drops a whole side's change to the file. A reverted change of our own also disappears from the diff against main, so re-review cannot see it. Unmodified files are not checked. The rule also refuses the rare correct fix that equals an earlier version, such as removing a helper that both sides added. That case goes to a person.
- List the adjusted files in the merge commit message and the log, and include merge commit messages in the prepared Antigravity review context. A commit message travels with the push and also works before a PR exists. A comment would be a separate GitHub write that can fail on its own.
- Return typed Git errors for unsupported conflicts and rejected edits. Unexpected files or a local change found before the coder starts have their own reason, for example a build artifact that main no longer ignores. A state change found later, including after a quota pause, has a neutral reason because the host cannot tell who made it.
- Leave the new reasons in the default `handoff` class. The outside-change reason was already a handoff, so resume never retries these stops. Stored records keep their text and class. Unsupported conflicts move from `technical` to `handoff` because a retry gives the same result.

## Risks / Trade-offs

The coder can now change code that Git merged cleanly, including code from the other PR. The resolution of a conflicted file already carries this risk. Restored versions are refused, but a partial revert is not detected. The list of adjusted files, configured review of the new head, CI and the human merge remain the safeguards. A squash merge can drop the list, so it serves the open PR. A repair that needs a new file or a file neither side changed still stops for a person.
