# Tasks

## 1. Pure-Go SQLite Telemetry Store

- [ ] 1.1 Update `AGENTS.md` and `openspec/config.yaml` to document the minimal pure-Go (`CGO_ENABLED=0`) dependency allowlist, add `modernc.org/sqlite` to `go.mod`, and create `internal/store` (`store.go`, `store_test.go`) implementing per-repo WAL SQLite initialization, idempotent migrations (`runs`, `run_steps`), CRUD for runs/steps/progress updates, and SQL aggregation queries (cost, tokens, duration by role/provider/model/day); verify with unit tests (`-race`) and `CGO_ENABLED=0` cross-platform builds plus all `AGENTS.md` checks.

## 2. Streaming Progress & Token Capture

- [ ] 2.1 Extend `internal/runner` (`coder.go`, `reviewer.go`, tests) to capture `InputTokens` and `OutputTokens` from harness outputs and support streaming NDJSON progress events (`stream-json` for `claude`/`agy`, `--json` for `codex`) invoking an optional `OnProgress` callback while preserving full transcript logs and structured output parsing; verify with unit tests in `internal/runner/` plus all `AGENTS.md` checks.

## 3. Embedded HTML Dashboard & Live `--ui` Server

- [ ] 3.1 Create `internal/dashboard` (`dashboard.go`, `template.html`, `dashboard_test.go`) using `go:embed` to render a self-contained HTML dashboard (active slots/stages, historical runs with PR links and log paths, cost/token/duration statistics), write static `dashboard.html` atomically, and optionally serve `/` and `/api/status` via `net/http` with graceful shutdown; verify with unit tests plus all `AGENTS.md` checks.

## 4. Wiring & Documentation

- [ ] 4.1 Wire `internal/store` and `internal/dashboard` into `main.go`, `review_loop.go`, and `lifecycle.go` (depends on 1.1, 2.1, 3.1): add `--ui` CLI flag, record every stage transition and streaming progress update (treating telemetry errors as non-fatal warnings), regenerate static `dashboard.html` on transitions, shut down HTTP server and store cleanly on exit, and verify with unit tests plus `CGO_ENABLED=0` cross-platform builds and all `AGENTS.md` checks.

- [ ] 4.2 Update `docs/architecture.md`, `docs/tool-setup.md`, and `README.md` (depends on 4.1) to document the SQLite telemetry store, `--ui` flag, static `dashboard.html`, and updated Mermaid diagrams, and verify all `AGENTS.md` checks pass.
