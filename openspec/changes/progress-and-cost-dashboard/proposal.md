# Proposal

## Why

Once `dumb-factory` runs multiple parallel slots with automated multi-round code reviews across different LLM harnesses, operators need real-time visibility into what stage each slot is currently executing, a durable history of past runs/logs/PRs, and aggregated cost/token/duration statistics to compare models and catch runaway runs. Combining live progress tracking (Idea 5) and run cost/duration analytics (Idea 6) over a pure-Go per-repo SQLite store (`modernc.org/sqlite`) delivers immediate observability without breaking `CGO_ENABLED=0` cross-platform builds.

## What Changes

- **Dependency policy update:** Update `AGENTS.md` and `openspec/config.yaml` to allow a minimal allowlist of pure-Go dependencies that preserve `CGO_ENABLED=0` cross-platform builds (starting with `modernc.org/sqlite` for embedded telemetry storage).
- Add a new `internal/store` package backed by `modernc.org/sqlite` (WAL mode + `busy_timeout`) stored per repository at `<stateDir>/dumb-factory/<owner>-<repo>/state.db`, persisting runs (`issue`, `slot`, `role`, `provider`, `model`, `stage`, `status`, `pr_url`, `branch`, `log_file`, `started_at`, `finished_at`, `duration_ms`, `num_turns`, `input_tokens`, `output_tokens`, `cost_usd`, `summary`) and per-step stage transitions (`preparing_worktree`, `coding`, `publishing_pr`, `reviewing`, `fixing`, `waiting_merge`, `archiving`, `completed`, `failed`).
- Enhance headless runner adapters (`claude` / `agy` `--output-format stream-json`, `codex --json`) to parse live progress events (current turn / tool / step) into the store while preserving final structured JSON output and per-run transcript logs.
- Add a new `internal/dashboard` package using Go `embed.FS` to render a self-contained HTML dashboard displaying:
  - Live active slots, current stage, and elapsed time.
  - Historical runs table with status, PR links, and log file paths.
  - Aggregated statistics (total & per-provider/model/day cost in USD, token usage, average duration per stage, and success/escalation rates).
- Regenerate a static `dashboard.html` under `<stateDir>/dumb-factory/<owner>-<repo>/dashboard.html` on every state change (readable even when `dumb-factory` is stopped), AND support an optional `--ui <addr>` CLI flag (e.g. `--ui 127.0.0.1:8080`) serving the live dashboard and JSON API over `net/http`.

## Capabilities

### New Capabilities
- `run-telemetry-store`: Per-repo pure-Go SQLite (`modernc.org/sqlite`, WAL mode) persistence of runs, live stage transitions, harness streaming progress events, token usage, USD cost, and step durations.
- `progress-dashboard`: Self-contained embedded HTML dashboard (`go:embed`) updated statically on disk after every state transition and optionally served live over HTTP via `--ui <addr>`, showing live slot status, run history/logs/PRs, and aggregated cost/token/duration analytics.

### Modified Capabilities
<!-- Existing runner/worker contracts remain backwards-compatible. -->

## Impact

- `go.mod`, `AGENTS.md`, `openspec/config.yaml`: introduce `modernc.org/sqlite` (pure-Go, `CGO_ENABLED=0` verified across Linux/macOS/Windows).
- `internal/store` (new): SQLite schema migrations, WAL configuration, run/step CRUD, and SQL aggregation queries.
- `internal/runner`: optional streaming progress callback (`OnProgress`) parsing `stream-json` / `--json` events + token extraction (`input_tokens`, `output_tokens`).
- `internal/dashboard` (new): embedded HTML/CSS/JS template, static `dashboard.html` writer, and optional `net/http` server.
- `main.go`, `review_loop.go`, `lifecycle.go`: record stage transitions, wire `--ui` flag, trigger static dashboard regeneration.
- `docs/architecture.md`, `docs/tool-setup.md`, `README.md`.
