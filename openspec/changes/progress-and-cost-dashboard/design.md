# Design

## Context

`dumb-factory` currently writes unstructured text logs to `stdout` and raw per-run transcripts to `log_dir`, with no queryable history, live step visibility, or cost aggregation across runs. See `proposal.md` and `specs/`.

## Goals / Non-Goals

**Goals:**
- Durable per-repository telemetry in one standard-library-only binary (`CGO_ENABLED=0`).
- Both offline static `dashboard.html` (zero ports, works when process is stopped) and opt-in `--ui <addr>` live server sharing one `go:embed` HTML template.
- Graceful degradation: telemetry/dashboard write errors MUST log warnings and NEVER crash or block issue execution.

**Non-Goals:**
- Multi-repo centralized server (each repository owns its history and dashboard).
- External frontend build toolchain (HTML/CSS/vanilla JS embedded directly via `go:embed`, zero npm/CDN dependencies).

## Decisions

### 1. Repository ownership and durable history

Resolve the user state root via `XDG_STATE_HOME` or `~/.local/state` on Linux and a persistent user data directory on macOS and Windows. Use separate lowercase owner and repository path components under `<stateDir>/dumb-factory/` so `a-b/c` and `a/b-c` stay distinct. Validate components before joining. Never derive identity from the checkout path, PID or slot.

Acquire an exclusive OS-backed local lock on `factory.lock` before any work, including `--once`. Keep the handle open through worker shutdown and writer drain. Use platform-specific standard-library code with automatic release on process death. Leave the lock file in place. A PID is diagnostic only. Failure to establish ownership stops startup. This guarantee covers processes sharing the local state root, with no distributed coordination.

Keep durable files outside all worktrees. Use private permissions (0700 for directories and 0600 for files where supported).

- `runs/<run-id>/run.json` holds a versioned summary with issue or archive identity, milestone, slot, branch, PR URL, stage, status, timestamps, duration, summary and per-step metrics. Generate a unique ID per attempt, including repeated work on the same issue.
- `runs/<run-id>/events.jsonl` contains timestamped stage and progress records. Store transcript paths in summaries and keep raw harness output in separate logs.
- `state.json` and `dashboard.html` are derived snapshots of active slots, recent history and aggregates. Load summaries once at startup and update aggregates in memory. Treat missing cost and token counts as unknown.

Use `blueprint_id` for the workflow (initially `builtin-issue` or `builtin-archive`), `stage_id` for a logical step, `worker_id` for its agent role or host coordinator and `attempt` for its one-based occurrence within that run and stage. Include these identifiers in step summaries and corresponding events. Keep lifecycle stage, review round, slot, provider and model separate. Treat missing identifiers in older summaries as unknown. These labels require no graph parser.

One writer goroutine consumes a bounded channel from all slots. Serialize writes, append complete JSONL lines and replace snapshots using temporary files in the destination directory. Publish immutable snapshots for HTTP readers. Coalesce progress under load. Warn on overflow or storage failures without stalling workers. Drain pending updates on graceful shutdown.

On restart, rebuild statistics from valid run summaries. Show unfinished runs as interrupted, never as active slots. Ignore a torn final event line and warn about unreadable summaries. Do not replay events into cost totals.

### Duplicate launches and heartbeat

Use a nonblocking exclusive lock (`flock` on Linux and macOS, `LockFileEx` on Windows). Distinguish contention from other lock errors such as permission denial. Report other errors as startup failures without claiming another factory is running. Keep the handle out of child processes.

After acquiring the lock, publish an initial snapshot as soon as the writer starts. The same writer refreshes `heartbeat_at` on a 10-second timer independent of worker activity and GitHub polling. Use UTC RFC 3339 timestamps. A heartbeat alone updates only `state.json`, with no new history event or HTML regeneration. On orderly shutdown stop the timer, drain updates and publish a final stopped snapshot before releasing ownership.

On contention, read `state.json` once locally and print a concise diagnostic to stderr. Label it as the last observation because the previous process may have just exited. Include the normalized repository, snapshot age, PID, uptime at observation, busy/total slots, each slot's issue or archive, provider, stage and elapsed time, and the dashboard address if enabled. Only display known fields and strip terminal control characters. Never dump raw JSON, prompts or logs.

Treat a heartbeat age in [0, 30] seconds as recent. Older data may indicate a stalled writer or storage failure. Missing, invalid, future-dated, stopped or wrong-repository snapshots cannot describe the current owner. Report status unavailable in these cases. No timestamp or PID grants permission to bypass a lock. A successful lock acquisition always permits startup regardless of previous snapshot contents.

### 2. Streaming harness progress

Use a separate decoder for each provider behind an optional `OnProgress` callback on both coder and reviewer. Forward bounded activity labels, turns and timestamps. Keep prompts, tool arguments and raw diagnostics out of telemetry. Pass verified failures to quota detection before returning a generic process or parse error.

- Claude uses `--output-format stream-json --verbose`. Decode the terminal `type=result` envelope, including `structured_output`, usage and cost when present.
- Antigravity uses `--output-format stream-json`. Preserve the existing large-prompt stdin transport with `--input-format stream-json`. Read the nested `result` of the terminal `event=result` record. Keep status and denied-action checks.
- Codex uses `--json` for progress and usage. Read the final structured payload from the private `-o` file before removing it. Progress cannot stand in for a missing final payload.

Reserve an exclusive private file under `log_dir` for each invocation, even before a run ID is available. Stream both output channels to the transcript as they arrive. Bound line, final payload and diagnostic buffers independently of total output. Drain oversized lines and keep reading after transcript write errors. Warn on log failure. Ignore unknown progress events, but fail closed on an invalid, missing, oversized or contradictory final result. Preserve cancellation and subprocess deadlines.

Use optional numeric fields for input tokens, output tokens and USD cost. Aggregate known samples separately per metric and publish measured and eligible counts. Keep all-missing totals unknown. Count each invocation once, including retries with reported usage.

### 3. Quota events and shutdown

Consume the provider coordinator's sanitized transitions through the single writer. Keep provider state separate from run history. A pause can affect several slots and does not finish a run. Keep the interrupted stage and logical review round, with a new attempt on each invocation. Record wait time separately from active execution. Rebuild historical events without reinstating process-local pauses on restart.

Render provider changes in both views. The served page refreshes status and counts down to the next attempt. An expired timer alone never signals recovery. The offline file shows times as observed. Heartbeats alone never regenerate HTML.

On normal `--once` completion, drain workers, stop HTTP and heartbeat activity, flush the writer, finish runtime cleanup and release ownership before printing the final batch summary. Keep startup failures and signal cancellation distinct from completed batches.

### 4. Unified embedded dashboard (`internal/dashboard`)
- Single embedded HTML template (`//go:embed template.html`) rendered via `html/template` (or embedded JSON payload hydrated by vanilla JS with auto-refresh when served over `--ui`). Give concurrent live dashboards different listen addresses. Escape untrusted text, exclude raw transcripts and timestamp each snapshot.
- Static file written atomically (`dashboard.html.tmp` -> `os.Rename`) so browsers never see partial HTML.
- Optional `--ui <addr>` starts a `http.Server` bound only to the requested address and calls `srv.Shutdown` during graceful shutdown.

## Risks / Trade-offs

- **Growing history** → Scan summaries at startup only. Bound the recent history shown in HTML and keep full history on disk.
- **`stream-json` CLI format evolution** → Parser ignores unknown NDJSON event shapes gracefully and always preserves raw lines in the transcript log file.
