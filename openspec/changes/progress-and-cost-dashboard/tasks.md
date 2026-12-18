# Tasks

## 1. Repository ownership and file telemetry

- [ ] 1.1 Enforce exclusive repository ownership for continuous and `--once` runs before startup work. Test concurrent launches, duplicate clones, different repositories with overlapping slot numbers, crash recovery and clean release. Verify all five `CGO_ENABLED=0` release targets and all `AGENTS.md` checks.
- [ ] 1.2 Implement versioned per-run JSON summaries, JSONL events, private file permissions and snapshot replacement in `internal/store`. Record blueprint, stage, worker and attempt identifiers in step summaries and events. Test repeated reviews, older summaries, slot reuse, unique attempts, malformed files and interrupted runs. Run all `AGENTS.md` checks.
- [ ] 1.3 Add the bounded single writer, immutable status snapshots and per-day, provider, model and role aggregates (depends on 1.2). Test concurrency, overload, shutdown, write failures, missing metrics and rebuilds without double counting. Run all `AGENTS.md` checks.
- [ ] 1.4 Add the heartbeat timer and stopped snapshot to the single writer (depends on 1.3). Use a fake clock to test idle and busy slots, independent polling, write failures and shutdown ordering. Run all `AGENTS.md` checks.
- [ ] 1.5 Report the last snapshot on lock contention (depends on 1.1, 1.4). Test both CLI modes, exit code 1, the 30-second boundary, unusable snapshots, safe terminal output, unrelated lock errors and successful restart with a recent snapshot. Verify no side effects and run all `AGENTS.md` checks.

## 2. Streaming Progress & Token Capture

- [ ] 2.1 Extend `internal/runner` (`coder.go`, `reviewer.go`, tests) to capture `InputTokens` and `OutputTokens` from harness outputs and support streaming NDJSON progress events (`stream-json` for `claude`/`agy`, `--json` for `codex`) invoking an optional `OnProgress` callback while preserving full transcript logs and structured output parsing; verify with unit tests in `internal/runner/` plus all `AGENTS.md` checks.

## 3. Embedded HTML Dashboard & Live `--ui` Server

- [ ] 3.1 Create `internal/dashboard` (depends on 1.3) (`dashboard.go`, `template.html`, `dashboard_test.go`) using `go:embed` to render a self-contained HTML dashboard (active slots/stages, historical runs with PR links and log paths, cost/token/duration statistics), write static `dashboard.html` atomically, and optionally serve `/` and `/api/status` via `net/http` with graceful shutdown; verify offline rendering, escaping, transcript exclusion and HTTP behavior with unit tests plus all `AGENTS.md` checks.

## 4. Wiring & Documentation

- [ ] 4.1 Wire `internal/store` and `internal/dashboard` into `main.go`, `review_loop.go`, and `lifecycle.go` (depends on 1.5, 2.1, 3.1): add `--ui` CLI flag, record every stage transition and streaming progress update (treating telemetry errors as non-fatal warnings), regenerate static `dashboard.html` on transitions, start the heartbeat before dispatch and stop the HTTP server and writer before releasing the lock, and verify offline rendering, escaping, transcript exclusion and HTTP behavior with unit tests plus `CGO_ENABLED=0` cross-platform builds and all `AGENTS.md` checks.

- [ ] 4.2 Update `docs/architecture.md`, `docs/tool-setup.md`, and `README.md` (depends on 4.1) to document repository ownership, duplicate launch output and exit code, heartbeat freshness, JSON/JSONL history, failure recovery, `--ui` flag, static `dashboard.html`, and updated Mermaid diagrams, and verify all `AGENTS.md` checks pass.
