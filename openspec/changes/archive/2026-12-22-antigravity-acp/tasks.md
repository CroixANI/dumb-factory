# Tasks

Each task is one PR with offline unit tests and the AGENTS.md checks (empty `gofmt -l .`, `golangci-lint run ./...`, `go vet ./...`, `go test -race ./...`, `go build ./...`). Translate dependencies to standalone `Blocked by #NNN` lines when creating issues.

## 1. Reproduce and bound the problem

- [x] 1.1 Add generated fixtures around the argv thresholds, 1 MiB and 1.25 MiB. Distinguish collection, spawn, stdin, CLI rejection and context errors. Place known findings in the last hunk and across files. Record the headless baseline.
- [x] 1.2 After 1.1, prepare a short assignment, trusted ACP review instructions and pinned change inventory before the legacy prompt builder. Test large patches, local requirements, unsafe paths, deletions, skipped files, partial reads and stale revisions.
- [x] 1.3 After 1.1, build a sandboxed ACP client against a fake stdio peer. Test initialization, scoped MCP, settings, simultaneous permission requests, allow-once Git reads, rejection of compound commands, denials, cancellation, stderr pressure, malformed frames, end_turn, timeout and process cleanup.

## 2. Integrate and qualify

- [x] 2.1 After 1.2, 1.3 and ephemeral-stdio-mcp 2.2, validate one submit_review per attempt and gate approval on observed inspection. Test end_turn after denial, absent or late submissions, unrecognized severity, incomplete evidence, cross-file findings, blocking severity and stale heads.
- [x] 2.2 After 2.1, integrate quota and telemetry. Test partial failure, cumulative usage, missing cost, interrupted retries, single-run failure and independent concurrent slots.
- [x] 2.3 After 2.2, wire opt-in reviewer transport in configuration, ordinary delivery, fixes and resume. Test invalid configurations, unchanged headless defaults, one review comment per round and verified Ready transitions.
- [x] 2.3a Use native Antigravity ACP launch for delivery and resume, verify advertised settings, restrict permission grants, check revisions and reject incomplete approvals. Require no additional executable.
- [x] 2.4 After 2.3a, qualify against the same disposable fixtures on real agy with an existing login before recommending activation. Require unattended read-only operation, actual model submission, detection of both seeded defects, a clean control, verified plan mode and harness sandbox selection, a clean checkout after review, explicit accounting for tools without callbacks, safe cancellation and no global settings edits. Record failures and usage separately. Keep live model calls outside CI. See [native review checks](../../../docs/agy-acp-native-review.md).
- [x] 2.5 After 2.4 and ephemeral-stdio-mcp 2.3, update `docs/architecture.md`, `docs/agent-runtime.md`, `docs/tool-setup.md`, `docs/operations.md` and README. Show review and resume flows, tested versions, opt-in settings, permissions, inspection limits and permission decisions, Draft escalation and rollback. Verify configuration examples and links against qualification results.
