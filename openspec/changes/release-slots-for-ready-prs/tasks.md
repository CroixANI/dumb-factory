# Tasks

Each item is one PR with unit tests and the AGENTS.md checks. Require empty `gofmt -l .` output, `golangci-lint run ./...`, `go vet ./...`, `go test -race ./...` and `CGO_ENABLED=0 go build ./...`. Replace task references with corresponding `Blocked by #NNN` links when filing GitHub issues. Keep the mode unreachable from the CLI until integration.

## 1. Admission and ownership

- [x] 1.1 Return distinct PR identities and complete claim sets from GitHub discovery. Test multiple issues per PR, multiple PRs per issue, manual and Draft PRs and failed pagination.
- [x] 1.2 Blocked by 1.1. Add coordinator capacity accounting. Test simultaneous reservations, partial discovery, early visibility, failed publication and external oversubscription. Document the counting rule.
- [x] 1.3 Split active slot state from pending claims and terminal outcomes. Test stale generations, duplicate completion, merge suppression, reopening, closure cooldown and unchanged single-batch counts.

## 2. Monitoring and repair

- [x] 2.1 Extract read-only merge observation from delivery. Observe failed Actions checks without triggering recovery. Test previous-head confirmation, backoff, terminal states and cancellation with scripted snapshots and a fake clock.
- [x] 2.2 Blocked by 1.3 and 2.1. Transfer registry ownership on verified Ready and release the checkout. Test refused handoff, cleanup failure, cancellation and reuse of the same slot with and without review. Cover continuous resume after checkpoint retirement, exclusive ownership, single counting and unchanged foreground exit.
- [x] 2.3 Blocked by 2.2. Schedule polling and coalesce conflict and CI signals per PR. Test conflict priority and stale CI evidence. Test priority at capacity, provider pauses, continued monitoring and closure while queued. Document the transitions.
- [x] 2.4 Blocked by 2.3. Reacquire the verified branch in a fresh worktree and reuse the repair and review workflow. Test external changes, holds, exhausted budgets, resolved conflicts and renewed approval on the new head. Revalidate failed checks in the slot and test rerun deduplication and the separate three-attempt CI budget across pushes and restarts.
- [x] 2.5 Blocked by 1.1 and 2.3. Reconcile startup claims and eligible monitors, guard idle release and drain watchers on shutdown. Test restart with incomplete reads, held PRs, concurrent idle checks and canceled operations.

## 3. Reporting and activation

- [x] 3.1 Blocked by 1.3. Record waiting and repair transitions through the telemetry writer. Test slot reassignment, old summaries, immutable snapshots and single counting of usage and wait time.
- [x] 3.2 Blocked by 3.1. Show waiting PRs separately in state and dashboard views. Compare static and live fixtures for a reused slot and document the new fields.
- [x] 3.3 Blocked by 1.2, 2.4, 2.5 and 3.2. Wire configuration and continuous mode. Test missing, zero, negative and positive limits, default behavior and unchanged `--once` outcomes. Update README, setup and architecture documentation with examples and rollback.
- [ ] 3.4 Blocked by 3.3. Run an offline integration scenario with one slot, two independent issues, one dependent issue, delayed merges and a conflict. Include variants for continuous resume and failed CI after slot reuse. Assert early second dispatch, bounded concurrency, no duplicate work, blocked dependency until closure and one terminal result per run. Compare with the default on the same timeline.
