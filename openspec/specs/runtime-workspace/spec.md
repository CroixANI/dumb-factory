# runtime-workspace Specification

## Purpose

Defines how `dumb-factory` allocates cross-platform per-process runtime directories under the user cache directory and manages isolated git worktrees for concurrent issue execution without mutating the repository's primary working tree.

## Requirements

### Requirement: Per-process cross-platform runtime directory
The system SHALL create a dedicated runtime directory for each admitted `dumb-factory` process under the OS-native user cache directory, namespaced by repository and unique process run identifier, without requiring a directory path field in `config.json`.

#### Scenario: Runtime directory layout on startup
- **WHEN** `dumb-factory` starts for repository `owner/repo` with process ID `<PID>`
- **THEN** it creates a runtime root at `<UserCacheDir>/dumb-factory/<owner>-<repo>/<YYYYMMDD-HHMMSS>-pid-<PID>/` (falling back to the OS temp directory only if the user cache directory cannot be resolved) with a `worktrees/` subdirectory and owner-only (`0700`) permissions

#### Scenario: Concurrent processes on different repositories
- **WHEN** two `dumb-factory` processes run simultaneously against different repositories
- **THEN** each process receives a distinct runtime directory path and neither process reads, modifies, or deletes the other's runtime directory

#### Scenario: Runtime directory removal on clean exit
- **WHEN** a `dumb-factory` process exits cleanly after all active workers stop with no retained checkouts
- **THEN** it removes its own `<YYYYMMDD-HHMMSS>-pid-<PID>/` runtime directory while leaving sibling run directories for other processes untouched

### Requirement: Isolated git worktree per active issue
The system SHALL prepare a fresh detached `git worktree` rooted at the latest `origin/main` for each active issue and pass that worktree path as the coder's working directory instead of the repository's primary checkout.

#### Scenario: Preparing a worktree for an issue
- **WHEN** a worker slot claims issue `#N`
- **THEN** the system fetches `origin/main` (or falls back to local `HEAD` only if `origin/main` does not exist) and creates a detached worktree at `<runtimeDir>/worktrees/issue-<N>` so multiple worktrees can run concurrently without conflicting over the `main` branch

#### Scenario: Startup prune of stale worktree metadata
- **WHEN** `dumb-factory` starts
- **THEN** it runs `git worktree prune` on the target repository to clear stale administrative metadata left by previously crashed processes

### Requirement: Host-managed edit preservation
The system SHALL keep uncommitted host-managed edits for manual recovery across cleanup and shutdown. This exception takes precedence over automatic worktree removal and reuse.

#### Scenario: Recoverable coder edits
- **WHEN** cleanup cannot verify a clean registered checkout after a host commit attempt
- **THEN** the process retains the worktree and reports its path, including during shutdown

#### Scenario: Another attempt needs the same path
- **WHEN** a fresh attempt needs a registered issue or archive checkout containing retained edits
- **THEN** the host preserves the previous worktree under a unique recovery path and reports it before reusing the original location
- **AND** if the checkout identity is uncertain or preservation fails, the host stops without deleting the edits

### Requirement: Automatic worktree cleanup
Except for retained coder edits, the system SHALL remove an issue's git worktree whenever processing for that issue finishes, fails, times out, or is canceled.

#### Scenario: Cleanup after PR merge or close
- **WHEN** waiting for an issue's PR completes with `merged` or `closed`
- **THEN** the system forcefully removes `<runtimeDir>/worktrees/issue-<N>` via `git worktree remove --force` (and prunes metadata if needed) before releasing the slot

#### Scenario: Cleanup after coder failure, timeout, or cancellation
- **WHEN** the coder fails, times out or is canceled with no retained edits
- **THEN** the system removes `<runtimeDir>/worktrees/issue-<N>` automatically while preserving the per-run transcript log file in `log_dir`

### Requirement: Named detached worktrees for non-issue workflows
The system SHALL support preparing and cleaning up named detached git worktrees under `<runtimeDir>/worktrees/<name>` using the same mutex-serialized git metadata safety as per-issue worktrees.

#### Scenario: Preparing and cleaning up a named worktree
- **WHEN** an orchestrator workflow requests a named worktree such as `archive-milestone-2`
- **THEN** the system sanitizes the name into a safe single path segment, fetches `origin/main` (falling back to local `HEAD` only if `origin/main` does not exist), creates a detached worktree at `<runtimeDir>/worktrees/archive-milestone-2`, and removes it cleanly via `CleanupNamed` unless retained for manual recovery

### Requirement: One active factory per local repository identity
The system SHALL admit at most one factory for a case-insensitive GitHub `owner/repo` in the same local user state directory across clones, continuous mode and `--once`. Different repositories SHALL run concurrently with independent slots, state and dashboards.

#### Scenario: Two repositories and a duplicate
- **WHEN** factories for `a-b/c` and `a/b-c` run concurrently and another clone starts `--once` for `A-B/C`
- **THEN** both original factories continue independently, even with identical slot numbers
- **AND** the duplicate exits nonzero with a repository-specific diagnostic before issue discovery, worktree mutation or telemetry writes

#### Scenario: Concurrent startup and recovery
- **WHEN** two factories race to start for one repository
- **THEN** only one acquires ownership and the loser cannot release the winner's lock
- **AND** after the owner exits normally or dies abruptly a new invocation can acquire ownership without manual cleanup

### Requirement: Read-only status on duplicate launch
On repository lock contention the system SHALL report the repository and last available local status to stderr and exit with code `1` in both continuous and `--once` modes. It SHALL NOT contact GitHub, bind a UI port, start workers, modify files or take over the lock.

#### Scenario: Recent heartbeat
- **WHEN** another invocation holds the lock and the running snapshot for that repository is at most 30 seconds old
- **THEN** the CLI shows the snapshot age, recorded PID, uptime, occupied and total slots, per-slot activity and any enabled dashboard address without requiring a live HTTP server

#### Scenario: Stale heartbeat while the lock is held
- **WHEN** the last matching running snapshot is more than 30 seconds old
- **THEN** the CLI warns that the reported state may be stale and leaves the owner running

#### Scenario: No usable snapshot
- **WHEN** the lock is held but the snapshot is absent, unreadable, malformed, future-dated, stopped or for another repository
- **THEN** the CLI reports lock contention and unavailable status without displaying untrusted snapshot details

#### Scenario: Recent snapshot left by a crashed process
- **WHEN** startup acquires the lock despite a recent heartbeat from an earlier process
- **THEN** the factory starts normally and replaces the previous status

### Requirement: Private submission workspace
The host SHALL allocate fresh private MCP state outside the checkout for each submission attempt, independently of worktree lifetime.

#### Scenario: Repositories, slots and retries
- **WHEN** concurrent repositories process the same issue number or a slot retries a review in the same checkout
- **THEN** each attempt has unique configuration, identity and result paths and cannot consume another attempt's record

#### Scenario: Cleanup
- **WHEN** an invocation completes, pauses, fails or is cancelled
- **THEN** the host stops its children and performs bounded cleanup of only the owned temporary state, preserving sibling runs, telemetry, transcripts and the checkout lifecycle
- **AND** unsafe paths or failed cleanup block acceptance
