# Spec Delta

## ADDED Requirements

### Requirement: Persistent per-slot worktree mode with cache preservation
The system SHALL support `worktree_mode` (`"persistent"` or `"ephemeral"`, defaulting to `"persistent"`) and optional `worktree_keep_paths` (`[]string`) in `config.json`, allowing slots to reuse persistent worktrees across issues and process restarts without cold-rebuilding preserved dependency caches.

#### Scenario: Persistent slot worktree reused cleanly across tasks
- **WHEN** `worktree_mode` is `"persistent"` (or omitted) and slot `1` finishes issue `#10` and later claims issue `#11`
- **THEN** `dumb-factory` reuses `<UserCacheDir>/dumb-factory/<owner>/<repo>/slots/slot-1/`, aborts any in-progress rebase/merge state, checks out detached `origin/main`, runs `git reset --hard origin/main` and `git clean -fdx` (excluding paths listed in `worktree_keep_paths`), and runs issue `#11` in that clean worktree without deleting the directory on completion

#### Scenario: Preserving configured cache directories during reset
- **WHEN** `worktree_keep_paths` contains `["node_modules"]` and a previous task left both `node_modules/pkg` and an untracked file `tmp.txt`
- **THEN** preparing the persistent slot worktree removes `tmp.txt` while keeping `node_modules/pkg` intact

#### Scenario: Independent repositories reuse slot numbers
- **WHEN** two factories for different repositories both use slot 1
- **THEN** they operate on separate persistent directories under their respective repository locks and neither can reset the other’s worktree
- **AND** a duplicate invocation for either repository exits before modifying any slot or telemetry file

#### Scenario: Ephemeral mode preserves per-issue worktree creation and deletion
- **WHEN** `worktree_mode` is set to `"ephemeral"`
- **THEN** `dumb-factory` creates a fresh worktree under `<runtimeDir>/worktrees/issue-<N>` for each issue and removes it upon completion, failure, or shutdown

## MODIFIED Requirements

### Requirement: Isolated git worktree per active issue
The system SHALL prepare an isolated, clean, detached `git worktree` rooted at the latest `origin/main` for each active issue and pass that worktree path as the coder's working directory instead of the repository's primary checkout.

#### Scenario: Preparing a worktree for an issue
- **WHEN** a worker slot in ephemeral mode claims issue `#N`
- **THEN** the system fetches `origin/main` (or falls back to local `HEAD` only if `origin/main` does not exist) and creates a detached worktree at `<runtimeDir>/worktrees/issue-<N>` so multiple worktrees can run concurrently without conflicting over the `main` branch

#### Scenario: Startup prune of stale worktree metadata
- **WHEN** `dumb-factory` starts
- **THEN** it runs `git worktree prune` on the target repository to clear stale administrative metadata left by previously crashed processes

### Requirement: Automatic worktree cleanup
The system SHALL release the slot and remove ephemeral issue worktrees whenever processing for that issue finishes, fails, times out, or is canceled.

#### Scenario: Cleanup after PR merge or close
- **WHEN** in ephemeral mode, waiting for an issue's PR completes with `merged` or `closed`
- **THEN** the system forcefully removes `<runtimeDir>/worktrees/issue-<N>` via `git worktree remove --force` (and prunes metadata if needed) before releasing the slot

#### Scenario: Cleanup after coder failure, timeout, or cancellation
- **WHEN** in ephemeral mode, the coder subprocess fails, returns `status=failed`, times out, or is canceled by shutdown signal
- **THEN** the system removes `<runtimeDir>/worktrees/issue-<N>` automatically while preserving the per-run transcript log file in `log_dir`

#### Scenario: Persistent cleanup preserves telemetry
- **WHEN** a persistent task finishes, fails or is canceled
- **THEN** the factory releases the slot, retains its worktree for cleaning before reuse and preserves the run history outside the worktree
