# Spec Delta

## MODIFIED Requirements

### Requirement: Graceful shutdown across active workers
On the first SIGINT or SIGTERM the factory SHALL stop admitting work across continuous, single-batch and standalone resume runs. It SHALL wait without a deadline for all active agent turns and preserve their outcomes before releasing ownership. A second signal SHALL request forced cancellation.

#### Scenario: Signal during parallel execution
- **WHEN** a coder and a reviewer are running while another slot waits for merge or quota
- **THEN** the wait ends promptly, both turns can finish in either order regardless of elapsed time, and the factory reports outstanding slots until both results are handled
- **AND** no new issue, resume, watcher repair, retry, idle action or archive starts

#### Scenario: Admission races with shutdown
- **WHEN** shutdown wins admission before a CLI starts or an ACP prompt is accepted, including on an existing session
- **THEN** the factory skips that launch, releases reservations and records no provider failure
- **AND** a turn admitted first retains its output and submission channels until completion

#### Scenario: An agent returns during shutdown
- **WHEN** implementation, review, fix, conflict repair, CI repair, resume or archive returns a result
- **THEN** the factory validates it, records its outcome and preserves any pending edits, commits or verdict with the revision and next step before cleanup
- **AND** the factory starts no follow-up turn, push, PR creation, comment, Ready transition or release

#### Scenario: Recovery after a clean stop
- **WHEN** a pending result exists on restart
- **THEN** startup only restores claims and reports pending work without automatically continuing or publishing it
- **AND** review requires explicit resume with fresh repository, authorization, revision and remote effect checks, while other unpublished work requires manual handling
- **AND** stale or uncertain results remain available for manual recovery without publication

#### Scenario: Restart finds a checkout without a checkpoint
- **WHEN** a crash or failed write leaves an unclassified checkout in a managed location
- **THEN** before dispatch the owner quarantines it and reports a stable recovery ID reused across restarts, or fails startup without deleting work if it cannot persist the record
- **AND** for an unknown attempt the operator can confirm stopped writers and take custody using the ID and verified repository and checkout identity without inventing an attempt
- **AND** confirmation alone never authorizes publication or reuse

#### Scenario: Preservation fails
- **WHEN** the factory cannot persist a pending result
- **THEN** it retains the affected workspace and available evidence, reports the recovery path, drains other slots and exits unsuccessfully

#### Scenario: A turn stalls
- **WHEN** the operator sends a second signal while draining
- **THEN** the factory cancels remaining turns, attempts bounded cleanup, reports interruptions and exits unsuccessfully
- **AND** completed results still receive bounded independent preservation and unresolved checkouts remain protected

#### Scenario: An ordinary timeout races with the first signal
- **WHEN** a turn reaches its normal limit concurrently with shutdown
- **THEN** a timeout that wins remains final, while a drain that wins disables the turn timer without canceling the turn
- **AND** normal operation retains existing time limits

#### Scenario: Remote write already started
- **WHEN** a push or GitHub mutation has started before the first signal
- **THEN** it keeps its finite execution budget and the host records success, failure or uncertainty without dispatching another write

#### Scenario: Operator takes custody of unpublished work
- **WHEN** an operator has saved a non-review result independently and confirms its exact pending ID under exclusive repository ownership
- **THEN** the factory verifies the immutable record, repository, attempt and writer clearance, then atomically replaces the recovery reservation with a durable manual hold
- **AND** this works without a PR, preserves ordinary GitHub claims and retained edits, and performs no publication
- **AND** a repeated confirmation is idempotent and an identity mismatch or unresolved remote write leaves recovery pending

#### Scenario: Operator commits in the retained checkout
- **WHEN** the operator commits and pushes from the checkout, moves it or removes it before acknowledgement
- **THEN** the factory reports the difference and accepts explicit confirmation of that workspace change without relaxing identity or writer checks or deleting any data

#### Scenario: Acknowledged work has no PR
- **WHEN** the factory restarts with a manual hold
- **THEN** it excludes the issue or archive target until a matching PR claim takes over, the target closes or the operator explicitly requeues it
- **AND** requeue leaves all other eligibility and workspace protections in force

#### Scenario: Forced Unix shutdown leaves possible escaped descendants
- **WHEN** an agent is forcibly canceled on Linux or macOS even if its process group becomes empty
- **THEN** its checkout remains quarantined across restart until the operator explicitly confirms writers stopped for that attempt under exclusive ownership
- **AND** known active writers block confirmation and clearing quarantine alone never releases pending work

#### Scenario: Continuous scheduler drains cleanly
- **WHEN** the first signal stops continuous scheduling and every active result is handled without operational failure
- **THEN** the factory reports any pending handoffs and exits 0 after cleanup

### Requirement: Bounded host commands and cancellation
Host Git and gh operations SHALL have finite deadlines. The first signal SHALL cancel scheduling operations and allow admitted writes and result verification to finish within their budgets. The second SHALL cancel execution. Local preservation and cleanup SHALL have independent finite deadlines.

#### Scenario: Cancellation during discovery or polling
- **WHEN** shutdown occurs during discovery, polling or a scheduling wait
- **THEN** the host cancels that work promptly, dispatches no further work, drains workers and attempts cleanup before exit

#### Scenario: Forced cancellation during handoff
- **WHEN** a second signal interrupts verification or an in-flight write
- **THEN** the host records uncertainty and attempts bounded local preservation independently of execution cancellation
- **AND** it quarantines any checkout whose writers cannot be confirmed stopped before allowing cleanup or reuse

### Requirement: Single-batch `--once` mode with multiple slots
The system SHALL dispatch at most one batch of up to `slots` issues, drain all workers, perform enabled idle reconciliation once after successful discovery unless shutdown has begun and report the aggregate outcome without retrying the batch.

#### Scenario: Batch execution under `--once`
- **WHEN** shutdown has not begun and three eligible issues exist with two slots
- **THEN** at most two run concurrently and both finish and clean up before idle reconciliation and exit

#### Scenario: No workable issues under `--once`
- **WHEN** shutdown has not begun and discovery succeeds with zero workable issues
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
- **WHEN** shutdown interrupts discovery or an active batch
- **THEN** the factory skips remaining idle actions and prints the final aggregate after cleanup with paused work separate from successes and failures
- **AND** cancellation by the first signal alone is not a discovery failure and a clean drain exits 0 even without pending work, while forced cancellation or any operational failure including quota exhaustion exits 1
