# Tasks

Each task is one PR with offline unit tests and the AGENTS.md checks (empty `gofmt -l .`, `golangci-lint run ./...`, `go vet ./...`, `go test -race ./...`, `go build ./...`). Translate dependencies to standalone `Blocked by #NNN` lines when creating issues.

## 1. Reproduce and bound the problem

- [ ] 1.1 Add generated fixtures around the argv thresholds, 1 MiB and 1.25 MiB. Distinguish collection, spawn, stdin, CLI rejection and context errors. Place known findings in the last hunk and across files. Record the headless baseline.
- [ ] 1.2 After 1.1, build the revision-bound evidence manifest and bounded partitioner. Test full reconstruction, UTF-8 boundaries, huge hunks, oversized lines, binary files, missing specs and each budget.
- [ ] 1.3 After 1.1, build a sandboxed ACP client against a fake stdio peer. Test initialization, scoped MCP, settings, restricted permissions, cancellation, stderr pressure, malformed frames, end_turn, timeout and process cleanup.

## 2. Integrate and qualify

- [ ] 2.1 After 1.2, 1.3 and ephemeral-stdio-mcp 2.2, validate submit_review per part and synthesize a single verdict. Test missing and late submissions, cross-file findings, duplicate comments, blocking severity and stale heads.
- [ ] 2.2 After 2.1, integrate quota and telemetry. Test partial failure, cumulative usage, missing cost, interrupted retries, single-run failure and independent concurrent slots.
- [ ] 2.3 After 2.2, wire opt-in reviewer transport in configuration, ordinary delivery, fixes and resume. Test invalid configurations, unchanged headless defaults, one review comment per round and verified Ready transitions.
- [ ] 2.4 After 2.3, qualify against the same disposable fixtures on real agy with an existing login before recommending activation. Require unattended read-only operation, actual model submission, detection of both seeded defects, safe cancellation and no global edits. Record failures and usage separately. Keep live model calls outside CI.
- [ ] 2.5 After 2.4 and ephemeral-stdio-mcp 2.3, update `docs/architecture.md`, `docs/agent-runtime.md`, `docs/tool-setup.md`, `docs/operations.md` and README. Show review and resume flows, tested versions, opt-in settings, permissions, evidence budgets, Draft escalation and rollback. Verify configuration examples and links against qualification results.
