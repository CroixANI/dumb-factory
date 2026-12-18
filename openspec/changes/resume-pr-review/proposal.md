# Proposal

## Why

PR #116 illustrates a stalled handoff. The reviewer requested changes in round 1 of 3. Claude ran out of quota during the fix, the worker released its slot and removed the worktree, and the open Draft kept issue #97 claimed. Restoring quota alone cannot revive that worker. The operator needs a way to continue the existing PR without losing review history.

## What Changes

- Add `dumb-factory resume --pr 116` for one interrupted, factory-owned Draft in the current repository. Require explicit operator intent for each recovery.
- Ask the running scheduler for a slot, or run only this recovery under the repository lock when the factory is stopped.
- Validate the branch and commit, recover the last actionable review across restarts, and continue the interrupted step with the original round budget. Support existing Drafts with verifiable legacy review comments.
- Preserve human holds, prevent duplicate work and comments, and keep merges manual. Leave the release unassigned.

## Capabilities

### New Capabilities
- `pr-review-resume` — explicit recovery of an interrupted review, including local dispatch, history validation and safe continuation.

### Modified Capabilities

None. Ordinary issue discovery, automatic conflict repair and the bounded review loop retain their existing defaults.

## Impact

CLI dispatch, scheduler admission, repository state, GitHub comment and label reads, branch preparation and review publication. Reuse the repository lock and quota coordination planned for 0.0.6. No new dependencies, global configuration or network listener.
