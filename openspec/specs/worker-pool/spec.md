# worker-pool Specification

## Purpose

Defines configurable concurrent worker slots (`slots`), bounded slot occupancy through PR completion, isolated failure backoff, `--once` batch semantics, per-slot observability, and graceful shutdown.

## Requirements

### Requirement: Configurable slot count
The system SHALL allow users to configure the maximum number of concurrent coder workers via `slots` in `config.json` and override it via a `--slots` CLI flag, defaulting to `1` for backwards compatibility.

#### Scenario: Default slot count when omitted
- **WHEN** `config.json` omits `slots` or sets `slots <= 0` and `--slots` is not provided
- **THEN** `dumb-factory` runs with an effective slot count of `1`

#### Scenario: CLI flag overrides config
- **WHEN** `config.json` sets `"slots": 1` and the user launches `./dumb-factory --slots 3`
- **THEN** `dumb-factory` runs with an effective slot count of `3`

#### Scenario: Invalid CLI slot count
- **WHEN** the user launches `./dumb-factory --slots 0` or a negative value
- **THEN** `dumb-factory` logs an error and exits with a non-zero exit code before polling issues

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
- **WHEN** slot `1` fails on issue `#10` while slot `2` is executing issue `#11`
- **THEN** slot `1` cleans up `#10`'s worktree, places `#10` on cooldown for `poll_interval`, and becomes available for other eligible issues without interrupting slot `2`

### Requirement: Single-batch `--once` mode with multiple slots
The system SHALL treat `--once` as a single batch of up to `slots` issues rather than looping indefinitely.

#### Scenario: Batch execution under `--once`
- **WHEN** the user runs `./dumb-factory --slots 2 --once` and three unblocked issues are open
- **THEN** `dumb-factory` dispatches at most `2` issues in parallel, waits for both slots to finish (PR merged/closed or failed without retrying), cleans up their worktrees, and exits cleanly

#### Scenario: No workable issues under `--once`
- **WHEN** the user runs `./dumb-factory --slots 2 --once` and zero workable issues are open
- **THEN** `dumb-factory` logs that no workable open issues exist and exits immediately without sleeping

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
The system SHALL cancel all active workers and clean up all active worktrees before exiting upon receiving `SIGINT` or `SIGTERM`.

#### Scenario: Signal during parallel execution
- **WHEN** `SIGINT` or `SIGTERM` is received while two workers are running coders or waiting on PRs
- **THEN** `dumb-factory` cancels the shared context, waits for both worker goroutines to stop and remove their worktrees, removes the process runtime directory, and exits cleanly
