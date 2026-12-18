# Spec Delta

## Purpose

Defines durable local history for parallel runs, progress, costs and timings across factory restarts.

## ADDED Requirements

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
