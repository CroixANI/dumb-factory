# Design

## Context

`dumb-factory` currently writes unstructured text logs to `stdout` and raw per-run transcripts to `log_dir`, with no queryable history, live step visibility, or cost aggregation across runs. See `proposal.md` and `specs/`.

## Goals / Non-Goals

**Goals:**
- Durable per-repo telemetry using `modernc.org/sqlite` (pure Go, `CGO_ENABLED=0`, WAL mode) so cross-platform single-binary releases stay unchanged.
- Both offline static `dashboard.html` (zero ports, works when process is stopped) and opt-in `--ui <addr>` live server sharing one `go:embed` HTML template.
- Graceful degradation: telemetry/dashboard write errors MUST log warnings and NEVER crash or block issue execution.

**Non-Goals:**
- Multi-repo centralized server (each repo owns its own `state.db` and `dashboard.html`).
- External frontend build toolchain (HTML/CSS/vanilla JS embedded directly via `go:embed`, zero npm/CDN dependencies).

## Decisions

### 1. Pure-Go SQLite (`modernc.org/sqlite`) + WAL mode
- Store path: `<stateDir>/dumb-factory/<owner>-<repo>/state.db` where `<stateDir>` resolves via `$XDG_STATE_HOME` / `~/.local/state` (or `os.UserCacheDir()` fallback on Windows/macOS).
- Schema:
  - `runs (id, repo, issue_number, issue_title, milestone, slot, stage, status, branch, pr_url, progress_note, started_at, finished_at, duration_ms, total_cost_usd, total_input_tokens, total_output_tokens, summary)`
  - `run_steps (id, run_id, role, round, provider, model, status, duration_ms, num_turns, input_tokens, output_tokens, cost_usd, session_id, log_file, started_at, finished_at, summary)`
- Opened with `PRAGMA journal_mode=WAL; PRAGMA busy_timeout=5000; PRAGMA foreign_keys=ON;`.

### 2. Streaming harness progress (`stream-json` / `--json`)
- Add `ProgressEvent{Turn int, Activity string, Timestamp time.Time}` and optional `OnProgress func(ProgressEvent)` on `SubprocessCoder` and `SubprocessReviewer`.
- For `claude` and `agy`, support reading NDJSON lines from `--output-format stream-json --verbose` (extracting assistant/tool activity events into `OnProgress` while decoding the final `"type":"result"` envelope for `structured_output`, `usage.input_tokens`, `usage.output_tokens`, `total_cost_usd`, and still recording every raw line into the per-run transcript file!).
- For `codex`, read `--json` JSONL events on stdout while still reading final structured JSON from `-o <outFile>`.

### 3. Unified embedded dashboard (`internal/dashboard`)
- Single embedded HTML template (`//go:embed template.html`) rendered via `html/template` (or embedded JSON payload hydrated by vanilla JS with auto-refresh when served over `--ui`).
- Static file written atomically (`dashboard.html.tmp` -> `os.Rename`) so browsers never see partial HTML.
- Optional `--ui <addr>` starts a `http.Server` bound only to the requested address and calls `srv.Shutdown` during graceful shutdown.

## Risks / Trade-offs

- **Binary size increase (~8–10 MB from `modernc.org/sqlite`)** → Acceptable trade-off for full SQL analytics, WAL concurrency, and `CGO_ENABLED=0` cross-platform builds.
- **`stream-json` CLI format evolution** → Parser ignores unknown NDJSON event shapes gracefully and always preserves raw lines in the transcript log file.
