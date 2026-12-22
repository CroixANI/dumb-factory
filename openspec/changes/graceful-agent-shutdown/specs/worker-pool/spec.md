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
- **THEN** the factory prevents duplicate assignment and checks repository identity, authorization, revisions and prior remote effects before continuing
- **AND** stale or uncertain results remain available for manual recovery without publication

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
- **THEN** the factory verifies the repository, attempt, unchanged workspace and absence of live writers, atomically records manual handoff and releases only the recovery reservation
- **AND** this works without a PR, preserves ordinary GitHub claims and retained edits, and performs no publication
- **AND** a repeated confirmation is idempotent and a mismatch or unresolved remote write leaves recovery pending

### Requirement: Bounded host commands and cancellation
Host Git and gh operations SHALL have finite deadlines. The first signal SHALL cancel scheduling operations and allow admitted writes and result verification to finish within their budgets. The second SHALL cancel execution. Local preservation and cleanup SHALL have independent finite deadlines.

#### Scenario: Cancellation during discovery or polling
- **WHEN** shutdown occurs during discovery, polling or a scheduling wait
- **THEN** the host cancels that work promptly, dispatches no further work, drains workers and attempts cleanup before exit

#### Scenario: Forced cancellation during handoff
- **WHEN** a second signal interrupts verification or an in-flight write
- **THEN** the host records uncertainty and attempts bounded local preservation independently of execution cancellation
- **AND** it quarantines any checkout whose writers cannot be confirmed stopped before allowing cleanup or reuse
