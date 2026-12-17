# Spec Delta

## ADDED Requirements

### Requirement: Bounded host commands and cancellation
Host git and gh operations SHALL have finite deadlines and honor cancellation. Cleanup SHALL have an independent finite deadline.

#### Scenario: Cancellation during discovery or polling
- **WHEN** shutdown occurs during a GitHub query or a worker is waiting on a stalled command
- **THEN** the host cancels pending operations, dispatches no further work, drains workers and attempts cleanup before exit

## MODIFIED Requirements

### Requirement: Single-batch `--once` mode with multiple slots
The system SHALL dispatch at most one batch of up to `slots` issues, drain all workers, perform enabled idle reconciliation once after successful discovery and report the aggregate outcome without retrying the batch.

#### Scenario: Batch execution under `--once`
- **WHEN** three eligible issues exist with two slots
- **THEN** at most two run concurrently and both finish and clean up before idle reconciliation and exit

#### Scenario: No workable issues under `--once`
- **WHEN** discovery succeeds with zero workable issues
- **THEN** the host reports no work, completes enabled idle actions and only then logs exit without sleeping for another scheduling poll

#### Scenario: Successful batch or handoff
- **WHEN** the batch is empty, merges successfully or reaches the review round limit with a normal human handoff and no operational failure
- **THEN** the process exits with code 0

#### Scenario: Failed batch
- **WHEN** discovery, a worker or idle reconciliation fails, including a technical failure escalated to a human or a PR closed without merge
- **THEN** the process exits with code 1 even if other workers succeeded, skips idle on failed discovery and never promises a retry

#### Scenario: Invalid slot argument
- **WHEN** an invalid slot count is supplied on the command line
- **THEN** the process exits with code 2 before dispatch
