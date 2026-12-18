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
- **AND** skip later invocations of the exhausted provider in this batch, including idle reconciliation, even when other workers succeed

## ADDED Requirements

### Requirement: Final single-batch report
The CLI SHALL print the aggregate `--once` result as the last log line of a normally completed batch after all shutdown diagnostics.

#### Scenario: Cleanup after a failed batch
- **WHEN** a quota failure occurs and cleanup or telemetry shutdown emits diagnostics
- **THEN** the last line reports the batch counts, discovery and idle failure flags and exit code 1 matching the process result

#### Scenario: Successful or empty batch
- **WHEN** all dispatched work succeeds or no work is selected and idle reconciliation succeeds
- **THEN** the final summary follows runtime cleanup and reports exit code 0
