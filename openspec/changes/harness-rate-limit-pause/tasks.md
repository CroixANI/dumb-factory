# Tasks

Every task requires deterministic unit tests and all AGENTS.md checks (`gofmt -l .`, `golangci-lint run ./...`, `go vet ./...`, `go test -race ./...`, `go build ./...`). Convert task dependencies to Blocked by #NNN lines when filing issues.

## 1. Detection and timing

- [ ] 1.1 Add typed quota outcomes to internal/runner for validated failures. Test redacted Claude envelopes, supported provider fixtures, reset parsing across midnight, DST and invalid timestamps, and false positives.
- [ ] 1.2 After 1.1, implement the shared provider coordinator and safe event logging. Test concurrent waiters, deadline extensions, stale results, cancellation, single recovery probes and capped backoff with a fake clock.

## 2. Workflow integration

- [ ] 2.1 After 1.2, integrate dispatch and implementation retries in main.go. Test no polling while fully paused, preservation of partial edits, continued merge observation, shutdown and --once failure.
- [ ] 2.2 After 2.1, integrate review and fix retries. Test unchanged round counts, no duplicate comments, cancellation, external head changes and terminal PR states.
- [ ] 2.3 After 2.1, integrate archive retries. Test refreshed milestone eligibility, retained worktrees and deduplication of archive PRs.
- [ ] 2.4 After 2.2 and 2.3, document operations and run an offline two-slot regression with fake CLIs. Verify one recovery probe and safe notification events across roles.
