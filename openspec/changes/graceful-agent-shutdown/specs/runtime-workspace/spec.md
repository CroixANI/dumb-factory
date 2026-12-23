## MODIFIED Requirements

### Requirement: Automatic worktree cleanup
Except for retained coder edits and unresolved recovery workspaces, the system SHALL remove an issue's git worktree whenever processing for that issue finishes, fails, times out, or is canceled.

#### Scenario: Cleanup after PR merge or close
- **WHEN** waiting for an issue's PR completes with `merged` or `closed` and no retained work
- **THEN** the system forcefully removes `<runtimeDir>/worktrees/issue-<N>` via `git worktree remove --force` (and prunes metadata if needed) before releasing the slot

#### Scenario: Cleanup after coder failure, timeout, or cancellation
- **WHEN** the coder fails, times out or is canceled with no retained edits or pending recovery
- **THEN** the system removes `<runtimeDir>/worktrees/issue-<N>` automatically while preserving the per-run transcript log file in `log_dir`

#### Scenario: Unresolved results survive cleanup
- **WHEN** an issue or archive workspace contains unresolved work or its preservation cannot be confirmed
- **THEN** slot cleanup, runtime removal and later reuse leave that workspace intact until recovery is confirmed
- **AND** startup records unclassified checkouts before pruning Git metadata, and clearing writer quarantine or requeueing work does not authorize workspace deletion
