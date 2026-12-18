# Tasks

Each item is one PR with offline unit tests and all AGENTS.md checks (`gofmt -l .` empty, `golangci-lint run ./...`, `go vet ./...`, `go test -race ./...`, `go build ./...`). Translate dependencies to standalone `Blocked by #NNN` lines when creating issues. Release assignment is pending review.

## 1. Protocol and result

- [ ] 1.1 Share the existing coder validation contract with a strict tool schema. Test nullable fields, explicit null prUrl, failure status, invalid types, blank summary, unknown and duplicate keys, and legacy parser compatibility.
- [ ] 1.2 After 1.1, implement the stdio session with an injectable submission handler. Test initialize, version negotiation, initialized notification, ping, tools/list, tools/call, ID fidelity, invalid messages, frame limits, EOF and protocol-only stdout.
- [ ] 1.3 After 1.1, implement private invocation context, confined atomic result publication and an independent receipt. Test duplicate calls, concurrent writers, partial writes, missing or mismatched receipts, stale IDs, links and path redirection on supported platforms.
- [ ] 1.4 After 1.2 and 1.3, route the mcp subcommand before poller setup and document the wire contract. Exercise the binary over pipes with the parent lock held. Verify zero stdout noise on help, invalid flags, protocol errors, cancellation and successful submission, with no GitHub or setup activity.

## 2. Workspace and CLI adapters

- [ ] 2.1 After 1.4, allocate unique worktrees per issue run and fresh artifacts per attempt. Test two repositories with issue 1, same-issue retries, retained review worktrees, preparation failure, timeout and terminal cleanup. Confirm sibling files survive.
- [ ] 2.2 After 2.1 and the 0.0.6 bounded streaming work, add scoped adapter preparation, direct argv, concurrent pipe draining and child shutdown. Test large stderr and stdout, paths with spaces, cancellation, leaked pipe handles and cleanup failures using fake CLIs.
- [ ] 2.3 After 2.2, implement the Claude adapter. Verify strict MCP flags, exact tool permission, server command, scoped environment, prompt stdin, terminal errors and temporary config removal on every exit. Keep existing global and project configs untouched.
- [ ] 2.4 After 2.2, implement the agy workspace adapter. Test existing and linked .agents paths, exclusive config creation, large stream-json input, denied tools even on exit zero, nested terminal status and cleanup. Verify no global writes.
- [ ] 2.5 After 2.3 and 2.4, document a compatibility matrix and test discovery, permission behavior, receipt creation and child exit on supported CLI versions. Use offline fixtures in CI. Require separately authorized live smoke tests in disposable worktrees before enabling each adapter. Block rollout if a tool needs interactive approval or broader permissions.

## 3. Host integration

- [ ] 3.1 After 2.2 and the 0.0.6 quota coordinator, classify provider failures ahead of missing submissions. Test agy exit 3 with and without quota evidence, verified stderr errors, authentication failures, false positives, one recovery probe, fresh invocation IDs, retained review rounds and --once failure.
- [ ] 3.2 After 2.1, guard publication against staged, committed and later-deleted artifacts. Test both initial and update pushes, dirty checkouts, forged URLs, changed heads, valid null prUrl and cleanup errors in local Git repositories.
- [ ] 3.3 After 2.5, 3.1 and 3.2, switch issue implementation, fixes and issue conflict repair to the selected transport. Update the issue skill and host prompts together. Test missing calls, contradictory stdout, failed exits after submission and successful host validation. Keep Codex, reviewer and archive regressions green.
- [ ] 3.4 After 3.3, document operations, supported CLI versions, rollback and troubleshooting in README and setup and architecture guides. Exercise two concurrent fake clients end to end, verify no global mutations or leftovers, validate OpenSpec strictly and cross-build all five release targets with CGO_ENABLED=0.
