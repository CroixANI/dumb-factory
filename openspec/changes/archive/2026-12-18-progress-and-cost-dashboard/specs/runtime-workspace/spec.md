# Spec Delta

## MODIFIED Requirements

### Requirement: Per-process cross-platform runtime directory
The system SHALL create a dedicated runtime directory for each admitted `dumb-factory` process under the OS-native user cache directory, namespaced by repository and unique process run identifier, without requiring a directory path field in `config.json`.

#### Scenario: Runtime directory layout on startup
- **WHEN** `dumb-factory` starts for repository `owner/repo` with process ID `<PID>`
- **THEN** it creates a runtime root at `<UserCacheDir>/dumb-factory/<owner>-<repo>/<YYYYMMDD-HHMMSS>-pid-<PID>/` (falling back to the OS temp directory only if the user cache directory cannot be resolved) with a `worktrees/` subdirectory and owner-only (`0700`) permissions

#### Scenario: Concurrent processes on different repositories
- **WHEN** two `dumb-factory` processes run simultaneously against different repositories
- **THEN** each process receives a distinct runtime directory path and neither process reads, modifies, or deletes the other's runtime directory

#### Scenario: Runtime directory removal on clean exit
- **WHEN** a `dumb-factory` process exits cleanly after all active workers stop
- **THEN** it removes its own `<YYYYMMDD-HHMMSS>-pid-<PID>/` runtime directory while leaving sibling run directories for other processes untouched

## ADDED Requirements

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
