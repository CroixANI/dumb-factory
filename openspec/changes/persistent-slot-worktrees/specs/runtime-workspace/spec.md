# Spec Delta

## ADDED Requirements

### Requirement: Persistent per-slot worktree mode with cache preservation
The system SHALL support `worktree_mode` (`"persistent"` or `"ephemeral"`, defaulting to `"persistent"`) and optional `worktree_keep_paths` (`[]string`) in `config.json`, allowing slots to reuse persistent worktrees across issues and process restarts without cold-rebuilding preserved dependency caches.

#### Scenario: Persistent slot worktree reused cleanly across tasks
- **WHEN** `worktree_mode` is `"persistent"` (or omitted) and slot `1` finishes issue `#10` and later claims issue `#11`
- **THEN** `dumb-factory` reuses `<UserCacheDir>/dumb-factory/<owner>-<repo>/slots/slot-1/`, aborts any in-progress rebase/merge state, checks out detached `origin/main`, runs `git reset --hard origin/main` and `git clean -fdx` (excluding paths listed in `worktree_keep_paths`), and runs issue `#11` in that clean worktree without deleting the directory on completion

#### Scenario: Preserving configured cache directories during reset
- **WHEN** `worktree_keep_paths` contains `["node_modules"]` and a previous task left both `node_modules/pkg` and an untracked file `tmp.txt`
- **THEN** preparing the persistent slot worktree removes `tmp.txt` while keeping `node_modules/pkg` intact

#### Scenario: Inter-process slot locking prevents collisions
- **WHEN** two `dumb-factory` processes run against the same repository in `"persistent"` mode
- **THEN** each process acquires an exclusive lock per slot directory and selects an unlocked slot directory (or fails cleanly if locked), preventing two processes from mutating the same persistent worktree concurrently

#### Scenario: Ephemeral mode preserves per-issue worktree creation and deletion
- **WHEN** `worktree_mode` is set to `"ephemeral"`
- **THEN** `dumb-factory` creates a fresh worktree under `<runtimeDir>/worktrees/issue-<N>` for each issue and removes it upon completion, failure, or shutdown
