# Spec Delta

## ADDED Requirements

### Requirement: Named detached worktrees for non-issue workflows
The system SHALL support preparing and cleaning up named detached git worktrees under `<runtimeDir>/worktrees/<name>` using the same mutex-serialized git metadata safety as per-issue worktrees.

#### Scenario: Preparing and cleaning up a named worktree
- **WHEN** an orchestrator workflow requests a named worktree such as `archive-milestone-2`
- **THEN** the system sanitizes the name into a safe single path segment, fetches `origin/main` (falling back to local `HEAD` only if `origin/main` does not exist), creates a detached worktree at `<runtimeDir>/worktrees/archive-milestone-2`, and removes it cleanly via `CleanupNamed` regardless of outcome
