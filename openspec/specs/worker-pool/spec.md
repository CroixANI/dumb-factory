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
The system SHALL dispatch up to `slots` unblocked, unclaimed issues concurrently and keep each slot occupied until its PR merges or closes (or until the coder fails).

#### Scenario: Parallel dispatch of independent issues
- **WHEN** `slots` is `2` and two unblocked, unclaimed issues (`#10` and `#11`) are open
- **THEN** `dumb-factory` claims both issues and runs two coder processes concurrently in separate git worktrees

#### Scenario: Slot remains occupied while awaiting PR merge
- **WHEN** a worker opens a PR for `#10` and enters PR merge waiting
- **THEN** that worker's slot remains occupied until the PR is `MERGED` or `CLOSED`, ensuring at most `slots` issues/PRs are in flight concurrently

#### Scenario: Blocked issue waits for dependency
- **WHEN** `slots` is `2`, `#10` is open and unblocked, and `#11` has `Blocked by #10`
- **THEN** only `#10` is dispatched while `#11` remains skipped until `#10` is closed

### Requirement: Isolated failure handling and cooldown
The system SHALL isolate failures per slot so an error on one issue does not interrupt other active slots and does not cause immediate tight retries on the failing issue.

#### Scenario: One slot fails while another succeeds
- **WHEN** default retry handling is active in a private repository and slot `1` has a non-quota failure on issue `#10` while slot `2` is executing issue `#11`
- **THEN** slot `1` cleans up `#10`'s worktree, places `#10` on cooldown for `poll_interval`, and becomes available for other eligible issues without interrupting slot `2`

#### Scenario: Hold failed issues
- **WHEN** `hold_failed_issues` is enabled and a continuous worker returns failed
- **THEN** discovery excludes that issue until restart while other eligible issues can run

#### Scenario: A task requiring public approval fails
- **WHEN** a continuous worker returns failed for a task selected under [public issue approval](../public-issue-approval/spec.md)
- **THEN** discovery SHALL exclude that issue until restart even when `hold_failed_issues` is false
- **AND** other eligible issues may still run

#### Scenario: Coder pauses mid-task
- **WHEN** a provider reports quota exhaustion during implementation in continuous mode
- **THEN** the worker keeps its slot, issue claim, branch and worktree including uncommitted changes until it can resume safely, without repeating setup or dispatching new work for the paused provider

#### Scenario: Single batch encounters a quota limit
- **WHEN** a worker encounters a quota limit under `--once`
- **THEN** report the reset if known, drain the batch, apply normal cleanup and exit with an operational failure without waiting for quota recovery
- **AND** skip later invocations of the exhausted provider in this batch, including idle reconciliation, even when other workers succeed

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
The system SHALL cancel all active workers and attempt cleanup of all active worktrees while preserving retained edits before exiting upon receiving `SIGINT` or `SIGTERM`.

#### Scenario: Signal during parallel execution
- **WHEN** `SIGINT` or `SIGTERM` is received while two workers are running coders or waiting on PRs
- **THEN** `dumb-factory` cancels the shared context, waits for both worker goroutines to stop and remove their disposable worktrees, preserves any retained worktrees and removes the remaining runtime data

### Requirement: Bounded host commands and cancellation
Host git and gh operations SHALL have finite deadlines and honor cancellation. Cleanup SHALL have an independent finite deadline.

#### Scenario: Cancellation during discovery or polling
- **WHEN** shutdown occurs during a GitHub query or a worker is waiting on a stalled command
- **THEN** the host cancels pending operations, dispatches no further work, drains workers and attempts cleanup before exit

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
