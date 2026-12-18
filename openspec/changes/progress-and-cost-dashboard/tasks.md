# Tasks

For `release/0.0.6`, D denotes this change and Q denotes [harness-rate-limit-pause](../harness-rate-limit-pause/tasks.md). Each checkbox is one PR with unit tests and all AGENTS.md checks (`gofmt -l .`, `golangci-lint run ./...`, `go vet ./...`, `go test -race ./...`, `go build ./...`). Convert dependencies to standalone `Blocked by #NNN` lines when filing issues. Keep parallel edits to this checklist limited to the assigned checkbox.

## 1. Repository ownership and file telemetry

- [x] 1.1 Enforce exclusive ownership before startup work in both CLI modes. Test concurrent launches, duplicate clones, different repositories with overlapping slots, crash recovery and clean release. Document lock scope and expand PR CI to compile all five CGO-disabled release targets.
- [x] 1.2 Implement private versioned run summaries, JSONL events and atomic replacement in internal/store. Test unique runs, slot reuse, repeated stage attempts, blueprint and worker IDs, older summaries, malformed files, torn events and interrupted runs.
- [x] 1.3 After D1.2, add the bounded single writer, immutable snapshots and aggregates by day, provider, model and role. Test concurrency, overload, drain, storage failures, unknown metrics and restart without double counting.
- [ ] 1.4 After D1.3, publish initial, periodic and stopped snapshots. Use a fake clock to test idle and busy slots, independent polling, write failures and shutdown order.
- [ ] 1.5 After D1.1 and D1.4, report status on contention. Test both modes, exit 1, the 30-second boundary, unusable snapshots, safe terminal output, unrelated lock errors and successful restart. Verify no side effects and document duplicate launches.

## 2. Streaming and transcripts

- [x] 2.1 Reserve unique private transcripts and stream stdout and stderr to disk with bounded diagnostics. Test two repositories with the same label and timestamp, large outputs, partial writes, cancellation, log failures and cleanup.
- [x] 2.2 After D2.1, add optional progress callbacks and presence-aware metrics to coder and reviewer adapters. Test Claude and agy separately, including large agy stdin, Codex JSONL with final output file, missing metrics, oversized lines, malformed terminal results and preserved transcripts.

## 3. Dashboard

- [ ] 3.1 After D1.3 and Q1.2, embed the offline dashboard and render snapshots atomically. Show active slots, history, PRs, log paths, metric coverage and provider pauses. Test escaping, offline timestamps, bounded history and transcript exclusion.
- [ ] 3.2 After D3.1, serve the same UI and read-only /api/status on an explicit address. Test refresh, countdown, recovery, concurrent readers, transcript exclusion, bind failure and graceful shutdown.

## 4. Integration

- [ ] 4.1 After Q2.5, connect the writer and heartbeat to dispatch, issue work, review, fixes, conflict repair, merge waits and archive. Test run correlation, quota transitions, partial metrics, non-fatal storage errors and clean shutdown with fake CLIs. Document history and recovery.
- [ ] 4.2 After D4.1 and D3.2, wire static updates and optional `--ui` into the CLI. Test no default listener, live and offline views, failure isolation and shutdown before lock release. Document CLI usage and dashboard freshness.
- [ ] 4.3 After D4.2, emit the final normal `--once` summary after cleanup as specified in Q's worker-pool delta. Test the last line and exit code through the full CLI with fake dependencies for empty, successful and failed batches including quota failures. Verify all five release builds and reconcile README, setup instructions and architecture diagrams.
