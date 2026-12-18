# Proposal

Planned for `release/0.0.6` alongside [harness-rate-limit-pause](../harness-rate-limit-pause/proposal.md).

## Why

Parallel slots and multi-round reviews make it hard to see which agent is working, how long each step takes and what a run costs. Operators need readable history after worktree cleanup and an offline dashboard that travels with the binary.

## What Changes

- Allow simultaneous factories for different repositories and guard each repository against duplicate local launches.
- On lock contention, show the latest local slot activity and heartbeat age even without `--ui`. A stale snapshot triggers a warning. The original factory retains ownership.
- Feed parallel slot events to one writer. Keep versioned JSON run summaries and JSONL progress events outside worktrees, with rebuildable aggregates.
- Identify the built-in workflow, stages, worker roles and repeated attempts using the [Open Factory mapping](../../../docs/open-factory-spec.md). Graph execution remains separate.
- Use bounded stream parsers and unique private transcripts for every invocation. Distinguish missing usage from zero and show metric coverage.
- Enhance headless runner adapters (`claude` / `agy` `--output-format stream-json`, `codex --json`) to parse live progress events (current turn / tool / step) into the store while preserving final structured JSON output and per-run transcript logs.
- Add a new `internal/dashboard` package using Go `embed.FS` to render a self-contained HTML dashboard displaying:
  - Live active slots, current stage, elapsed time and provider pauses with recovery updates.
  - Historical runs table with status, PR links, and log file paths.
  - Aggregated statistics (total & per-provider/model/day cost in USD, token usage, average duration per stage, and success/escalation rates).
- Regenerate a static `dashboard.html` under `<stateDir>/dumb-factory/<owner>/<repo>/dashboard.html` on every state change (readable even when `dumb-factory` is stopped), AND support an optional `--ui <addr>` CLI flag (e.g. `--ui 127.0.0.1:8080`) serving the live dashboard and JSON API over `net/http`.

## Capabilities

### New Capabilities
- `run-telemetry-store`: Per-repository file storage of runs, live stage transitions, harness streaming progress events, token usage, USD cost, and step durations.
- `progress-dashboard`: Self-contained embedded HTML dashboard (`go:embed`) updated statically on disk after every state transition and optionally served live over HTTP via `--ui <addr>`, showing live slot status, run history/logs/PRs, and aggregated cost/token/duration analytics.

### Modified Capabilities
- `runtime-workspace`: exclusive local ownership by repository across clones and run modes.

## Impact

- Standard library only, including tests. Embed the UI with no third-party assets or build tools.
- `internal/store` (new) handles snapshots, events, recovery and aggregation.
- `internal/runner`: optional streaming progress callback (`OnProgress`) parsing `stream-json` / `--json` events + token extraction (`input_tokens`, `output_tokens`).
- `internal/dashboard` (new): embedded HTML/CSS/JS template, static `dashboard.html` writer, and optional `net/http` server.
- `main.go`, `review_loop.go`, `lifecycle.go`: record stage transitions, wire `--ui` flag, trigger static dashboard regeneration.
- Align PR CI with all five release targets and keep the normal `--once` summary last after cleanup.
- `docs/architecture.md`, `docs/tool-setup.md`, `README.md`.
