# Tasks

For `release/0.0.6`, Q denotes this change and D denotes [progress-and-cost-dashboard](../progress-and-cost-dashboard/tasks.md). Every task requires deterministic unit tests and all AGENTS.md checks (`gofmt -l .`, `golangci-lint run ./...`, `go vet ./...`, `go test -race ./...`, `go build ./...`). Convert task dependencies to Blocked by #NNN lines when filing issues.

## 1. Detection and timing

- [x] 1.1 After D2.2, add typed quota outcomes to internal/runner for validated failures. Test redacted Claude envelopes, supported provider fixtures, reset parsing across midnight, DST and invalid timestamps, and false positives.
- [x] 1.2 After Q1.1, implement the shared provider coordinator and safe event logging with an optional telemetry observer. Test concurrent waiters, deadline extensions, stale results, cancellation, single recovery probes and capped backoff with a fake clock.

## 2. Workflow integration

- [x] 2.1 After Q1.2 and D1.5, integrate dispatch and implementation retries in main.go. Test no polling while fully paused, preservation of partial edits, continued merge observation, shutdown and sticky --once failure across idle work.
- [x] 2.2 After Q2.1, integrate review and fix retries. Test unchanged round counts, no duplicate comments, cancellation, external head changes and terminal PR states.
- [x] 2.3 After Q2.2, integrate archive retries. Test refreshed milestone eligibility, retained worktrees and deduplication of archive PRs.
- [x] 2.4 After Q2.3, resume conflict repairs before and after publication, including idle and archive paths. Test retained partial merges, repair budgets, refreshed main, changed heads, closed PRs and no repeated pushes or Draft transitions.
- [x] 2.5 After Q2.4, document operations and run an offline two-slot regression with fake CLIs. Verify one recovery probe and safe notification events across roles.
