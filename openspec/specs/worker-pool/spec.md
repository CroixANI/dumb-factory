# worker-pool Specification

## Purpose

Defines configurable concurrent worker slots (`slots`), bounded slot occupancy through PR completion, isolated failure backoff, `--once` batch semantics, per-slot observability, and graceful shutdown.

## Design rationale

The pool allocates a one-based occupancy table and a buffered completion channel before discovery. An unchecked count can overflow `slots + 1` or exhaust memory even with an empty queue. Each occupied slot can also hold a Git worktree and run an external agent. A ceiling of 64 per repository allows dozens of concurrent jobs while keeping the initial allocations small. At that ceiling, a burst of four updates per slot fits the default 256-entry ordinary telemetry queue when empty. Operators should choose a lower count to match local resources and provider quotas.

## Requirements

### Requirement: Configurable slot count
The system SHALL limit the effective worker count to 1 through 64 inclusive. An explicit `--slots` SHALL override the integer `slots` in `config.json` for one run.

#### Scenario: Default slot count when omitted
- **WHEN** `config.json` omits `slots` or sets `slots <= 0` and `--slots` is not provided
- **THEN** `dumb-factory` runs with an effective slot count of `1`

#### Scenario: CLI flag overrides config
- **WHEN** `config.json` sets `"slots": 65` and the user launches `./dumb-factory --slots 3`
- **THEN** `dumb-factory` runs with an effective slot count of `3` without rewriting the file

#### Scenario: Invalid CLI slot count
- **WHEN** the user supplies `--slots` outside 1 through 64
- **THEN** the CLI exits with code `2` before loading configuration or starting setup

#### Scenario: Excessive configured count
- **WHEN** the JSON integer exceeds 64 and no override is supplied
- **THEN** startup fails with code `1` before acquiring repository ownership

#### Scenario: Interactive setup
- **WHEN** the user enters a worker count during setup
- **THEN** blank input keeps the default of 1 and integers from 1 through 64 are saved
- **AND** any other input fails setup before the file is written

#### Scenario: Direct pool invocation
- **WHEN** a caller supplies more than 64 slots directly to `Pool.Run`
- **THEN** the pool returns failure without a batch report before allocating slot storage or starting discovery

### Requirement: Bounded concurrent execution and slot occupancy
The system SHALL run at most `slots` concurrent issue workers, including repairs. It SHALL retain the slot through merge or closure unless work fails, is escalated, or continuous mode with positive `max_open_issue_prs` completes a verified Ready handoff. A handoff SHALL release the slot only after monitoring accepts ownership and worktree cleanup succeeds.

#### Scenario: Admission during recovery
- **WHEN** the factory starts in continuous mode
- **THEN** it SHALL recover its open Ready PRs before starting new issues
- **AND** without a positive `max_open_issue_prs`, each recovered PR SHALL hold its slot through merge or closure and no new issue SHALL start while a recovered PR waits for a slot

#### Scenario: Pending reads for a free slot
- **WHEN** other recovered PRs that could take a free slot still need to be read within the read attempt limit
- **THEN** the factory SHALL NOT assign the slot to a recovered PR or a new issue

#### Scenario: Draft or held PR awaiting merge
- **WHEN** a Draft or held PR waits for merge
- **THEN** it SHALL NOT hold a slot unless continued with `resume`
- **AND** it SHALL NOT delay idle work

#### Scenario: Parallel dispatch of independent issues
- **WHEN** `slots` is `2` and two unblocked, unclaimed issues (`#10` and `#11`) are open with sufficient capacity
- **THEN** the factory runs two coder processes concurrently in separate git worktrees

#### Scenario: Slot remains occupied while awaiting PR merge
- **WHEN** the setting is omitted or zero, or the factory runs with `--once` regardless of the setting
- **THEN** a worker waiting for merge retains its slot until merge or closure under the existing failure and escalation rules
- **AND** without `--once` a PR that waits for a person leaves the slot

#### Scenario: Ready PR returns to its slot after a restart
- **WHEN** the factory restarts in continuous mode without a PR limit, one slot, an open Ready PR of the factory and another eligible issue
- **THEN** the PR occupies the slot and the issue starts only after the PR is merged or closed
- **AND** with two slots the PR occupies one and the issue starts in the other

#### Scenario: More Ready PRs than slots after a restart
- **WHEN** more eligible Ready PRs are open than slots are configured
- **THEN** the remaining PRs are observed in the background and their branches are updated without a slot
- **AND** a freed slot goes first to a PR that needs a repair, then to the other waiting PRs, then to new issues

#### Scenario: Person takes over a PR that waits for merge
- **WHEN** a recovered PR or the PR of the worker that opened it waits for merge in a slot without a PR limit and returns to Draft or gets `automation-stopped` or `needs-human-review`
- **THEN** it leaves the slot after its worktree is removed, stays observed and waits for a slot again after the hold is removed
- **AND** if the worktree cannot be removed, the PR keeps the slot and each later check of the held PR repeats the removal, also when the PR conflicts with `main`

#### Scenario: Person returns a PR while the last slot is busy
- **WHEN** the hold of an observed PR is removed and a slot becomes free before the next read of that PR
- **THEN** the PR is read again before a new issue starts and takes the slot
- **AND** if three reads do not confirm that the hold is gone, new issues start

#### Scenario: Person returns more PRs than slots are free
- **WHEN** the list of open PRs shows that several observed PRs lost their holds and fewer slots are free
- **THEN** a PR without a repair takes a slot only after every returned PR has been read or three reads did not confirm that its hold is gone
- **AND** a PR with a confirmed repair takes a free slot without waiting for these reads

#### Scenario: Person returns a PR that was held at the restart
- **WHEN** a PR that was a Draft or held when the factory started becomes Ready without a hold label
- **THEN** the factory verifies and observes it within `poll_interval`, also while all slots are busy

#### Scenario: Ready PRs cannot be read after a restart
- **WHEN** the list of open PRs cannot be read
- **THEN** no new issue starts, the failure is logged and the read is repeated every `poll_interval`
- **AND** if the list is readable but single PRs stay unreadable after five attempts, new issues start with a warning while those PRs are read again and keep their issue claims

#### Scenario: Blocked issue waits for dependency
- **WHEN** issue #10 has reached Ready and #11 has `Blocked by #10`
- **THEN** #11 remains blocked while #10 is open even after its slot is released

#### Scenario: Independent work starts before merge
- **WHEN** one slot and a limit of two are configured, the only PR completes handoff and another independent issue is eligible
- **THEN** the second issue can start in that slot while the first PR remains open

#### Scenario: Ready after explicit resume
- **WHEN** a running owner in the opt-in mode verifies Ready after resume, retires the checkpoint and completes cleanup
- **THEN** an accepted transfer SHALL free the slot and preserve the existing claim, registry ownership and run identity without counting the PR twice
- **AND** only the monitor records the eventual terminal result even if the slot has been reassigned

#### Scenario: Foreground resume
- **WHEN** foreground resume completes with a positive PR limit configured
- **THEN** it exits after verified Ready, checkpoint retirement and cleanup without starting a watcher

#### Scenario: Incomplete transfer
- **WHEN** a PR is still Draft or the watcher cannot accept ownership
- **THEN** the original worker retains responsibility under existing review, monitoring and escalation rules

### Requirement: Isolated failure handling and cooldown
The system SHALL isolate failures per slot so an error on one issue does not interrupt other active slots and does not cause immediate tight retries on the failing issue.
In continuous mode, a failure before the worker's first agent launch SHALL cause only a cooldown, and three of them in a row SHALL stop new dispatch until restart.

#### Scenario: One slot fails while another succeeds
- **WHEN** default retry handling is active in a private repository and slot `1` has a non-quota failure on issue `#10` while slot `2` is executing issue `#11`
- **THEN** slot `1` cleans up `#10`'s worktree, places `#10` on cooldown for `poll_interval`, and becomes available for other eligible issues without interrupting slot `2`

#### Scenario: Hold failed issues
- **WHEN** `hold_failed_issues` is enabled and a continuous worker fails after an agent launch
- **THEN** discovery excludes that issue until restart while other eligible issues can run

#### Scenario: A task requiring public approval fails
- **WHEN** a continuous worker fails after an agent launch for a task selected under [public issue approval](../public-issue-approval/spec.md)
- **THEN** discovery SHALL exclude that issue until restart even when `hold_failed_issues` is false
- **AND** other eligible issues may still run

#### Scenario: Worker fails before an agent launch
- **WHEN** a continuous worker cannot build its prompt, prepare its worktree or start its agent, in any repository and with any `hold_failed_issues` value
- **THEN** its issue is placed on cooldown for `poll_interval` and is not held until restart
- **AND** the failure is logged as a warning

#### Scenario: Repeated failures before an agent launch
- **WHEN** three issues are queued and the workflow skill file is missing
- **THEN** dispatch of new issues stops after the third failure until restart, with one error that names the last cause
- **AND** a discovery already in progress dispatches no new issue
- **AND** active workers, Ready PR observation, repairs and idle reconciliation continue

#### Scenario: Agent launch between early failures
- **WHEN** an agent starts between two failures that happen before an agent launch
- **THEN** the launch resets the count across all issues, and the second failure counts as the first in a row

#### Scenario: Early failures in a single batch
- **WHEN** workers fail before an agent launch under `--once`
- **THEN** the batch reports them as failed workers without a cooldown or a dispatch stop

#### Scenario: Coder pauses mid-task
- **WHEN** a provider reports quota exhaustion during implementation in continuous mode
- **THEN** the worker keeps its slot, issue claim, branch and worktree including uncommitted changes until it can resume safely, without repeating setup or dispatching new work for the paused provider

#### Scenario: Single batch encounters a quota limit
- **WHEN** a worker encounters a quota limit under `--once`
- **THEN** report the reset if known, drain the batch, apply normal cleanup and exit with an operational failure without waiting for quota recovery
- **AND** skip later invocations of the exhausted provider in this batch, including idle reconciliation, even when other workers succeed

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
- **AND** canceled discovery is not a failure, while a failure before the signal or a second signal that forces the batch to stop exits with code 1
- **AND** a second signal that arrives after the batch has ended, during cleanup or the final telemetry wait, does not change the exit code

### Requirement: Per-slot structured logging and stderr isolation
The system SHALL include slot and issue identifiers in worker logs and prevent interleaved raw coder stderr output in the terminal when multiple slots are configured.

#### Scenario: Structured slot attribution
- **WHEN** a worker processes issue `#N` in slot `S`
- **THEN** all structured logs emitted by that worker include `slot=S` and `issue=N`

#### Scenario: Coder stderr handling in single vs multi-slot mode
- **WHEN** effective `slots == 1`
- **THEN** coder `stderr` is streamed live to the terminal AND captured into the per-run transcript file in `log_dir`

#### Scenario: Multi-slot stderr isolation
- **WHEN** effective `slots > 1`
- **THEN** coder `stderr` is written only to the per-run transcript file in `log_dir` and NOT streamed live to the terminal, preventing garbled output across concurrent coders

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

### Requirement: Final single-batch report
The CLI SHALL print the aggregate `--once` result as the last log line of a normally completed batch after all shutdown diagnostics.

#### Scenario: Cleanup after a failed batch
- **WHEN** a quota failure occurs and cleanup or telemetry shutdown emits diagnostics
- **THEN** the last line reports the batch counts, discovery and idle failure flags and exit code 1 matching the process result

#### Scenario: Successful or empty batch
- **WHEN** all dispatched work succeeds or no work is selected and idle reconciliation succeeds
- **THEN** the final summary follows runtime cleanup and reports exit code 0

### Requirement: Representable poll interval
Startup and resume SHALL accept positive whole seconds through 9,223,372,036 and reject larger values before acquiring the repository lock. Setup SHALL enforce the same range for explicit input before saving.

#### Scenario: Oversized configuration
- **WHEN** startup or resume reads `poll_interval` of 9223372037
- **THEN** it reports the invalid field and exits with a failure

#### Scenario: Oversized setup input
- **WHEN** the operator enters 9223372037 seconds during setup
- **THEN** setup fails without writing the configuration

#### Scenario: Existing defaults
- **WHEN** setup input is blank or the configuration omits `poll_interval` or specifies a nonpositive value
- **THEN** the effective interval is 30 seconds

### Requirement: Limit admission of new issue work
In continuous mode a positive `max_open_issue_prs` SHALL limit new starts using distinct open issue-linked PRs plus reservations for work without a counted PR. The factory SHALL reserve capacity before dispatch and defer new starts on incomplete discovery. A negative value SHALL fail configuration validation.

#### Scenario: Simultaneous starts near the limit
- **WHEN** two slots are free, the limit is three and a manual PR linked to two issues and a separate Draft are open
- **THEN** only one new issue can start and its published PR replaces its reservation exactly once

#### Scenario: Capacity exhausted
- **WHEN** the count meets or exceeds the limit, including after an external PR opens
- **THEN** new starts stop, monitoring and repairs continue, and capacity is rechecked after closure, merge or failed publication

#### Scenario: Missing claims page
- **WHEN** any page of open PR discovery fails
- **THEN** no new issue starts and existing watchers keep their claims

### Requirement: Report waiting work separately
The factory SHALL report waiting PRs separately from occupied slots in state and dashboard views and preserve run identity, elapsed waiting time and usage across handoffs.

#### Scenario: Slot reused
- **WHEN** issue #10 is waiting and its previous slot is coding #12
- **THEN** only #12 occupies that slot and #10 remains visible as waiting with its PR link until a subsequent transition
