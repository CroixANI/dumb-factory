## MODIFIED Requirements

### Requirement: Graceful shutdown across active workers
On the first `SIGINT` or `SIGTERM` the system SHALL stop admitting work and agent turns in continuous, single-batch and foreground resume runs. It SHALL let admitted agent turns finish within their normal time limits and deliver their results before exiting. A second signal SHALL cancel the remaining turns. The system SHALL preserve retained edits in both cases.

#### Scenario: Signal during parallel execution
- **WHEN** the first signal arrives while a coder and a reviewer are running and a third slot waits for a merge or quota
- **THEN** the wait ends promptly and both turns can finish in either order
- **AND** no new issue, resume request, repair, retry, idle action or archive starts

#### Scenario: Turn admission races with the signal
- **WHEN** the signal is handled before a headless run or an ACP prompt is admitted
- **THEN** the turn does not start, no provider failure is recorded and no review or repair attempt is spent
- **AND** a turn admitted before the signal keeps its session and output until it finishes

#### Scenario: Implementation finishes during shutdown
- **WHEN** a coder finishes successfully after the first signal and its branch passes the usual publication checks
- **THEN** the system publishes the pull request before it exits, as a Draft when a reviewer is configured, and starts no review
- **AND** the open pull request claims the issue after a restart

#### Scenario: Review finishes during shutdown
- **WHEN** a reviewer finishes after the first signal and the head is unchanged
- **THEN** the system posts the review comment and starts no fix
- **AND** an approved pull request without conflicts is also marked Ready

#### Scenario: Fix or repair finishes during shutdown
- **WHEN** a review fix, conflict repair or CI repair finishes after the first signal
- **THEN** the system validates and pushes the commit and starts no further review or repair

#### Scenario: Archive finishes during shutdown
- **WHEN** an archive turn finishes after the first signal
- **THEN** the system publishes the archive pull request without waiting for its merge, and the next start monitors that pull request instead of creating another

#### Scenario: Result cannot be delivered
- **WHEN** a turn fails, publication is refused or a conflict with `main` needs another turn
- **THEN** the system keeps uncommitted edits in the worktree and commits on their local branch, and logs where they are

#### Scenario: Interrupt from a terminal
- **WHEN** the operator presses Ctrl+C in the terminal that runs the factory
- **THEN** the factory receives the interrupt and running agents do not

#### Scenario: Second signal
- **WHEN** a second signal arrives while turns are running
- **THEN** the system terminates the agents with their process group or job, attempts bounded cleanup, reports the interrupted work and exits with code 1

#### Scenario: Clean drain
- **WHEN** all admitted turns finish after the first signal without an operational failure
- **THEN** the factory exits with code 0, whether or not delivered work still needs a review

### Requirement: Bounded host commands and cancellation
Host git and gh operations SHALL have finite deadlines and honor cancellation. The first signal SHALL cancel scheduling operations and let the operations of an admitted turn and its delivery finish. The second SHALL cancel both. Cleanup SHALL have an independent finite deadline.

#### Scenario: Cancellation during discovery or polling
- **WHEN** shutdown occurs during discovery, polling or a scheduling wait
- **THEN** the host cancels that operation, dispatches no further work, drains workers and attempts cleanup before exit

#### Scenario: Forced cancellation during delivery
- **WHEN** a second signal arrives during a push or a GitHub write
- **THEN** the host cancels the command, keeps any saved intent for a later readback and never repeats the write

### Requirement: Single-batch `--once` mode with multiple slots
The system SHALL dispatch at most one batch of up to `slots` issues, drain all workers, perform enabled idle reconciliation once after successful discovery unless shutdown has begun, and report the aggregate outcome without retrying the batch.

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

#### Scenario: Shutdown during a single batch
- **WHEN** the first signal arrives during discovery or an active batch
- **THEN** the system skips idle actions and prints the final aggregate after cleanup, with work stopped by the shutdown counted separately from successes and failures
- **AND** canceled discovery is not a failure, while a failure before the signal or a second signal exits with code 1
