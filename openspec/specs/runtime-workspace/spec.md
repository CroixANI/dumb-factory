# runtime-workspace Specification

## Purpose

Defines how `dumb-factory` allocates cross-platform per-process runtime directories under the user cache directory and manages isolated git worktrees for concurrent issue execution without mutating the repository's primary working tree.

## Requirements

### Requirement: Per-process cross-platform runtime directory
The system SHALL create a dedicated runtime directory for each running `dumb-factory` process under the OS-native user cache directory, namespaced by repository and unique process run identifier, without requiring a directory path field in `config.json`.

#### Scenario: Runtime directory layout on startup
- **WHEN** `dumb-factory` starts for repository `owner/repo` with process ID `<PID>`
- **THEN** it creates a runtime root at `<UserCacheDir>/dumb-factory/<owner>-<repo>/<YYYYMMDD-HHMMSS>-pid-<PID>/` (falling back to the OS temp directory only if the user cache directory cannot be resolved) with a `worktrees/` subdirectory and owner-only (`0700`) permissions

#### Scenario: Concurrent processes on different repositories
- **WHEN** two `dumb-factory` processes run simultaneously against different repositories (or in separate invocations for the same repository)
- **THEN** each process receives a distinct runtime directory path and neither process reads, modifies, or deletes the other's runtime directory

#### Scenario: Runtime directory removal on clean exit
- **WHEN** a `dumb-factory` process exits cleanly after all active workers stop
- **THEN** it removes its own `<YYYYMMDD-HHMMSS>-pid-<PID>/` runtime directory while leaving sibling run directories for other processes untouched

### Requirement: Isolated git worktree per active issue
The system SHALL prepare a fresh detached `git worktree` rooted at the latest `origin/main` for each active issue and pass that worktree path as the coder's working directory instead of the repository's primary checkout.

#### Scenario: Preparing a worktree for an issue
- **WHEN** a worker slot claims issue `#N`
- **THEN** the system fetches `origin/main` (or falls back to local `HEAD` only if `origin/main` does not exist) and creates a detached worktree at `<runtimeDir>/worktrees/issue-<N>` so multiple worktrees can run concurrently without conflicting over the `main` branch

#### Scenario: Startup prune of stale worktree metadata
- **WHEN** `dumb-factory` starts
- **THEN** it runs `git worktree prune` on the target repository to clear stale administrative metadata left by previously crashed processes

### Requirement: Automatic worktree cleanup
The system SHALL remove an issue's git worktree whenever processing for that issue finishes, fails, times out, or is canceled.

#### Scenario: Cleanup after PR merge or close
- **WHEN** waiting for an issue's PR completes with `merged` or `closed`
- **THEN** the system forcefully removes `<runtimeDir>/worktrees/issue-<N>` via `git worktree remove --force` (and prunes metadata if needed) before releasing the slot

#### Scenario: Cleanup after coder failure, timeout, or cancellation
- **WHEN** the coder subprocess fails, returns `status=failed`, times out, or is canceled by shutdown signal
- **THEN** the system removes `<runtimeDir>/worktrees/issue-<N>` automatically while preserving the per-run transcript log file in `log_dir`

### Requirement: Named detached worktrees for non-issue workflows
The system SHALL support preparing and cleaning up named detached git worktrees under `<runtimeDir>/worktrees/<name>` using the same mutex-serialized git metadata safety as per-issue worktrees.

#### Scenario: Preparing and cleaning up a named worktree
- **WHEN** an orchestrator workflow requests a named worktree such as `archive-milestone-2`
- **THEN** the system sanitizes the name into a safe single path segment, fetches `origin/main` (falling back to local `HEAD` only if `origin/main` does not exist), creates a detached worktree at `<runtimeDir>/worktrees/archive-milestone-2`, and removes it cleanly via `CleanupNamed` regardless of outcome
