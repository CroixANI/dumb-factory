# Spec Delta

## ADDED Requirements

### Requirement: Persistent per-slot worktree mode with cache preservation
The system SHALL support `worktree_mode` (`"persistent"` or `"ephemeral"`, defaulting to `"persistent"`) and optional `worktree_keep_paths` (`[]string`) in `config.json`, allowing ordinary issue delivery to reuse the worktree of its scheduler-assigned slot across issues and process restarts.

#### Scenario: Persistent slot worktree reused cleanly across tasks
- **WHEN** `worktree_mode` is `"persistent"` (or omitted) and slot `1` finishes issue `#10` and later claims issue `#11`
- **THEN** `dumb-factory` verifies that `<UserCacheDir>/dumb-factory/<owner>/<repo>/slots/slot-1/` is a managed slot worktree of the current clone, aborts leftover rebase, merge or cherry-pick state, checks out and hard-resets to the resolved base SHA in detached mode, runs `git clean -fdx` (excluding paths listed in `worktree_keep_paths`), and retains the directory after issue `#11` completes

#### Scenario: Preserving configured cache directories during reset
- **WHEN** `worktree_keep_paths` contains `["node_modules"]` and a previous task left both `node_modules/pkg` and an untracked file `tmp.txt`
- **THEN** preparing the persistent slot worktree removes `tmp.txt` while keeping `node_modules/pkg` intact

#### Scenario: Independent repositories reuse slot numbers
- **WHEN** two factories for different repositories both use slot 1
- **THEN** they operate on separate persistent directories under their respective repository locks and neither can reset the other’s worktree
- **AND** a duplicate invocation for either repository exits before modifying any slot or telemetry file

#### Scenario: Existing branch and archive worktree lifecycles
- **WHEN** delivery prepares a standalone conflict repair, an explicit PR review resume or a Milestone archive checkout
- **THEN** it uses the corresponding `repair-pr-<PR>`, `resume-pr-<PR>` or `archive-milestone-<M>` under `<runtimeDir>/worktrees/`, independent of the configured issue worktree mode
- **AND** verified resume checkouts retain their branch-worktree release and preservation behavior

## MODIFIED Requirements

### Requirement: Isolated git worktree per active issue
The system SHALL prepare an isolated, clean, detached `git worktree` at a pinned base commit for each ordinary issue implementation and pass that worktree path as the coder's working directory. With the repository lock held, the worktree manager refreshes and verifies `origin/main` and uses the resulting commit, falling back to local `HEAD` only after a failed fetch with no local `origin/main`.

#### Scenario: Preparing a worktree for an issue
- **WHEN** a worker slot in ephemeral mode claims issue `#N`
- **THEN** the system creates a fresh detached worktree at the resolved base SHA under `<runtimeDir>/worktrees/issue-<N>`

#### Scenario: Startup prune of stale worktree metadata
- **WHEN** `dumb-factory` starts
- **THEN** it runs `git worktree prune` on the target repository to clear stale administrative metadata left by previously crashed processes

### Requirement: Automatic worktree cleanup
Except for retained edits and unresolved recovery workspaces, the system SHALL release the slot and remove ephemeral issue worktrees whenever processing for that issue finishes, fails, times out, or is canceled.

#### Scenario: Cleanup after PR merge or close
- **WHEN** in ephemeral mode with no retained or unresolved work, waiting for an issue's PR completes with `merged` or `closed`
- **THEN** the system forcefully removes `<runtimeDir>/worktrees/issue-<N>` via `git worktree remove --force` (and prunes metadata if needed) before releasing the slot

#### Scenario: Cleanup after coder failure, timeout, or cancellation
- **WHEN** in ephemeral mode with no retained or unresolved work, the coder subprocess fails, returns `status=failed`, times out, or is canceled by shutdown signal
- **THEN** the system removes `<runtimeDir>/worktrees/issue-<N>` automatically while preserving the per-run transcript log file in `log_dir`

#### Scenario: Persistent cleanup preserves telemetry
- **WHEN** a persistent task finishes, fails or is canceled
- **THEN** the factory releases the slot, retains its worktree for cleaning before reuse and preserves the run history outside the worktree

#### Scenario: Shutdown recovery takes precedence over reuse
- **WHEN** a slot has pending recovery data or ownership of leftover work cannot be established after restart
- **THEN** the factory refuses reuse before reset, clean, removal or recreation and reports the protected path

#### Scenario: Unresolved results survive cleanup
- **WHEN** an issue or archive workspace contains unresolved work or its preservation cannot be confirmed
- **THEN** slot cleanup, runtime removal and later reuse leave that workspace intact until recovery is confirmed
- **AND** startup records unclassified checkouts before pruning Git metadata, and clearing writer quarantine or requeueing work does not authorize workspace deletion
