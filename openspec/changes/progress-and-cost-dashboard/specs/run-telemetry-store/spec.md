# Spec Delta

## Purpose

Defines durable per-repository SQLite storage (`modernc.org/sqlite`, WAL mode, `CGO_ENABLED=0`) for live run stages, streaming harness progress updates, token counts, USD costs, durations, and PR/log references.

## ADDED Requirements

### Requirement: Per-repository pure-Go SQLite telemetry store
The system SHALL persist run and step telemetry in a per-repository SQLite database (`modernc.org/sqlite`, `CGO_ENABLED=0`, WAL mode with `busy_timeout`) located at `<stateDir>/dumb-factory/<owner>-<repo>/state.db` so history survives process restarts and supports concurrent reads.

#### Scenario: Database initialization and schema migration on startup
- **WHEN** `dumb-factory` starts for repository `owner/repo`
- **THEN** it creates `<stateDir>/dumb-factory/<owner>-<repo>/` (`0700`), opens `state.db` with `PRAGMA journal_mode=WAL` and `PRAGMA busy_timeout=5000`, and applies idempotent schema migrations for `runs` and `run_steps` tables

#### Scenario: Cross-platform zero-CGO compilation preserved
- **WHEN** building release binaries with `CGO_ENABLED=0` for `linux/amd64`, `linux/arm64`, `darwin/amd64`, `darwin/arm64`, and `windows/amd64`
- **THEN** all builds succeed without a C compiler

### Requirement: Stage lifecycle and streaming progress recording
The system SHALL record each run's current lifecycle stage (`preparing_worktree`, `coding`, `publishing_pr`, `reviewing`, `fixing`, `waiting_merge`, `archiving`, `completed`, `escalated`, `failed`) and update live progress metadata as headless harnesses emit streaming events.

#### Scenario: Recording step durations and metrics
- **WHEN** a coder or reviewer step finishes
- **THEN** the store records the step's `role`, `provider`, `model`, `round`, `duration_ms`, `num_turns`, `input_tokens`, `output_tokens`, `cost_usd`, `status`, `log_file`, and `summary`

#### Scenario: Live progress updates from headless stream events
- **WHEN** a headless harness emits progress events (`stream-json` for `claude`/`agy` or `--json` JSONL for `codex`)
- **THEN** `dumb-factory` updates the active run's `progress_note` / `current_turn` in the store without corrupting final structured JSON output parsing or per-run transcript logs

### Requirement: Aggregated cost, token, and timing queries
The system SHALL compute summary statistics from the telemetry store grouped by provider/model and time window.

#### Scenario: Aggregating cost and step timing statistics
- **WHEN** the dashboard or CLI queries run statistics
- **THEN** the store returns total runs (succeeded, failed, escalated), total `cost_usd`, total `input_tokens`/`output_tokens`, average duration per step role (`coding`, `reviewing`, `fixing`, `waiting_merge`), and breakdown by `provider` and `model`
