# Spec Delta

## MODIFIED Requirements

### Requirement: Isolated failure handling and cooldown
The system SHALL isolate failures per slot so an error on one issue does not interrupt other active slots and does not cause immediate tight retries on the failing issue.

#### Scenario: One slot fails while another succeeds
- **WHEN** slot `1` has a non-quota failure on issue `#10` while slot `2` is executing issue `#11`
- **THEN** slot `1` cleans up `#10`'s worktree, places `#10` on cooldown for `poll_interval`, and becomes available for other eligible issues without interrupting slot `2`

#### Scenario: Coder pauses mid-task
- **WHEN** a provider reports quota exhaustion during implementation in continuous mode
- **THEN** the worker keeps its slot, issue claim, branch and worktree including uncommitted changes until it can resume safely, without repeating setup or dispatching new work for the paused provider

#### Scenario: Single batch encounters a quota limit
- **WHEN** a worker encounters a quota limit under `--once`
- **THEN** report the reset if known, drain the batch, apply normal cleanup and exit with an operational failure without waiting for quota recovery
