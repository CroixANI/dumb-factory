# Spec Delta

## MODIFIED Requirements

### Requirement: Isolated git worktree per active issue
The system SHALL prepare a fresh detached Git worktree for each new issue run and pass its absolute path as the coder's working directory. Worktree identity MUST distinguish retries and concurrent repositories even when issue numbers match.

#### Scenario: Preparing a worktree for an issue
- **WHEN** a worker claims issue N
- **THEN** it fetches origin/main, preserving the existing local HEAD fallback only when origin/main is absent, and allocates an exclusive `<runtimeDir>/worktrees/df-<N>-<run-id>` path

#### Scenario: Startup prune of stale worktree metadata
- **WHEN** the factory starts
- **THEN** it prunes stale Git worktree metadata without deleting live sibling worktrees

#### Scenario: Equal issue numbers in different repositories
- **WHEN** two repositories run issue 1 concurrently or a finished issue is retried
- **THEN** worktree paths, invocation identities, temporary config paths and result locations do not collide

### Requirement: Automatic worktree cleanup
The system SHALL clean invocation artifacts on every exit and remove the owned disposable issue worktree on terminal completion. Shared telemetry and transcripts SHALL remain outside that worktree.

#### Scenario: Cleanup after PR merge or close
- **WHEN** waiting for the issue PR finishes with merge or closure
- **THEN** the host runs `git worktree remove --force` for the allocated path and prunes stale metadata before releasing the slot

#### Scenario: Cleanup after coder failure, timeout, or cancellation
- **WHEN** a terminal failure, timeout or cancellation ends the issue
- **THEN** the host attempts bounded cleanup independently of the canceled context, including owned temporary configuration outside the worktree, and reports cleanup failures

#### Scenario: Reusing a worktree for another invocation
- **WHEN** a coder finishes or pauses for quota recovery
- **THEN** the host cleans the invocation configuration and result before checkout verification, review or a new attempt
- **AND** retained edits and the issue worktree survive nonterminal waits, while the next invocation receives a new identity
