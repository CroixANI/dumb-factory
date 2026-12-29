# run-telemetry-store Specification

## Purpose

Defines durable local history for parallel runs, progress, costs and timings across factory restarts.

## Design rationale

The writer admits ordinary updates and terminal summaries against separate limits in one FIFO queue. A burst of progress events cannot consume the slots reserved for final summaries, and an accepted summary cannot overtake earlier updates. Readers share immutable snapshots. A shutdown timeout can leave the writer draining, so repository ownership must outlive the writer. Releasing the lock early would allow two processes to update the same history.

## Requirements

### Requirement: File-based telemetry per repository
The system SHALL use one writer per factory for shared telemetry under `<stateDir>/dumb-factory/<owner>/<repo>/`, using only the Go standard library. Run history SHALL survive slot reuse, worktree removal and factory restarts.

#### Scenario: Parallel tasks and repeated attempts
- **WHEN** slots run concurrently and one issue is retried
- **THEN** each attempt has a distinct `runs/<run-id>/` with a versioned `run.json` summary and timestamped `events.jsonl`
- **AND** readers see complete snapshots of `state.json` and run summaries, with private directories and files (0700 and 0600 where supported)

#### Scenario: Recovery after interruption
- **WHEN** the factory restarts with a truncated final event, an unfinished run and an unreadable summary
- **THEN** it ignores the incomplete line, flags the unfinished run as interrupted, warns about the bad summary and rebuilds statistics from valid summaries without counting any step twice

#### Scenario: Slow or unavailable telemetry storage
- **WHEN** telemetry writes fail or the bounded queue fills after ownership is established
- **THEN** the factory warns about dropped updates and continues processing issues without waiting on storage

#### Scenario: Final run summary under a full queue
- **WHEN** the ordinary queue is full, storage is blocked and a run sends its terminal summary
- **THEN** the writer accepts it from a bounded reserve that running updates and progress cannot fill, without waiting on storage
- **AND** it is applied after the run's earlier accepted updates, and later running updates or progress for that run are ignored, so it is not resurrected or counted twice

#### Scenario: Terminal reserve also full
- **WHEN** the terminal reserve is full as well
- **THEN** the update is rejected, counted in dropped updates and reported by a warning distinct from ordinary drops
- **AND** the Issue result is unchanged, and a run that stays `running` is marked `interrupted` by the next recovery

#### Scenario: Shutdown with accepted updates
- **WHEN** the writer closes while accepted updates, terminal ones included, are still queued
- **THEN** it attempts every accepted update before it publishes the `stopped` state, and a canceled close leaves the drain to finish later
- **AND** acceptance means queued, not stored: storage failures are counted and do not stop the drain

#### Scenario: Shutdown while the writer is stuck
- **WHEN** the writer has not finished within the shutdown timeout
- **THEN** shutdown stays bounded and logs a warning, and the repository lock is not released until the writer has finished and the worktree cleanup is done
- **AND** a process that stays alive releases the lock from a single background waiter, and a restart afterwards recovers unfinished runs as interrupted

#### Scenario: Cross-platform zero-CGO compilation preserved
- **WHEN** building release binaries with `CGO_ENABLED=0` for `linux/amd64`, `linux/arm64`, `darwin/amd64`, `darwin/arm64`, and `windows/amd64`
- **THEN** all builds succeed without a C compiler

### Requirement: Stage lifecycle and streaming progress recording
The system SHALL record each run's current lifecycle stage (`preparing_worktree`, `coding`, `publishing_pr`, `reviewing`, `fixing`, `waiting_merge`, `archiving`, `completed`, `escalated`, `failed`) and update live progress metadata as headless harnesses emit streaming events.

#### Scenario: Recording step durations and metrics
- **WHEN** a coder or reviewer step finishes
- **THEN** the store records the step's `role`, `provider`, `model`, `round`, `duration_ms`, `num_turns`, `input_tokens`, `output_tokens`, `cost_usd`, `status`, `log_file`, and `summary`

#### Scenario: Correlating built-in stages before configurable workflows
- **WHEN** a single issue returns to review after a fix
- **THEN** step summaries and their events share the same `blueprint_id`, review `stage_id` and `worker_id` with distinct one-based `attempt` values
- **AND** older summaries without these fields remain readable without inventing identifiers

#### Scenario: Live progress updates from headless stream events
- **WHEN** a headless harness emits progress events (`stream-json` for `claude`/`agy` or `--json` JSONL for `codex`)
- **THEN** `dumb-factory` updates the active run's `progress_note` / `current_turn` in the store without corrupting final structured JSON output parsing or per-run transcript logs

### Requirement: Aggregated cost, token, and timing queries
The system SHALL compute summary statistics from the telemetry store grouped by provider/model and time window.

#### Scenario: Aggregating cost and step timing statistics
- **WHEN** the dashboard or CLI queries run statistics
- **THEN** the store returns total runs (succeeded, failed, escalated), total `cost_usd`, total `input_tokens`/`output_tokens`, average duration per step role (`coding`, `reviewing`, `fixing`, `waiting_merge`), and breakdown by `provider` and `model`

#### Scenario: Missing provider metrics
- **WHEN** a provider omits token usage or cost
- **THEN** the missing values remain unknown and aggregates distinguish partial coverage from a measured zero

### Requirement: Factory heartbeat
The single telemetry writer SHALL atomically publish a versioned `state.json` on startup, on state transitions and every 10 seconds while running. It SHALL include the repository, PID, start time, heartbeat timestamp, process status, slot capacity, per-slot activity and optional live dashboard address.

#### Scenario: No worker events
- **WHEN** the factory is idle, waiting for merge or paused with no stage changes
- **THEN** the heartbeat advances independently of worker events and the poll interval, without appending run history or regenerating HTML for timer ticks alone

#### Scenario: Orderly shutdown
- **WHEN** the factory shuts down gracefully
- **THEN** it stops heartbeat updates, drains pending telemetry and attempts to publish a stopped snapshot before releasing the repository lock

#### Scenario: Partial metric coverage
- **WHEN** one invocation reports zero USD and another omits cost
- **THEN** the measured subtotal is zero with one of two samples available, and token coverage is calculated independently

### Requirement: Bounded provider streams and isolated transcripts
The runner SHALL process coder and reviewer streams incrementally with bounded memory and reserve a unique private transcript per invocation.

#### Scenario: Simultaneous invocations
- **WHEN** two repositories start the same issue number and round in the same second under a shared log directory
- **THEN** their transcript paths differ and neither invocation truncates the other's output

#### Scenario: Provider-specific terminal data
- **WHEN** a headless Claude, agy or Codex invocation emits progress before completing
- **THEN** Claude uses its terminal `type=result` envelope, agy uses the nested payload of `event=result` with success and denied-action checks, and Codex uses its final output file
- **AND** progress alone, a failed process or an invalid final payload cannot authorize publication or approval

#### Scenario: Large streams and log failures
- **WHEN** a stream exceeds the parser buffer or the transcript sink fails
- **THEN** the runner keeps draining output with bounded memory, warns on storage failure and preserves cancellation
- **AND** an oversized progress record cannot hide a valid later result, while an oversized terminal payload fails validation
- **AND** healthy transcripts preserve raw output including skipped records

#### Scenario: ACP review attempts
- **WHEN** ACP completes, fails or retries a review
- **THEN** history distinguishes transport, version, skill digest, model, effort, logical round, attempt, session, turn, prompt bytes, tool outcomes, permission decisions, elapsed time and failure phase when available
- **AND** the writer counts reported usage once per attempt, keeps unknown values distinct from zero and never treats context occupancy as token spend
- **AND** neither progress nor end_turn alone authorizes approval

### Requirement: Provider pause history
The writer SHALL record sanitized provider transitions and expose the affected slots without counting a shared pause as a completed run.

#### Scenario: Two slots resume
- **WHEN** a provider pauses and later resumes across two slots
- **THEN** each slot retains its run, interrupted stage and logical round, each new invocation has a distinct attempt and wait time is separate from execution time
- **AND** historical pauses remain visible after restart without restoring an active pause
